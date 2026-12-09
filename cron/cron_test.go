package larabugcron

import (
	"context"
	"errors"
	"fmt"
	"testing"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/robfig/cron/v3"
)

func TestRecordsRunsAndFailuresWithTheExpression(t *testing.T) {
	lb := larabugtest.Start(t)
	c := cron.New()

	runs := 0
	var inside string
	id, err := Add(c, "*/5 * * * *", "prune-carts", func(ctx context.Context) error {
		runs++
		inside = larabug.TraceID(ctx)
		if runs == 2 {
			return errors.New("the cart table is locked")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	entry := c.Entry(id)
	entry.WrappedJob.Run()
	entry.WrappedJob.Run()
	lb.Flush(t)

	tasks := lb.Tasks()
	if len(tasks) != 2 {
		t.Fatalf("expected two runs, got %d", len(tasks))
	}
	if tasks[0]["task"] != "prune-carts" || tasks[0]["expression"] != "*/5 * * * *" || tasks[0]["without_overlapping"] != float64(0) {
		t.Errorf("task: %v", tasks[0])
	}
	if fmt.Sprintln(tasks[0]["status"], tasks[1]["status"]) != "ran failed\n" {
		t.Errorf("statuses: %v %v", tasks[0]["status"], tasks[1]["status"])
	}
	if tasks[1]["trace_id"] != inside {
		t.Error("the run's context carries its trace id")
	}
	reports := lb.Reports()
	if len(reports) != 1 || reports[0]["trace_id"] != inside {
		t.Fatalf("reports: %v", reports)
	}
	if name := reports[0]["custom_data"].(map[string]any)["scheduled_task"].(map[string]any)["name"]; name != "prune-carts" {
		t.Errorf("the report names the task: %v", name)
	}

	if _, err := Add(c, "not a spec", "x", func(context.Context) error { return nil }); err == nil {
		t.Error("an invalid spec was taken")
	}
}

func TestAPanicIsReportedAndDoesNotEndTheScheduler(t *testing.T) {
	lb := larabugtest.Start(t)

	job := Job("@daily", "rebuild-index", func(context.Context) error { panic("the index is corrupt") })
	job.Run() // returns, as cron's goroutine must
	lb.Flush(t)

	if tasks := lb.Tasks(); len(tasks) != 1 || tasks[0]["status"] != "failed" || tasks[0]["expression"] != "@daily" {
		t.Errorf("tasks: %v", tasks)
	}
	if reports := lb.Reports(); len(reports) != 1 || reports[0]["class"] != "panic" {
		t.Errorf("reports: %v", reports)
	}
}

func TestSkipsARunWhileTheLastOneStillRuns(t *testing.T) {
	lb := larabugtest.Start(t)

	started, release := make(chan struct{}), make(chan struct{})
	job := Job("* * * * *", "import-feed", func(context.Context) error {
		close(started)
		<-release
		return nil
	}, WithoutOverlapping())

	done := make(chan struct{})
	go func() {
		job.Run()
		close(done)
	}()
	<-started
	job.Run() // skipped
	close(release)
	<-done
	lb.Flush(t)

	tasks := lb.Tasks()
	if len(tasks) != 2 {
		t.Fatalf("expected a skip and a run, got %d", len(tasks))
	}
	if tasks[0]["status"] != "skipped" || tasks[0]["duration_ms"] != float64(0) || tasks[1]["status"] != "ran" {
		t.Errorf("tasks: %v", tasks)
	}
	for _, task := range tasks {
		if task["without_overlapping"] != float64(1) {
			t.Errorf("without overlapping: %v", task["without_overlapping"])
		}
	}
}

func TestRunsOnARealScheduler(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the scheduler")
	}
	lb := larabugtest.Start(t)
	c := cron.New(cron.WithSeconds())
	ran := make(chan struct{}, 4)
	if _, err := Add(c, "* * * * * *", "every-second", func(context.Context) error {
		ran <- struct{}{}
		panic("a panic on cron's own goroutine")
	}); err != nil {
		t.Fatal(err)
	}
	c.Start()
	<-ran
	<-ran
	<-c.Stop().Done()
	lb.Flush(t)

	if tasks := lb.Tasks(); len(tasks) < 2 || tasks[0]["expression"] != "* * * * * *" {
		t.Errorf("tasks: %v", tasks)
	}
}
