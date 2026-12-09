// Package larabugasynq records asynq tasks as LaraBug job attempts, and links
// each to the request or job that queued it.
//
// On the worker, add the middleware to the ServeMux:
//
//	mux := asynq.NewServeMux()
//	mux.Use(larabugasynq.Middleware())
//
// Where tasks are queued, make them with NewTask and the context of the
// request or job that queues them, so LaraBug links the two:
//
//	task := larabugasynq.NewTask(r.Context(), "email:send", payload)
//	client.EnqueueContext(r.Context(), task)
package larabugasynq

import (
	"context"
	"errors"
	"maps"
	"time"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/hibiken/asynq"
)

// ParentHeader is the task header the parent trace id travels in.
const ParentHeader = "larabug_parent_trace_id"

// NewTask makes a task as asynq.NewTask does, with the trace id of the work
// the context belongs to in its headers, and counts it as a job queued by
// that work. Outside any work it is a plain task.
func NewTask(ctx context.Context, typename string, payload []byte, opts ...asynq.Option) *asynq.Task {
	return NewTaskWithHeaders(ctx, typename, payload, nil, opts...)
}

// NewTaskWithHeaders is NewTask for a task with headers of its own.
func NewTaskWithHeaders(ctx context.Context, typename string, payload []byte, headers map[string]string, opts ...asynq.Option) *asynq.Task {
	if parent := larabug.JobQueued(ctx); parent != "" {
		headers = maps.Clone(headers)
		if headers == nil {
			headers = map[string]string{}
		}
		headers[ParentHeader] = parent
	}
	return asynq.NewTaskWithHeaders(typename, payload, headers, opts...)
}

// Middleware records every task the ServeMux handles as an attempt of a job
// named by the task's type: completed, released when asynq will retry it, or
// failed. A handler's error is reported, linked to the attempt.
func Middleware() asynq.MiddlewareFunc {
	return func(next asynq.Handler) asynq.Handler {
		return asynq.HandlerFunc(func(ctx context.Context, task *asynq.Task) error {
			id, _ := asynq.GetTaskID(ctx)
			queue, _ := asynq.GetQueueName(ctx)
			retried, _ := asynq.GetRetryCount(ctx)
			maxRetry, _ := asynq.GetMaxRetry(ctx)

			job := larabug.Job{
				Name:          task.Type(),
				ID:            id,
				Connection:    "redis",
				Queue:         queue,
				Attempt:       retried + 1,
				MaxTries:      maxRetry + 1,
				ParentTraceID: task.Headers()[ParentHeader],
				// What asynq's processor does with the error: a revoked task
				// is dropped, and SkipRetry or a last attempt archives it.
				Retries: func(err error) bool {
					return !errors.Is(err, asynq.RevokeTask) && !errors.Is(err, asynq.SkipRetry) && retried < maxRetry
				},
			}
			// asynq gives the handler a context with the task's deadline,
			// which its timeout sets.
			if deadline, ok := ctx.Deadline(); ok {
				job.Timeout = time.Until(deadline).Round(time.Second)
			}

			return larabug.RunJob(ctx, job, func(ctx context.Context) error {
				return next.ProcessTask(ctx, task)
			})
		})
	}
}
