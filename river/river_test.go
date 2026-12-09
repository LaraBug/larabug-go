package larabugriver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"
	_ "modernc.org/sqlite"
)

type sendArgs struct {
	To int `json:"to"`
}

func (sendArgs) Kind() string { return "send_invoice" }

type immediately struct{}

func (immediately) NextRetry(*rivertype.JobRow) time.Time { return time.Now() }

// riverOn runs a real river client on SQLite, with the middleware, working
// send_invoice jobs with work. It returns the client and a way to wait for
// the attempts.
func riverOn(t *testing.T, work func(ctx context.Context, job *river.Job[sendArgs]) error) (*river.Client[*sql.Tx], func(n int)) {
	t.Helper()
	ctx := context.Background()

	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "river.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	driver := riversqlite.New(db)
	migrator, err := rivermigrate.New(driver, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	attempts := 0
	workers := river.NewWorkers()
	river.AddWorker(workers, river.WorkFunc(func(ctx context.Context, job *river.Job[sendArgs]) error {
		defer func() {
			mu.Lock()
			attempts++
			mu.Unlock()
		}()
		return work(ctx, job)
	}))

	client, err := river.NewClient(driver, &river.Config{
		Middleware:        []rivertype.Middleware{New()},
		Queues:            map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}},
		Workers:           workers,
		PollOnly:          true,
		FetchCooldown:     5 * time.Millisecond,
		FetchPollInterval: 10 * time.Millisecond,
		RetryPolicy:       immediately{},
		TestOnly:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Stop(stop)
	})

	wait := func(n int) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			done := attempts >= n
			mu.Unlock()
			if done {
				time.Sleep(30 * time.Millisecond)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("expected %d attempts", n)
	}
	return client, wait
}

func TestRecordsACompletedJobLinkedToTheRequestThatInsertedIt(t *testing.T) {
	lb := larabugtest.Start(t)
	var inside string
	client, wait := riverOn(t, func(ctx context.Context, _ *river.Job[sendArgs]) error {
		inside = larabug.TraceID(ctx)
		return nil
	})

	handler := larabug.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := client.Insert(r.Context(), sendArgs{To: 7}, &river.InsertOpts{MaxAttempts: 4, Metadata: []byte(`{"tenant":"acme"}`)}); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, larabug.TraceID(r.Context()))
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/invoices", nil))
	wait(1)
	lb.Flush(t)

	jobs := lb.Jobs()
	if len(jobs) != 1 {
		t.Fatalf("expected one attempt, got %d", len(jobs))
	}
	job := jobs[0]
	expect := map[string]any{
		"job_class": "send_invoice", "connection": "postgres", "queue": "default", "status": "completed",
		"attempts": float64(1), "max_tries": float64(4), "parent_trace_id": recorder.Body.String(), "trace_id": inside,
	}
	for key, want := range expect {
		if job[key] != want {
			t.Errorf("%s: %v, want %v", key, job[key], want)
		}
	}
	if request := lb.Requests()[0]; request["jobs_queued"] != float64(1) {
		t.Errorf("jobs queued: %v", request["jobs_queued"])
	}

	// The application's own metadata is kept.
	listed, err := client.JobList(context.Background(), river.NewJobListParams())
	if err != nil || len(listed.Jobs) != 1 {
		t.Fatalf("jobs: %v %v", listed, err)
	}
	if metadata := string(listed.Jobs[0].Metadata); !strings.Contains(metadata, `"tenant":"acme"`) || !strings.Contains(metadata, MetadataKey) {
		t.Errorf("metadata: %s", metadata)
	}
}

func TestRecordsReleasedAttemptsUntilTheLastFails(t *testing.T) {
	lb := larabugtest.Start(t)
	client, wait := riverOn(t, func(context.Context, *river.Job[sendArgs]) error {
		return errors.New("the mail server refused")
	})

	if _, err := client.Insert(context.Background(), sendArgs{}, &river.InsertOpts{MaxAttempts: 2}); err != nil {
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

func TestACancelledJobFailsAndASnoozedOneIsReleased(t *testing.T) {
	lb := larabugtest.Start(t)
	var mu sync.Mutex
	snoozed := false
	client, wait := riverOn(t, func(_ context.Context, job *river.Job[sendArgs]) error {
		mu.Lock()
		defer mu.Unlock()
		if job.Args.To == 1 && !snoozed {
			snoozed = true
			return river.JobSnooze(time.Millisecond)
		}
		if job.Args.To == 2 {
			return river.JobCancel(errors.New("the customer is gone"))
		}
		return nil
	})

	if _, err := client.Insert(context.Background(), sendArgs{To: 1}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	wait(2)
	if _, err := client.Insert(context.Background(), sendArgs{To: 2}, &river.InsertOpts{MaxAttempts: 5}); err != nil {
		t.Fatal(err)
	}
	wait(3)
	lb.Flush(t)

	jobs := lb.Jobs()
	if len(jobs) != 3 {
		t.Fatalf("expected three attempts, got %d", len(jobs))
	}
	statuses := fmt.Sprintln(jobs[0]["status"], jobs[1]["status"], jobs[2]["status"])
	if statuses != "released completed failed\n" {
		t.Errorf("statuses: %s", statuses)
	}
	// A snooze does not use an attempt up.
	if jobs[0]["attempts"] != float64(1) || jobs[1]["attempts"] != float64(1) {
		t.Errorf("attempts: %v %v", jobs[0]["attempts"], jobs[1]["attempts"])
	}
	// Only the cancellation is an issue; the snooze is not.
	reports := lb.Reports()
	if len(reports) != 1 || !strings.Contains(reports[0]["exception"].(string), "the customer is gone") {
		t.Errorf("reports: %v", reports)
	}
}

func TestReportsAPanickingJobAndLetsRiverRecoverIt(t *testing.T) {
	lb := larabugtest.Start(t)
	client, wait := riverOn(t, func(context.Context, *river.Job[sendArgs]) error { panic("the template is missing") })

	if _, err := client.Insert(context.Background(), sendArgs{}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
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

func TestWritesTheParentIntoMetadata(t *testing.T) {
	cases := map[string]string{
		"":                  `{"larabug_parent_trace_id":"p"}`,
		`{}`:                `{"larabug_parent_trace_id":"p"}`,
		`{"tenant":"acme"}`: `{"larabug_parent_trace_id":"p","tenant":"acme"}`,
		`[1,2]`:             `[1,2]`,
	}
	for metadata, want := range cases {
		if got := string(withParent([]byte(metadata), "p")); got != want {
			t.Errorf("%q: %s", metadata, got)
		}
	}
	if parentOf([]byte(`{"larabug_parent_trace_id":"p"}`)) != "p" || parentOf(nil) != "" {
		t.Error("reading the parent")
	}
}

func TestAJobThatReleasesItselfIsSnoozedWithoutAnIssue(t *testing.T) {
	lb := larabugtest.Start(t)
	var mu sync.Mutex
	released := false
	client, wait := riverOn(t, func(context.Context, *river.Job[sendArgs]) error {
		mu.Lock()
		defer mu.Unlock()
		if !released {
			released = true
			return larabug.Release(time.Millisecond)
		}
		return nil
	})

	if _, err := client.Insert(context.Background(), sendArgs{To: 1}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	wait(2)
	lb.Flush(t)

	jobs := lb.Jobs()
	if len(jobs) != 2 || jobs[0]["status"] != "released" || jobs[1]["status"] != "completed" {
		t.Fatalf("jobs: %v", jobs)
	}
	// A snooze does not use the only attempt up.
	if jobs[1]["attempts"] != float64(1) {
		t.Errorf("attempts: %v", jobs[1]["attempts"])
	}
	if reports := lb.Reports(); len(reports) != 0 {
		t.Errorf("a release was reported: %v", reports)
	}
}
