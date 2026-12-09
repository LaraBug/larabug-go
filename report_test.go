package larabug

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"
)

type shippingError struct{ order int }

func (e *shippingError) Error() string { return fmt.Sprintf("order %d can't be shipped", e.order) }

type pgError struct{}

func (pgError) Error() string    { return "deadlock detected" }
func (pgError) SQLState() string { return "40P01" }

func TestReportsAnErrorWithItsCausesAndStack(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	cause := &shippingError{order: 42}
	err := fmt.Errorf("checkout: %w", fmt.Errorf("can't reach postgres://app:hunter2@db/app: %w", cause))
	Report(context.Background(), err)

	if !Flush(5 * time.Second) {
		t.Fatal("the report was not sent in time")
	}

	reports := fake.reports()
	if len(reports) != 1 {
		t.Fatalf("expected one report, got %d", len(reports))
	}
	report := reports[0]
	got := exception(report)

	if report["project"] != "project-key" {
		t.Errorf("project: %v", report["project"])
	}
	// The class is the first error that is not a standard wrapper.
	if got["class"] != "*larabug.shippingError" {
		t.Errorf("class: %v", got["class"])
	}
	if got["exception"] != "checkout: can't reach postgres://app:***@db/app: order 42 can't be shipped" {
		t.Errorf("message: %v", got["exception"])
	}
	if got["file_type"] != "go" || got["environment"] != "production" || got["host"] != "web-1" || got["release"] != "1.4.2" {
		t.Errorf("identity: %v %v %v %v", got["file_type"], got["environment"], got["host"], got["release"])
	}
	custom := got["custom_data"].(map[string]any)
	causes := custom["causes"].([]any)
	if len(causes) != 2 || causes[0] != "can't reach postgres://app:***@db/app: order 42 can't be shipped" || causes[1] != "order 42 can't be shipped" {
		t.Errorf("causes: %v", causes)
	}
	if strings.Contains(withoutSource(report), "hunter2") {
		t.Error("the password was sent")
	}

	frames := got["frames"].([]any)
	first := frames[0].(map[string]any)
	if first["function"] != "github.com/LaraBug/larabug-go.TestReportsAnErrorWithItsCausesAndStack" {
		t.Errorf("the stack starts at %v", first["function"])
	}
	if first["file"] != "report_test.go" || first["in_app"] != true {
		t.Errorf("first frame: %v", first)
	}
	if got["file"] != "report_test.go" || got["line"] != first["line"] {
		t.Errorf("file and line: %v %v", got["file"], got["line"])
	}
	// The source around the line, since it is on this machine.
	if code := first["code"].([]any); len(code) != 11 {
		t.Errorf("expected eleven lines of source, got %d", len(code))
	}
	if !strings.HasPrefix(got["error"].(string), "#0 report_test.go(") {
		t.Errorf("trace as text: %v", got["error"])
	}
	// The standard library's frames are not the application's.
	last := frames[len(frames)-1].(map[string]any)
	if last["in_app"] != false || !strings.HasPrefix(last["file"].(string), "runtime/") {
		t.Errorf("last frame: %v", last)
	}
}

func TestSendsTheHeadersTheServerExpects(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	Report(context.Background(), errors.New("the disk is full"))
	Flush(5 * time.Second)

	all := fake.all()
	if len(all) != 1 {
		t.Fatalf("expected one post, got %d", len(all))
	}
	header := all[0].header
	if header.Get("Authorization") != "Bearer login-key" {
		t.Errorf("authorization: %q", header.Get("Authorization"))
	}
	if header.Get("Content-Type") != "application/json" || header.Get("Accept") != "application/json" {
		t.Errorf("content type and accept: %q %q", header.Get("Content-Type"), header.Get("Accept"))
	}
	sdk := header.Get("X-LaraBug-Sdk")
	if !strings.HasPrefix(sdk, "larabug-go/"+Version+" go/1.") || strings.Count(sdk, " ") != 1 {
		t.Errorf("X-LaraBug-Sdk: %q", sdk)
	}
}

// The keys ApiController::log reads, and what makes it refuse or drop a report.
func TestHasEveryKeyTheServerReads(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	Report(context.Background(), errors.New(""))
	Flush(5 * time.Second)

	report := fake.reports()[0]
	got := exception(report)
	for _, key := range []string{"host", "environment", "error", "method", "class", "file", "file_type", "line", "fullUrl", "executor", "frames", "storage", "exception", "project_version", "custom_data", "trace_id"} {
		if _, ok := got[key]; !ok {
			t.Errorf("the server reads exception.%s", key)
		}
	}
	for _, key := range []string{"project", "additional", "user", "occurred_at"} {
		if _, ok := report[key]; !ok {
			t.Errorf("the server reads %s", key)
		}
	}
	// An empty message is refused, so the class stands in for it.
	if got["exception"] != "*errors.errorString" {
		t.Errorf("message: %v", got["exception"])
	}
	if _, ok := got["line"].(float64); !ok {
		t.Errorf("the line is not a number: %v", got["line"])
	}
	if _, ok := got["custom_data"].(map[string]any)["stacktrace"]; ok {
		t.Error("custom_data.stacktrace makes the server look for a source map")
	}
}

func TestSendsTheCodeAndFingerprint(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Fingerprint = func(err error) string {
		if errors.Is(err, fs.ErrNotExist) {
			return "missing-file"
		}
		return ""
	}
	startSDK(t, config)

	Report(context.Background(), fmt.Errorf("saving: %w", pgError{}))
	Report(context.Background(), WithFingerprint(errors.New("gateway timed out after 31s"), "payment-gateway-timeout"))
	Report(context.Background(), fmt.Errorf("reading: %w", fs.ErrNotExist))
	Report(context.Background(), errors.New("plain"))
	Flush(5 * time.Second)

	reports := fake.reports()
	if len(reports) != 4 {
		t.Fatalf("expected four reports, got %d", len(reports))
	}
	byMessage := map[string]map[string]any{}
	for _, report := range reports {
		byMessage[exception(report)["exception"].(string)] = exception(report)
	}

	if got := byMessage["saving: deadlock detected"]; got["code"] != "40P01" || got["class"] != "larabug.pgError" {
		t.Errorf("SQLSTATE: %v %v", got["code"], got["class"])
	}
	if got := byMessage["gateway timed out after 31s"]; got["fingerprint"] != "payment-gateway-timeout" || got["class"] != "*errors.errorString" {
		t.Errorf("own fingerprint: %v %v", got["fingerprint"], got["class"])
	} else if causes, ok := got["custom_data"].(map[string]any)["causes"]; ok {
		t.Errorf("a fingerprint is not a cause: %v", causes)
	}
	if got := byMessage["reading: file does not exist"]; got["fingerprint"] != "missing-file" {
		t.Errorf("the configured fingerprint: %v", got["fingerprint"])
	}
	if got := byMessage["plain"]; got["code"] != nil || got["fingerprint"] != nil {
		t.Errorf("no code and no fingerprint are left out: %v %v", got["code"], got["fingerprint"])
	}
}

func TestCutsALongFingerprintAndIgnoresAPanickingOne(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Fingerprint = func(error) string { panic("a bug in the application's callback") }
	startSDK(t, config)

	Report(context.Background(), WithFingerprint(errors.New("long"), strings.Repeat("é", 300)))
	Report(context.Background(), errors.New("the callback panics"))
	Flush(5 * time.Second)

	reports := fake.reports()
	if len(reports) != 2 {
		t.Fatalf("expected two reports, got %d", len(reports))
	}
	for _, report := range reports {
		got := exception(report)
		switch got["exception"] {
		case "long":
			if fingerprint := got["fingerprint"].(string); len([]rune(fingerprint)) != 190 {
				t.Errorf("the fingerprint is %d characters", len([]rune(fingerprint)))
			}
		default:
			if got["fingerprint"] != nil {
				t.Errorf("fingerprint: %v", got["fingerprint"])
			}
		}
	}
}

func TestSendsTheUserAndContextValuesMasked(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	ctx := WithUser(context.Background(), User{"id": 7})
	ctx = WithValue(ctx, "tenant", "acme")
	ctx = WithValue(ctx, "api_token", "abc123")
	ctx = WithValue(ctx, "headers", map[string]string{"Cookie": "session=abc", "Accept": "text/html"})
	Report(ctx, errors.New("the order can't be shipped"))
	Flush(5 * time.Second)

	report := fake.reports()[0]
	if user := report["user"].(map[string]any); user["id"] != float64(7) {
		t.Errorf("user: %v", report["user"])
	}
	values := exception(report)["custom_data"].(map[string]any)["context"].(map[string]any)
	if values["tenant"] != "acme" || values["api_token"] != "***" {
		t.Errorf("context: %v", values)
	}
	if headers := values["headers"].(map[string]any); headers["Cookie"] != "***" || headers["Accept"] != "text/html" {
		t.Errorf("nested: %v", headers)
	}
	if strings.Contains(withoutSource(report), "abc123") {
		t.Error("the token was sent")
	}
}

func TestReportsAPanicWhereItHappened(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	func() {
		defer Recover()
		var orders []int
		_ = orders[3] // the line of the panic
	}()
	Flush(5 * time.Second)

	reports := fake.reports()
	if len(reports) != 1 {
		t.Fatalf("expected one report, got %d", len(reports))
	}
	got := exception(reports[0])
	if got["class"] != "panic" {
		t.Errorf("class: %v", got["class"])
	}
	if !strings.Contains(got["exception"].(string), "index out of range [3] with length 0") {
		t.Errorf("message: %v", got["exception"])
	}
	first := got["frames"].([]any)[0].(map[string]any)
	if !strings.HasPrefix(first["function"].(string), "github.com/LaraBug/larabug-go.TestReportsAPanicWhereItHappened.func") {
		t.Errorf("the stack starts at %v", first["function"])
	}
	lines, _ := os.ReadFile("report_test.go")
	wanted := 0
	for number, line := range strings.Split(string(lines), "\n") {
		if strings.Contains(line, "// the line of the panic") {
			wanted = number + 1
			break
		}
	}
	if int(first["line"].(float64)) != wanted || got["line"] != first["line"] {
		t.Errorf("the panic was on line %d, the report says %v", wanted, first["line"])
	}
}

func TestReportsAPanicWithAnErrorAndPanicsAgain(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	cause := &shippingError{order: 7}
	value := func() (value any) {
		defer func() { value = recover() }()
		defer Repanic()
		panic(fmt.Errorf("shipping: %w", cause))
	}()

	if err, ok := value.(error); !ok || !errors.Is(err, cause) {
		t.Fatalf("the panic was not passed on: %v", value)
	}
	got := exception(fake.reports()[0])
	if got["class"] != "panic" || got["exception"] != "shipping: order 7 can't be shipped" {
		t.Errorf("class and message: %v %v", got["class"], got["exception"])
	}
	if causes := got["custom_data"].(map[string]any)["causes"].([]any); len(causes) != 1 || causes[0] != "order 7 can't be shipped" {
		t.Errorf("causes: %v", causes)
	}
}

func TestSendsTheSameErrorOnlyOnceAMinute(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	for range 3 {
		Report(context.Background(), errors.New("the same")) // one line, so the same file and line
	}
	Report(context.Background(), errors.New("another"))
	Flush(5 * time.Second)

	if got := len(fake.reports()); got != 2 {
		t.Errorf("expected two reports, got %d", got)
	}
}

func TestDropsReportsWhenTheQueueIsFullWithoutWaiting(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeLaraBug(t)
	fake.answer = func(map[string]any) (int, map[string]string, string) {
		<-release
		return 200, nil, "{}"
	}
	defer close(release)

	config := testConfig(fake)
	config.QueueSize = 2
	c := startSDK(t, config)

	started := time.Now()
	for number := range 10 {
		Report(context.Background(), fmt.Errorf("error %d", number))
	}
	if took := time.Since(started); took > 100*time.Millisecond {
		t.Errorf("queueing took %v", took)
	}
	// One being sent and two in the queue at most; the rest are dropped.
	if dropped := c.errors.dropped.Load(); dropped < 7 {
		t.Errorf("expected at least seven dropped, got %d", dropped)
	}
}

func TestGivesUpOnAServerThatNeverAnswers(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeLaraBug(t)
	fake.answer = func(map[string]any) (int, map[string]string, string) {
		<-release
		return 200, nil, "{}"
	}
	defer close(release)

	config := testConfig(fake)
	config.Timeout = 300 * time.Millisecond
	c := startSDK(t, config)

	started := time.Now()
	Report(context.Background(), errors.New("the server hangs"))
	if time.Since(started) > 50*time.Millisecond {
		t.Error("reporting waited")
	}
	if Flush(100 * time.Millisecond) {
		t.Error("the flush ended before the timeout")
	}
	if !Flush(2 * time.Second) {
		t.Error("the flush did not end after the timeout")
	}
	if c.errors.failed.Load() != 1 || c.errors.sent.Load() != 0 {
		t.Errorf("failed %d, sent %d", c.errors.failed.Load(), c.errors.sent.Load())
	}
}

func TestSwallowsAServerThatIsNotThere(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	fake.Close()
	c := startSDK(t, config)

	Report(context.Background(), errors.New("nobody is listening"))
	if !Flush(3 * time.Second) {
		t.Fatal("the flush did not end")
	}
	if c.errors.failed.Load() != 1 {
		t.Errorf("failed: %d", c.errors.failed.Load())
	}
}

func TestPausesWhenThePlanLimitIsReachedOrTheServerIsBusy(t *testing.T) {
	for _, status := range []int{402, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			fake := newFakeLaraBug(t)
			fake.answerWith(status, map[string]string{"Retry-After": "120"}, "{}")
			c := startSDK(t, testConfig(fake))

			Report(context.Background(), errors.New("first"))
			Flush(5 * time.Second)
			Report(context.Background(), errors.New("second"))
			Flush(5 * time.Second)

			if got := len(fake.all()); got != 1 {
				t.Errorf("expected one post, got %d", got)
			}
			if c.errors.dropped.Load() != 1 || c.errors.lastStatus.Load() != int64(status) {
				t.Errorf("dropped %d, last status %d", c.errors.dropped.Load(), c.errors.lastStatus.Load())
			}
		})
	}
}

func TestAForbiddenReportDoesNotPause(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(403, nil, `{"error":"feature_disabled"}`)
	startSDK(t, testConfig(fake))

	Report(context.Background(), errors.New("first"))
	Flush(5 * time.Second)
	Report(context.Background(), errors.New("second"))
	Flush(5 * time.Second)

	if got := len(fake.all()); got != 2 {
		t.Errorf("expected two posts, got %d", got)
	}
}

func TestReadsHowLongToPause(t *testing.T) {
	cases := map[string]time.Duration{
		"120":                           120 * time.Second,
		"0":                             time.Second,
		"999999":                        time.Hour,
		"Wed, 21 Oct 2026 07:28:00 GMT": defaultPause,
		"":                              defaultPause,
	}
	for header, want := range cases {
		if got := pauseFor(header, defaultPause); got != want {
			t.Errorf("Retry-After %q: %v, want %v", header, got, want)
		}
	}
}

func TestDoesNothingBeforeInit(t *testing.T) {
	Close()
	Report(context.Background(), errors.New("nobody to send it"))
	func() {
		defer Recover()
		panic("nobody to send it either")
	}()
	if !Flush(time.Millisecond) || Enabled() {
		t.Error("the SDK is running")
	}
}

func TestKeepsAReportWithinWhatTheServerTakes(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	ctx := WithValue(context.Background(), "dump", strings.Repeat("x", maxBodySize))
	Report(ctx, errors.New(strings.Repeat("é", 20_000)))
	Flush(5 * time.Second)

	report := fake.reports()[0]
	got := exception(report)
	if n := len([]rune(got["exception"].(string))); n != maxMessageLength {
		t.Errorf("the message is %d characters", n)
	}
	values := got["custom_data"].(map[string]any)["context"].(map[string]any)
	if values["_truncated"] != true {
		t.Errorf("context: %v", values)
	}
	if len(got["frames"].([]any)) == 0 {
		t.Error("the frames were dropped")
	}
}

// withoutSource is a report as text without the source it quotes, which is
// this file and holds the secrets the tests look for.
func withoutSource(report map[string]any) string {
	got := exception(report)
	copied := map[string]any{}
	for key, value := range got {
		if key != "frames" && key != "executor" {
			copied[key] = value
		}
	}
	return fmt.Sprint(copied, report["user"])
}
