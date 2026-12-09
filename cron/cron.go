// Package larabugcron records robfig/cron jobs as LaraBug scheduled task
// runs, with their name and cron expression, so LaraBug notices a run that
// failed or did not happen.
//
//	c := cron.New()
//	larabugcron.Add(c, "*/5 * * * *", "prune-carts", func(ctx context.Context) error {
//		return carts.Prune(ctx)
//	})
//	c.Start()
package larabugcron

import (
	"context"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/robfig/cron/v3"
)

// Option changes how a task runs.
type Option func(*options)

type options struct {
	withoutOverlapping bool
}

// WithoutOverlapping skips a run while the last one still runs, as cron's
// SkipIfStillRunning does, and records each skip.
func WithoutOverlapping() Option {
	return func(o *options) { o.withoutOverlapping = true }
}

// Add schedules run on c with spec, as c.AddJob does, and records each run
// under name with spec as its expression: ran, failed when run returns an
// error (which is reported), or skipped. A panic in run is reported and
// recorded as a failure, and never ends the scheduler.
func Add(c *cron.Cron, spec, name string, run func(ctx context.Context) error, opts ...Option) (cron.EntryID, error) {
	return c.AddJob(spec, Job(spec, name, run, opts...))
}

// Job is the cron.Job Add schedules, for c.Schedule or a chain of your own.
// Give it the spec it is scheduled with, which LaraBug reads.
func Job(spec, name string, run func(ctx context.Context) error, opts ...Option) cron.Job {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	task := larabug.Task{Name: name, Expression: spec, WithoutOverlapping: o.withoutOverlapping}

	runOnce := func() {
		// RunTask reports a panic and passes it on; cron runs each job on a
		// goroutine of its own, where a panic would end the program.
		defer func() { _ = recover() }()
		_ = larabug.RunTask(context.Background(), task, run)
	}

	if !o.withoutOverlapping {
		return cron.FuncJob(runOnce)
	}

	free := make(chan struct{}, 1)
	free <- struct{}{}
	return cron.FuncJob(func() {
		select {
		case token := <-free:
			defer func() { free <- token }()
			runOnce()
		default:
			larabug.SkipTask(context.Background(), task)
		}
	})
}
