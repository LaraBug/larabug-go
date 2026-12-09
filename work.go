package larabug

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Go has no standard for queued jobs, commands or scheduled tasks, so the SDK
// gives a wrapper for each: it runs a function as one, records how it ended,
// and gives the function a context that errors, queries, outgoing requests
// and log lines are linked to. The adapters for asynq, river, robfig/cron and
// cobra call these.

// JobQueued notes that a job is being queued from the work the context
// belongs to, which a request counts, and returns the id to give the job as
// its Job.ParentTraceID, so LaraBug links the job to what queued it. Outside
// any work it returns "".
func JobQueued(ctx context.Context) string {
	w := workFrom(ctx)
	if w == nil {
		return ""
	}
	w.mu.Lock()
	w.jobsQueued++
	w.mu.Unlock()
	return w.traceID
}

// Job is one attempt of a queued job.
type Job struct {
	// Name is what the job is, such as "email:send". LaraBug groups attempts
	// by it.
	Name string
	// ID is the job's id in its queue, the same for every attempt.
	ID string
	// Connection and Queue are where the job came from: the queue system
	// ("redis", "postgres") and the queue's name. Default: "default".
	Connection string
	Queue      string
	// Attempt is the attempt's number, from 1.
	Attempt int
	// MaxTries is how many attempts the job gets, when the queue says.
	MaxTries int
	// Timeout is how long an attempt may take, when the queue says.
	Timeout time.Duration
	// ParentTraceID is the trace id of the request or job that queued it, as
	// TraceID gave it when it was queued, so LaraBug links the two.
	ParentTraceID string
	// Retries says whether the job runs again after this error. Without it,
	// a job runs again while Attempt is below MaxTries.
	Retries func(err error) bool
	// Report says whether an error the attempt returned is reported. Without
	// it, every error is. A queue's way of putting a job off for later, such
	// as river's snooze, is not a failure to report.
	Report func(err error) bool
}

// RunJob runs one attempt of a job and records it: completed when run
// returns nil; released when it returns an error and the job will run again;
// failed when it will not. The error is reported, linked to the attempt. A
// panic is reported and recorded as a failure, then passed on.
//
// Completed first attempts are sampled at LB_SAMPLE_RATE; every other attempt
// is sent.
func RunJob(ctx context.Context, job Job, run func(ctx context.Context) error) (err error) {
	c := current.Load()
	if c == nil {
		return run(ctx)
	}

	parent := job.ParentTraceID
	if parent == "" {
		parent = TraceID(ctx)
	}
	w := newWork(kindJob, parent)
	w.origin = origin{
		jobID:      job.ID,
		name:       job.Name,
		connection: orDefault(job.Connection, "default"),
		queue:      orDefault(job.Queue, "default"),
		attempt:    max(job.Attempt, 1),
	}
	ctx = withWork(ctx, w)

	retries := func(err error) bool {
		if job.Retries != nil {
			return job.Retries(err)
		}
		return job.MaxTries > 0 && max(job.Attempt, 1) < job.MaxTries
	}

	defer func() {
		if value := recover(); value != nil {
			if c.config.CapturePanics {
				c.capture(ctx, nil, value, callers(1))
			}
			status := JobFailed
			if retries(panicError(value)) {
				status = JobReleased
			}
			c.finishJob(w, job, status)
			panic(value)
		}
	}()

	err = run(ctx)

	status := JobCompleted
	var released *ReleaseError
	switch {
	case err == nil:
	case errors.As(err, &released):
		// Put back on purpose: not a failure, and not reported. It runs
		// again unless the queue has no attempt left for it.
		status = JobFailed
		if job.Retries != nil && job.Retries(err) || job.Retries == nil && (job.MaxTries == 0 || max(job.Attempt, 1) < job.MaxTries) {
			status = JobReleased
		}
	default:
		if job.Report == nil || job.Report(err) {
			c.capture(ctx, err, nil, callers(1))
		}
		status = JobFailed
		if retries(err) {
			status = JobReleased
		}
	}
	c.finishJob(w, job, status)

	return err
}

func (c *client) finishJob(w *work, job Job, status JobStatus) {
	t := c.telemetry
	if t == nil || !t.config.Jobs {
		return
	}

	attempt := max(job.Attempt, 1)
	sampleRate := 1.0
	if status == JobCompleted && attempt <= 1 {
		// The same roll for every attempt of a job, as the PHP SDK rolls on
		// the job's id.
		roll := w.roll
		if job.ID != "" {
			roll = stringRoll(job.ID)
		}
		if !kept(roll, t.config.JobSampleRate) {
			return
		}
		sampleRate = reportedRate(t.config.JobSampleRate)
	}

	w.mu.Lock()
	mail, mailSent := w.mail, w.mailSent
	w.mu.Unlock()

	t.send(&jobRecord{
		traceID:       w.traceID,
		parentTraceID: w.parentTraceID,
		started:       w.started,
		ended:         time.Now(),
		name:          job.Name,
		id:            job.ID,
		connection:    w.origin.connection,
		queue:         w.origin.queue,
		attempt:       attempt,
		maxTries:      job.MaxTries,
		timeout:       int(job.Timeout / time.Second),
		status:        status,
		sampleRate:    sampleRate,
		mail:          mail,
		mailSent:      mailSent,
	})
}

// stringRoll is a number between 0 and 1 from a text, the same in every
// process: FNV-1a.
func stringRoll(text string) float64 {
	hash := uint64(0xcbf29ce484222325)
	for index := 0; index < len(text); index++ {
		hash ^= uint64(text[index])
		hash *= 0x100000001b3
	}
	return float64(hash>>11) / float64(uint64(1)<<53)
}

// Command is one run of a command.
type Command struct {
	// Name is the command's name, such as "orders:prune" or "app migrate".
	Name string
	// Arguments are its arguments and flags, as text. Values that look like
	// secrets are masked. Leave it empty to send none.
	Arguments string
}

// RunCommand runs a command and records it, with exit code 0 when run returns
// nil, and otherwise the error's ExitCode() when it has one, or 1. The error
// is reported, linked to the run. A panic is reported and passed on.
func RunCommand(ctx context.Context, command Command, run func(ctx context.Context) error) (err error) {
	c := current.Load()
	if c == nil {
		return run(ctx)
	}

	w := newWork(kindCommand, TraceID(ctx))
	w.origin = origin{name: command.Name}
	ctx = withWork(ctx, w)

	defer func() {
		if value := recover(); value != nil {
			if c.config.CapturePanics {
				c.capture(ctx, nil, value, callers(1))
			}
			c.finishCommand(w, command, 1)
			// A command that panics usually ends the program, so the report
			// gets a moment to go out first.
			Flush(2 * time.Second)
			panic(value)
		}
	}()

	err = run(ctx)

	exitCode := 0
	if err != nil {
		c.capture(ctx, err, nil, callers(1))
		exitCode = 1
		var coded interface{ ExitCode() int }
		if errors.As(err, &coded) && coded.ExitCode() > 0 {
			exitCode = coded.ExitCode()
		}
	}
	c.finishCommand(w, command, exitCode)

	return err
}

func (c *client) finishCommand(w *work, command Command, exitCode int) {
	t := c.telemetry
	if t == nil || !t.config.Commands || isIgnoredCommand(command.Name) {
		return
	}
	w.mu.Lock()
	mail, mailSent := w.mail, w.mailSent
	w.mu.Unlock()

	t.send(&commandRecord{
		traceID:       w.traceID,
		parentTraceID: w.parentTraceID,
		started:       w.started,
		duration:      time.Since(w.started),
		name:          command.Name,
		arguments:     command.Arguments,
		exitCode:      exitCode,
		mail:          mail,
		mailSent:      mailSent,
	})
}

// isIgnoredCommand reports whether a command is never sent: the SDK's own,
// and the ones that only print help.
func isIgnoredCommand(name string) bool {
	name = strings.TrimSpace(name)
	last := name[strings.LastIndexByte(name, ' ')+1:]
	return strings.HasPrefix(name, "larabug:") || last == "help" || last == "completion" || last == "__complete"
}

// Task is a scheduled task.
type Task struct {
	// Name says what the task does, such as "prune-carts".
	Name string
	// Expression is its schedule, as a cron expression such as "*/5 * * * *".
	// LaraBug reads it to notice a run that did not happen.
	Expression string
	// WithoutOverlapping says that a run is skipped while the last one still
	// runs, as the scheduler was told.
	WithoutOverlapping bool
}

// RunTask runs a scheduled task and records the run: ran when run returns
// nil, failed when it returns an error, which is reported. A panic is
// reported, recorded as a failure and passed on.
func RunTask(ctx context.Context, task Task, run func(ctx context.Context) error) (err error) {
	c := current.Load()
	if c == nil {
		return run(ctx)
	}

	w := newWork(kindTask, TraceID(ctx))
	w.origin = origin{name: task.Name}
	ctx = withWork(ctx, w)

	defer func() {
		if value := recover(); value != nil {
			if c.config.CapturePanics {
				c.capture(ctx, nil, value, callers(1))
			}
			c.finishTask(w, task, TaskFailed)
			panic(value)
		}
	}()

	err = run(ctx)

	status := TaskRan
	if err != nil {
		c.capture(ctx, err, nil, callers(1))
		status = TaskFailed
	}
	c.finishTask(w, task, status)

	return err
}

// SkipTask records that a scheduled task was due and did not run, such as a
// run skipped because the last one had not finished.
func SkipTask(ctx context.Context, task Task) {
	c := current.Load()
	if c == nil {
		return
	}
	c.finishTask(newWork(kindTask, TraceID(ctx)), task, TaskSkipped)
}

func (c *client) finishTask(w *work, task Task, status TaskStatus) {
	t := c.telemetry
	if t == nil || !t.config.ScheduledTasks || strings.HasPrefix(task.Name, "larabug:") {
		return
	}
	duration := time.Since(w.started)
	if status == TaskSkipped {
		duration = 0
	}
	t.send(&taskRecord{
		traceID:            w.traceID,
		parentTraceID:      w.parentTraceID,
		name:               task.Name,
		expression:         task.Expression,
		withoutOverlapping: task.WithoutOverlapping,
		status:             status,
		duration:           duration,
		ranAt:              w.started,
	})
}

// panicError is a panic's value as an error, for Job.Retries.
func panicError(value any) error {
	if err, ok := value.(error); ok {
		return err
	}
	return fmt.Errorf("panic: %v", value)
}
