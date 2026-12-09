package larabug

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// lineOf is the line of this file with the marker on it.
func lineOf(t *testing.T, file, marker string) int {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for number, line := range strings.Split(string(content), "\n") {
		if strings.Contains(line, marker) && !strings.Contains(line, "lineOf(") {
			return number + 1
		}
	}
	t.Fatalf("no line with %q", marker)
	return 0
}

type notFoundError struct{ id int }

func (e *notFoundError) Error() string { return fmt.Sprintf("order %d not found", e.id) }

func TestNeverReportsTheErrorsItIsToldToIgnore(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Ignore = []ErrorMatcher{
		ErrorIs(context.Canceled),
		ErrorAs[*notFoundError](),
		func(err error) bool { return strings.Contains(err.Error(), "boring") },
		func(error) bool { panic("a matcher with a bug") },
	}
	startSDK(t, config)

	Report(context.Background(), fmt.Errorf("the client went away: %w", context.Canceled))
	Report(context.Background(), fmt.Errorf("showing: %w", &notFoundError{id: 7}))
	Report(context.Background(), errors.New("a boring error"))
	func() {
		defer Recover()
		panic(&notFoundError{id: 8})
	}()
	_ = RunJob(context.Background(), Job{Name: "a"}, func(context.Context) error { return sql.ErrNoRows })
	_ = RunJob(context.Background(), Job{Name: "a"}, func(context.Context) error { return context.Canceled })
	Report(context.Background(), errors.New("reported"))
	Flush(5 * time.Second)

	reports := fake.reports()
	if len(reports) != 2 {
		t.Fatalf("expected two reports, got %d", len(reports))
	}
	for _, report := range reports {
		if message := exception(report)["exception"]; message != "reported" && message != "sql: no rows in result set" {
			t.Errorf("reported: %v", message)
		}
	}
	// An ignored job error still says how the attempt ended.
	if jobs := fake.records("queue_jobs_batch", "jobs"); len(jobs) != 2 || jobs[1]["status"] != "failed" {
		t.Errorf("jobs: %v", jobs)
	}
}

func makeOrderError() error {
	return Errorf("order %d can't be shipped", 42) // where the error is made
}

func TestPlacesAnErrorWhereItWasMade(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	made := lineOf(t, "changes_test.go", "// where the error is made")
	err := fmt.Errorf("checkout: %w", makeOrderError())
	Report(context.Background(), err)
	Report(context.Background(), WithStack(errors.New("a plain error"))) // where WithStack is called
	Flush(5 * time.Second)

	reports := fake.reports()
	if len(reports) != 2 {
		t.Fatalf("reports: %d", len(reports))
	}
	byMessage := map[string]map[string]any{}
	for _, report := range reports {
		byMessage[exception(report)["exception"].(string)] = exception(report)
	}

	got := byMessage["checkout: order 42 can't be shipped"]
	first := got["frames"].([]any)[0].(map[string]any)
	if first["function"] != "github.com/LaraBug/larabug-go.makeOrderError" || int(first["line"].(float64)) != made || int(got["line"].(float64)) != made {
		t.Errorf("first frame %v at %v, the error was made at %d", first["function"], first["line"], made)
	}
	if got["class"] != "*errors.errorString" {
		t.Errorf("class: %v", got["class"])
	}
	if causes, ok := got["custom_data"].(map[string]any)["causes"].([]any); !ok || len(causes) != 1 || causes[0] != "order 42 can't be shipped" {
		t.Errorf("causes: %v", causes)
	}

	plain := byMessage["a plain error"]
	if line := int(plain["line"].(float64)); line != lineOf(t, "changes_test.go", "// where WithStack is called") {
		t.Errorf("WithStack's line: %d", line)
	}
}

// What github.com/pkg/errors' errors carry, without the dependency: a
// StackTrace() of program counters, in a type of the library's own.
type pkgFrame uintptr
type pkgStackTrace []pkgFrame

type pkgError struct {
	message string
	stack   []uintptr
}

func (e *pkgError) Error() string { return e.message }
func (e *pkgError) StackTrace() pkgStackTrace {
	frames := make(pkgStackTrace, len(e.stack))
	for index, pc := range e.stack {
		frames[index] = pkgFrame(pc)
	}
	return frames
}

func newPkgError(message string) error {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(2, pcs) // skips runtime.Callers and newPkgError, as pkg/errors does
	return &pkgError{message: message, stack: pcs[:n]}
}

// What github.com/go-errors/errors carry: Callers() []uintptr.
type goError struct {
	message string
	stack   []uintptr
}

func (e *goError) Error() string      { return e.message }
func (e *goError) Callers() []uintptr { return e.stack }

func makePkgError() error { return newPkgError("from pkg/errors") } // pkg/errors line

func makeGoError() error {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(1, pcs) // go-errors line
	return &goError{message: "from go-errors", stack: pcs[:n]}
}

func TestReadsTheStackOfThePopularErrorLibraries(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	// The innermost stack of the chain wins, here pkg/errors' under one of
	// WithStack's, which WithStack does not add since there is one.
	Report(context.Background(), WithStack(fmt.Errorf("outer: %w", makePkgError())))
	Report(context.Background(), fmt.Errorf("outer: %w", makeGoError()))
	Flush(5 * time.Second)

	want := map[string]int{
		"outer: from pkg/errors": lineOf(t, "changes_test.go", "// pkg/errors line"),
		"outer: from go-errors":  lineOf(t, "changes_test.go", "// go-errors line"),
	}
	for _, report := range fake.reports() {
		got := exception(report)
		message := got["exception"].(string)
		if line := int(got["line"].(float64)); line != want[message] {
			t.Errorf("%s: line %d, want %d", message, line, want[message])
		}
	}
	if stackOf(errors.New("none")) != nil {
		t.Error("an error without a stack has one")
	}
}

func TestReleasesAJobOnPurposeWithoutAnIssue(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	err := RunJob(context.Background(), Job{Name: "stock:check", Attempt: 1, MaxTries: 3}, func(context.Context) error {
		return Release(time.Minute)
	})
	var released *ReleaseError
	if !errors.As(err, &released) || released.Delay != time.Minute {
		t.Errorf("the release was not passed on: %v", err)
	}
	// On its last attempt a released job does not run again.
	_ = RunJob(context.Background(), Job{Name: "stock:check", Attempt: 3, MaxTries: 3}, func(context.Context) error {
		return fmt.Errorf("later: %w", Release(0))
	})
	Flush(5 * time.Second)

	jobs := fake.records("queue_jobs_batch", "jobs")
	if len(jobs) != 2 || jobs[0]["status"] != "released" || jobs[1]["status"] != "failed" {
		t.Errorf("jobs: %v", jobs)
	}
	if reports := fake.reports(); len(reports) != 0 {
		t.Errorf("a release was reported: %d", len(reports))
	}
}

func TestRecordsCacheCallsAndMail(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	handler := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		RecordCache(ctx, CacheCall{Operation: CacheMiss, Key: "user:8213:profile", Store: "redis"})
		RecordCache(ctx, CacheCall{Operation: CacheWrite, Key: "user:8213:profile", Store: "redis", TTL: time.Hour})
		RecordCache(ctx, CacheCall{Operation: CacheHit, Key: "user:8213:profile", Store: "redis"})
		RecordCache(ctx, CacheCall{Operation: CacheForget, Key: "cart:ada@example.com", Store: "redis"})
		RecordCache(ctx, CacheCall{Operation: "bogus", Key: "x"})
		RecordMail(ctx, Mail{
			Mailable: "OrderShipped",
			Subject:  "Your order shipped, token=abc",
			To:       []string{"ada@example.com", "grace@Example.com"},
			Bcc:      []string{"audit@shop.test"},
			Duration: 12 * time.Millisecond,
		})
		RecordMail(ctx, Mail{Mailable: "OrderShipped", Failed: true})
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders/7/ship", nil))

	_ = RunJob(context.Background(), Job{Name: "mail:digest"}, func(ctx context.Context) error {
		RecordMail(ctx, Mail{Mailable: "Digest", To: []string{"ada@example.com"}})
		RecordCache(ctx, CacheCall{Operation: CacheHit, Key: "ignored outside a request"})
		return nil
	})
	_ = RunCommand(context.Background(), Command{Name: "mail:send"}, func(ctx context.Context) error {
		RecordMail(ctx, Mail{Mailable: "Reminder", To: []string{"ada@example.com"}, Queued: true})
		return nil
	})
	Flush(5 * time.Second)

	request := fake.records("requests_batch", "requests")[0]
	if request["cache_hits"] != float64(1) || request["cache_misses"] != float64(1) || request["mail_sent"] != float64(1) {
		t.Errorf("counts: %v %v %v", request["cache_hits"], request["cache_misses"], request["mail_sent"])
	}
	cache := request["cache"].([]any)
	if len(cache) != 4 {
		t.Fatalf("cache calls: %v", cache)
	}
	write := cache[1].(map[string]any)
	if write["op"] != "write" || write["key_prefix"] != "user:{int}:profile" || write["store"] != "redis" || write["ttl"] != float64(3600) {
		t.Errorf("write: %v", write)
	}
	if forget := cache[3].(map[string]any); forget["key_prefix"] != "cart:{email}" {
		t.Errorf("forget: %v", forget)
	}

	mail := request["mail"].([]any)
	if len(mail) != 2 {
		t.Fatalf("mail: %v", mail)
	}
	sent := mail[0].(map[string]any)
	expect := map[string]any{
		"mailable": "OrderShipped", "subject": "Your order shipped, token=***", "to_count": float64(2), "cc_count": float64(0),
		"bcc_count": float64(1), "recipient_domains": "example.com,shop.test", "queued": float64(0), "failed": float64(0), "duration_ms": float64(12),
	}
	for key, want := range expect {
		if sent[key] != want {
			t.Errorf("%s: %v, want %v", key, sent[key], want)
		}
	}
	if mail[1].(map[string]any)["failed"] != float64(1) {
		t.Error("the failed mail")
	}
	if strings.Contains(fmt.Sprint(fake.all()), "ada@") {
		t.Error("an address was sent")
	}

	job := fake.records("queue_jobs_batch", "jobs")[0]
	if job["mail_sent"] != float64(1) || len(job["mail"].([]any)) != 1 {
		t.Errorf("job mail: %v", job["mail"])
	}
	command := fake.records("commands_batch", "commands")[0]
	if command["mail_sent"] != float64(1) || command["mail"].([]any)[0].(map[string]any)["queued"] != float64(1) {
		t.Errorf("command mail: %v", command["mail"])
	}
}

func TestSendsAnOutgoingRequestsHostWithoutItsPort(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		request, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, fake.URL+"/elsewhere", nil)
		if response, err := (&http.Client{Transport: Transport(nil)}).Do(request); err == nil {
			response.Body.Close()
		}
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	Flush(5 * time.Second)

	outgoing := fake.records("requests_batch", "requests")[0]["outgoing"].([]any)[0].(map[string]any)
	if outgoing["host"] != "127.0.0.1" || !strings.HasPrefix(outgoing["url"].(string), "http://127.0.0.1:") {
		t.Errorf("host %v, url %v", outgoing["host"], outgoing["url"])
	}
}
