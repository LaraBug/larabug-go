// Package larabugriver records river jobs as LaraBug job attempts, and links
// each to the request or job that inserted it.
//
// Add the middleware to the client. It works the jobs and, where they are
// inserted, carries the trace id of the request or job that inserts them in
// their metadata:
//
//	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
//		Middleware: []rivertype.Middleware{larabugriver.New()},
//		...
//	})
package larabugriver

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// MetadataKey is the metadata key the parent trace id travels under.
const MetadataKey = "larabug_parent_trace_id"

// Middleware is both of river's middlewares: it records the jobs a client
// works, and links the jobs it inserts to the work that inserts them.
type Middleware struct {
	river.MiddlewareDefaults
}

var (
	_ rivertype.JobInsertMiddleware = (*Middleware)(nil)
	_ rivertype.WorkerMiddleware    = (*Middleware)(nil)
)

// New returns the middleware, for river.Config's Middleware.
func New() *Middleware {
	return &Middleware{}
}

// InsertMany puts the trace id of the work the context belongs to in the
// metadata of each job inserted with it, and counts the jobs as queued by
// that work. Outside any work the jobs are inserted as they are.
func (*Middleware) InsertMany(ctx context.Context, manyParams []*rivertype.JobInsertParams, doInner func(ctx context.Context) ([]*rivertype.JobInsertResult, error)) ([]*rivertype.JobInsertResult, error) {
	for _, params := range manyParams {
		parent := larabug.JobQueued(ctx)
		if parent == "" {
			break
		}
		params.Metadata = withParent(params.Metadata, parent)
	}
	return doInner(ctx)
}

// Work records one attempt of a job, named by its kind: completed, released
// when river will work it again (a retry, or a snooze), or failed when it
// will not (its last attempt, or cancelled with river.JobCancel). An error is
// reported, linked to the attempt, except a snooze. A panic is reported and passed on to
// river, which recovers it.
func (*Middleware) Work(ctx context.Context, job *rivertype.JobRow, doInner func(ctx context.Context) error) error {
	err := larabug.RunJob(ctx, larabug.Job{
		Name:          job.Kind,
		ID:            strconv.FormatInt(job.ID, 10),
		Connection:    "postgres",
		Queue:         job.Queue,
		Attempt:       job.Attempt,
		MaxTries:      job.MaxAttempts,
		ParentTraceID: parentOf(job.Metadata),
		Retries: func(err error) bool {
			return willRunAgain(job, err)
		},
		// A snooze puts the job off for later; it is not a failure.
		Report: func(err error) bool {
			var snooze *rivertype.JobSnoozeError
			return !errors.As(err, &snooze)
		},
	}, doInner)

	// A job that released itself with larabug.Release is snoozed for the
	// delay it asked for, which does not use an attempt up.
	var released *larabug.ReleaseError
	if errors.As(err, &released) {
		return river.JobSnooze(max(released.Delay, 0))
	}
	return err
}

// willRunAgain is what river's executor does with an attempt's error.
func willRunAgain(job *rivertype.JobRow, err error) bool {
	var snooze *rivertype.JobSnoozeError
	var cancel *rivertype.JobCancelError
	var released *larabug.ReleaseError
	switch {
	case errors.As(err, &snooze), errors.As(err, &released):
		return true
	case errors.As(err, &cancel):
		return false
	}
	return job.Attempt < job.MaxAttempts
}

// withParent is a job's metadata with the parent trace id in it. Metadata
// that is not a JSON object is left as it is.
func withParent(metadata []byte, parent string) []byte {
	fields := map[string]json.RawMessage{}
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &fields); err != nil {
			return metadata
		}
	}
	encoded, _ := json.Marshal(parent)
	fields[MetadataKey] = encoded
	merged, err := json.Marshal(fields)
	if err != nil {
		return metadata
	}
	return merged
}

func parentOf(metadata []byte) string {
	var fields struct {
		Parent string `json:"larabug_parent_trace_id"`
	}
	_ = json.Unmarshal(metadata, &fields)
	return fields.Parent
}
