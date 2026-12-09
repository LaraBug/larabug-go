package larabugasynq

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
)

// worker runs a real asynq server on an in-memory Redis, with the middleware,
// and returns a client and a way to wait for the handled tasks.
func worker(t *testing.T, handle func(ctx context.Context, task *asynq.Task) error) (*asynq.Client, func(n int)) {
	t.Helper()
	redis := miniredis.RunT(t)
	options := asynq.RedisClientOpt{Addr: redis.Addr()}

	var mu sync.Mutex
	handled := 0
	server := asynq.NewServer(options, asynq.Config{
		Concurrency:              1,
		Queues:                   map[string]int{"default": 1, "mail": 1},
		RetryDelayFunc:           func(int, error, *asynq.Task) time.Duration { return 0 },
		DelayedTaskCheckInterval: 20 * time.Millisecond,
		TaskCheckInterval:        10 * time.Millisecond,
		ShutdownTimeout:          time.Second,
		LogLevel:                 asynq.FatalLevel,
	})
	mux := asynq.NewServeMux()
	mux.Use(Middleware())
	mux.HandleFunc("email:send", func(ctx context.Context, task *asynq.Task) error {
		defer func() {
			mu.Lock()
			handled++
			mu.Unlock()
		}()
		return handle(ctx, task)
	})
	if err := server.Start(mux); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)

	client := asynq.NewClient(options)
	t.Cleanup(func() { _ = client.Close() })

	wait := func(n int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			done := handled >= n
			mu.Unlock()
			if done {
				// The middleware records once the handler returned.
				time.Sleep(20 * time.Millisecond)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("expected %d handled tasks", n)
	}
	return client, wait
}

func TestRecordsACompletedTaskLinkedToTheRequestThatQueuedIt(t *testing.T) {
	lb := larabugtest.Start(t)
	var inside string
	client, wait := worker(t, func(ctx context.Context, _ *asynq.Task) error {
		inside = larabug.TraceID(ctx)
		return nil
	})

	handler := larabug.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		task := NewTask(r.Context(), "email:send", []byte(`{"to":7}`), asynq.MaxRetry(4), asynq.Queue("mail"), asynq.Timeout(time.Minute))
		if _, err := client.EnqueueContext(r.Context(), task); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, larabug.TraceID(r.Context()))
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/checkout", nil))
	wait(1)
	lb.Flush(t)

	jobs := lb.Jobs()
	if len(jobs) != 1 {
		t.Fatalf("expected one attempt, got %d", len(jobs))
	}
	job := jobs[0]
	expect := map[string]any{
		"job_class": "email:send", "connection": "redis", "queue": "mail", "status": "completed",
		"attempts": float64(1), "max_tries": float64(5), "timeout": float64(60),
		"parent_trace_id": recorder.Body.String(), "trace_id": inside,
	}
	for key, want := range expect {
		if job[key] != want {
			t.Errorf("%s: %v, want %v", key, job[key], want)
		}
	}
	if job["job_id"] == "" {
		t.Error("the task's id is the job's")
	}
	if request := lb.Requests()[0]; request["jobs_queued"] != float64(1) {
		t.Errorf("jobs queued: %v", request["jobs_queued"])
	}
}

func TestRecordsAFailedAttemptAsReleasedWhileAsynqRetriesIt(t *testing.T) {
	lb := larabugtest.Start(t)
	failing := errors.New("the mail server refused")
	client, wait := worker(t, func(context.Context, *asynq.Task) error { return failing })

	if _, err := client.Enqueue(asynq.NewTask("email:send", nil, asynq.MaxRetry(1))); err != nil {
		t.Fatal(err)
	}
	wait(2)
	lb.Flush(t)

	jobs := lb.Jobs()
	if len(jobs) != 2 {
		t.Fatalf("expected two attempts, got %d", len(jobs))
	}
	if jobs[0]["status"] != "released" || jobs[0]["attempts"] != float64(1) || jobs[1]["status"] != "failed" || jobs[1]["attempts"] != float64(2) {
		t.Errorf("attempts: %v %v, %v %v", jobs[0]["status"], jobs[0]["attempts"], jobs[1]["status"], jobs[1]["attempts"])
	}
	if jobs[0]["job_id"] != jobs[1]["job_id"] || jobs[0]["parent_trace_id"] != "" {
		t.Errorf("ids: %v %v %v", jobs[0]["job_id"], jobs[1]["job_id"], jobs[0]["parent_trace_id"])
	}
	reports := lb.Reports()
	if len(reports) == 0 || reports[0]["exception"] != "the mail server refused" || reports[0]["trace_id"] != jobs[0]["trace_id"] {
		t.Errorf("reports: %v", reports)
	}
}

func TestATaskThatSkipsItsRetriesFails(t *testing.T) {
	lb := larabugtest.Start(t)
	client, wait := worker(t, func(context.Context, *asynq.Task) error {
		return fmt.Errorf("the address is invalid: %w", asynq.SkipRetry)
	})

	if _, err := client.Enqueue(asynq.NewTask("email:send", nil, asynq.MaxRetry(5))); err != nil {
		t.Fatal(err)
	}
	wait(1)
	lb.Flush(t)

	if jobs := lb.Jobs(); len(jobs) != 1 || jobs[0]["status"] != "failed" {
		t.Errorf("jobs: %v", jobs)
	}
}

func TestReportsAPanickingTaskAndLetsAsynqRecoverIt(t *testing.T) {
	lb := larabugtest.Start(t)
	client, wait := worker(t, func(context.Context, *asynq.Task) error { panic("the template is missing") })

	if _, err := client.Enqueue(asynq.NewTask("email:send", nil, asynq.MaxRetry(0))); err != nil {
		t.Fatal(err)
	}
	wait(1)
	lb.Flush(t)

	if jobs := lb.Jobs(); len(jobs) != 1 || jobs[0]["status"] != "failed" {
		t.Errorf("jobs: %v", jobs)
	}
	if reports := lb.Reports(); len(reports) != 1 || reports[0]["class"] != "panic" {
		t.Errorf("reports: %v", reports)
	}
}

func TestKeepsTheTasksOwnHeaders(t *testing.T) {
	handler := larabug.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		own := map[string]string{"tenant": "acme"}
		task := NewTaskWithHeaders(r.Context(), "email:send", nil, own)
		if task.Headers()["tenant"] != "acme" || task.Headers()[ParentHeader] != larabug.TraceID(r.Context()) {
			t.Errorf("headers: %v", task.Headers())
		}
		if _, changed := own[ParentHeader]; changed {
			t.Error("the caller's map was changed")
		}
	}))
	larabugtest.Start(t)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if task := NewTask(context.Background(), "email:send", nil); task.Headers()[ParentHeader] != "" {
		t.Error("a task queued outside any work has a parent")
	}
}
