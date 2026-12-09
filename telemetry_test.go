package larabug

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// connectorFor is a connector that opens connections of a test driver.
type connectorFor struct{ driver driver.Driver }

func (c connectorFor) Connect(context.Context) (driver.Conn, error) { return c.driver.Open("") }
func (c connectorFor) Driver() driver.Driver                        { return c.driver }

var dashedID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// shop is a small application: a mux with routes that query, call out, log,
// fail and panic.
func shop(t *testing.T, db *sql.DB, upstream string) http.Handler {
	t.Helper()
	client := &http.Client{Transport: Transport(nil)}
	logger := slog.New(NewLogHandler(nil))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{order}", func(w http.ResponseWriter, r *http.Request) {
		ctx := WithUser(r.Context(), User{"id": 7, "email": "ada@example.com"})
		for range 3 {
			rows, err := db.QueryContext(ctx, "SELECT * FROM orders WHERE id = $1 AND email = 'ada@example.com'", r.PathValue("order"))
			if err != nil {
				t.Error(err)
				return
			}
			rows.Close()
		}
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, upstream+"/users/42?token=abc", nil)
		if response, err := client.Do(request); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
		logger.InfoContext(ctx, "order shown", "order", r.PathValue("order"), "password", "hunter2")
		_, _ = io.WriteString(w, "order")
	})
	mux.HandleFunc("POST /reset-password/{token}", func(w http.ResponseWriter, r *http.Request) {
		Report(r.Context(), errors.New("the token expired"))
		w.WriteHeader(http.StatusInternalServerError)
	})
	mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) {
		panic("the handler panicked")
	})
	mux.HandleFunc("GET /up", func(http.ResponseWriter, *http.Request) {})
	return Middleware(mux)
}

func TestRecordsARequestWithItsQueriesOutgoingRequestsAndLogs(t *testing.T) {
	fake := newFakeLaraBug(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("traceparent") != "" {
			t.Error("a traceparent went to a host that is not a target")
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer upstream.Close()

	startSDK(t, testConfig(fake))
	database := &fakeDB{}
	db := OpenDB(connectorFor{fakeDriver{db: database}}, "pgsql")
	defer db.Close()

	request := httptest.NewRequest(http.MethodGet, "/orders/42?page=2&token=abc", nil)
	request.Header.Set("Authorization", "Bearer s3cr3t")
	request.Header.Set("User-Agent", "curl/8")
	request.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	request.RemoteAddr = "203.0.113.9:5123"
	shop(t, db, upstream.URL).ServeHTTP(httptest.NewRecorder(), request)
	Flush(5 * time.Second)

	requests := fake.records("requests_batch", "requests")
	if len(requests) != 1 {
		t.Fatalf("expected one request, got %d", len(requests))
	}
	got := requests[0]

	expect := map[string]any{
		"method":            "GET",
		"route_path":        "/orders/{order}",
		"path":              "/orders/42",
		"status_code":       float64(200),
		"sample_rate":       float64(1),
		"query_keys":        "page,token",
		"parent_trace_id":   "4bf92f35-77b3-4da6-a3ce-929d0e0e4736",
		"user_agent":        "curl/8",
		"ip":                "203.0.113.9",
		"user_identifier":   "7",
		"host":              "web-1",
		"release":           "1.4.2",
		"environment":       "production",
		"queries":           float64(3),
		"outgoing_requests": float64(1),
		"logs":              float64(1),
		"response_size":     float64(5),
	}
	for key, want := range expect {
		if got[key] != want {
			t.Errorf("%s: %v, want %v", key, got[key], want)
		}
	}
	if !dashedID.MatchString(got["trace_id"].(string)) {
		t.Errorf("trace id: %v", got["trace_id"])
	}
	if !strings.HasPrefix(got["timestamp"].(string), time.Now().UTC().Format("2006-01-02 ")) {
		t.Errorf("timestamp: %v", got["timestamp"])
	}

	headers := got["headers"].(string)
	if !strings.Contains(headers, `"authorization":"***"`) || strings.Contains(headers, "s3cr3t") {
		t.Errorf("headers: %v", headers)
	}

	statements := got["sql"].([]any)
	if len(statements) != 3 {
		t.Fatalf("expected three statements, got %d", len(statements))
	}
	statement := statements[0].(map[string]any)
	if statement["sql"] != "SELECT * FROM orders WHERE id = $1 AND email = ?" || statement["connection"] != "pgsql" {
		t.Errorf("statement: %v", statement)
	}
	if statement["hash"] != sqlHash("pgsql", "SELECT * FROM orders WHERE id = $1 AND email = ?") {
		t.Errorf("hash: %v", statement["hash"])
	}
	// The driver had the arguments; LaraBug never does.
	if len(database.arguments) != 3 || database.arguments[0] != "42" {
		t.Errorf("the driver's arguments: %v", database.arguments)
	}

	outgoing := got["outgoing"].([]any)[0].(map[string]any)
	if outgoing["url"] != upstream.URL+"/users/{int}?token=" || outgoing["status_code"] != float64(418) || outgoing["failed"] != float64(0) {
		t.Errorf("outgoing: %v", outgoing)
	}

	logs := fake.records("logs_batch", "logs")
	if len(logs) != 1 {
		t.Fatalf("expected one log line, got %d", len(logs))
	}
	line := logs[0]
	if line["message"] != "order shown" || line["level"] != "info" || line["trace_id"] != got["trace_id"] {
		t.Errorf("log line: %v", line)
	}
	if line["channel"] != "github.com/LaraBug/larabug-go" {
		t.Errorf("channel: %v", line["channel"])
	}
	if context := line["context"].(map[string]any); context["order"] != "42" || context["password"] != "***" {
		t.Errorf("log context: %v", context)
	}

	body := fmt.Sprint(fake.all())
	for _, secret := range []string{"ada@example.com", "s3cr3t", "hunter2", "token=abc"} {
		if strings.Contains(body, secret) {
			t.Errorf("%q was sent", secret)
		}
	}
}

func TestLinksAnErrorToTheRequestItHappenedIn(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Telemetry.RequestSampleRate = 0
	startSDK(t, config)

	request := httptest.NewRequest(http.MethodPost, "/reset-password/8f2c9d?email=a@b.test", nil)
	request.Header.Set("Cookie", "session=abc")
	shop(t, nil, "").ServeHTTP(httptest.NewRecorder(), request)
	Flush(5 * time.Second)

	requests := fake.records("requests_batch", "requests")
	if len(requests) != 1 {
		t.Fatalf("a 5xx is kept whatever the rate, got %d requests", len(requests))
	}
	got := requests[0]
	if got["exceptions"] != float64(1) || got["route_path"] != "/reset-password/{token}" || got["path"] != "/reset-password/***" {
		t.Errorf("request: %v %v %v", got["exceptions"], got["route_path"], got["path"])
	}
	// A request kept for its status carries no details.
	if got["headers"] != "" || got["user_agent"] != "" {
		t.Errorf("details of an unsampled request: %v %v", got["headers"], got["user_agent"])
	}

	report := exception(fake.reports()[0])
	if report["trace_id"] != got["trace_id"] {
		t.Errorf("the report's trace id %v is not the request's %v", report["trace_id"], got["trace_id"])
	}
	if report["method"] != "POST" || report["fullUrl"] != "http://example.com/reset-password/***?email=***" {
		t.Errorf("method and url: %v %v", report["method"], report["fullUrl"])
	}
	requestData := report["custom_data"].(map[string]any)["request"].(map[string]any)
	if requestData["route"] != "/reset-password/{token}" || requestData["path"] != "/reset-password/***" {
		t.Errorf("request data: %v", requestData)
	}
	if headers := report["storage"].(map[string]any)["HEADERS"].(map[string]any); headers["cookie"] != "***" {
		t.Errorf("headers: %v", headers)
	}
}

func TestSamplesRequests(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Telemetry.RequestSampleRate = 0
	startSDK(t, config)

	handler := shop(t, OpenDB(connectorFor{fakeDriver{db: &fakeDB{}}}, "pgsql"), "http://127.0.0.1:1")
	for range 20 {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders/1", nil))
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/up", nil))
	Flush(5 * time.Second)

	if got := len(fake.records("requests_batch", "requests")); got != 0 {
		t.Errorf("expected no requests at a rate of 0, got %d", got)
	}

	// At a rate of a half, about half, each with the rate it was kept at.
	Close()
	config.Telemetry.RequestSampleRate = 0.5
	startSDK(t, config)
	handler = Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for range 400 {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	Flush(5 * time.Second)
	requests := fake.records("requests_batch", "requests")
	if len(requests) < 140 || len(requests) > 260 {
		t.Errorf("expected about 200 requests, got %d", len(requests))
	}
	if requests[0]["sample_rate"] != 0.5 {
		t.Errorf("sample rate: %v", requests[0]["sample_rate"])
	}
}

func TestNeverSendsHealthChecks(t *testing.T) {
	for _, path := range []string{"/up", "/health", "/healthz", "/health/db", "/livez", "/readyz", "/metrics"} {
		if !isIgnoredPath(path) {
			t.Errorf("%s is sent", path)
		}
	}
	for _, path := range []string{"/", "/upload", "/orders"} {
		if isIgnoredPath(path) {
			t.Errorf("%s is not sent", path)
		}
	}
}

func TestReportsAPanicInAHandlerAndAnswers500(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	recorder := httptest.NewRecorder()
	shop(t, nil, "").ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/panic", nil))
	Flush(5 * time.Second)

	if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), "Internal Server Error") {
		t.Errorf("answer: %d %q", recorder.Code, recorder.Body.String())
	}
	report := exception(fake.reports()[0])
	if report["class"] != "panic" || report["exception"] != "the handler panicked" {
		t.Errorf("report: %v %v", report["class"], report["exception"])
	}
	first := report["frames"].([]any)[0].(map[string]any)
	if !strings.Contains(first["function"].(string), "shop.func3") {
		t.Errorf("the stack starts at %v", first["function"])
	}
	request := fake.records("requests_batch", "requests")[0]
	if request["status_code"] != float64(500) || request["route_path"] != "/panic" || request["trace_id"] != report["trace_id"] {
		t.Errorf("request: %v %v %v", request["status_code"], request["route_path"], request["trace_id"])
	}
}

func TestPassesAPanicOnWhenTheApplicationRecoversItself(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.RepanicInMiddleware = true
	startSDK(t, config)

	func() {
		defer func() {
			if value := recover(); value != "the handler panicked" {
				t.Errorf("the panic was not passed on: %v", value)
			}
		}()
		shop(t, nil, "").ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	}()
	Flush(5 * time.Second)

	if len(fake.reports()) != 1 {
		t.Errorf("reports: %d", len(fake.reports()))
	}
}

func TestClosesAnAnswerAlreadyStartedWhenTheHandlerPanics(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "half an answer")
		panic("in the middle")
	}))
	func() {
		defer func() {
			if value := recover(); value != http.ErrAbortHandler {
				t.Errorf("expected http.ErrAbortHandler, got %v", value)
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()

	// http.ErrAbortHandler of the handler's own is passed on, not reported.
	func() {
		defer func() { _ = recover() }()
		Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	Flush(5 * time.Second)

	if reports := fake.reports(); len(reports) != 1 || exception(reports[0])["exception"] != "in the middle" {
		t.Errorf("reports: %v", len(reports))
	}
}

func TestSendsATraceparentToTheTargetsOnly(t *testing.T) {
	fake := newFakeLaraBug(t)
	got := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("traceparent")
	}))
	defer upstream.Close()

	config := testConfig(fake)
	config.TracePropagationTargets = []string{"127.0.0.1"}
	startSDK(t, config)

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream.URL, nil)
		response, err := (&http.Client{Transport: Transport(nil)}).Do(request)
		if err == nil {
			response.Body.Close()
		}
		_, _ = io.WriteString(w, TraceID(r.Context()))
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))

	header := <-got
	if parseTraceparent(header) != recorder.Body.String() {
		t.Errorf("traceparent %q does not carry the request's id %q", header, recorder.Body.String())
	}

	for host, want := range map[string]bool{"api.acme.test": true, "eu.api.acme.test": true, "acme.test": false, "evil-acme.test": false} {
		if isPropagationTarget([]string{"api.acme.test", "*.api.acme.test"}, host) != want {
			t.Errorf("%s: want %v", host, want)
		}
	}
}

func TestRecordsAnOutgoingRequestThatGotNoAnswer(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Nanosecond)
		defer cancel()
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://user:secret@127.0.0.1:1/x", nil)
		_, _ = (&http.Client{Transport: Transport(nil)}).Do(request)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	Flush(5 * time.Second)

	outgoing := fake.records("requests_batch", "requests")[0]["outgoing"].([]any)[0].(map[string]any)
	if outgoing["failed"] != float64(1) || outgoing["status_code"] != float64(0) || outgoing["error"] != "timeout" {
		t.Errorf("outgoing: %v", outgoing)
	}
	if strings.Contains(fmt.Sprint(outgoing), "secret") {
		t.Error("the credentials were sent")
	}
}

func TestRecordsQueriesThroughEveryWayADriverOffers(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	for _, d := range []driver.Driver{fakeDriver{db: &fakeDB{}}, oldDriver{db: &fakeDB{}}} {
		db := OpenDB(connectorFor{d}, "mysql")
		handler := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			var id int
			if err := db.QueryRowContext(ctx, "select id from t where a in (1, 2, 3)").Scan(&id); err != nil {
				t.Error(err)
			}
			if _, err := db.ExecContext(ctx, "insert into t (a, b) values (?, ?), (?, ?)", 1, 2, 3, 4); err != nil {
				t.Error(err)
			}
			stmt, err := db.PrepareContext(ctx, "update t set a = ? where id = ?")
			if err != nil {
				t.Fatal(err)
			}
			defer stmt.Close()
			if _, err := stmt.ExecContext(ctx, 1, 2); err != nil {
				t.Error(err)
			}
			tx, _ := db.BeginTx(ctx, nil)
			_, _ = tx.ExecContext(ctx, "delete from t")
			_ = tx.Commit()
			// Without the request's context: not recorded.
			_, _ = db.Exec("select 1")
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		db.Close()
	}
	Flush(5 * time.Second)

	requests := fake.records("requests_batch", "requests")
	if len(requests) != 2 {
		t.Fatalf("expected two requests, got %d", len(requests))
	}
	for _, request := range requests {
		var statements []string
		for _, statement := range request["sql"].([]any) {
			statements = append(statements, statement.(map[string]any)["sql"].(string))
		}
		want := []string{"select id from t where a in (...?)", "insert into t (a, b) values (...?)", "update t set a = ? where id = ?", "delete from t"}
		if fmt.Sprint(statements) != fmt.Sprint(want) {
			t.Errorf("statements: %q", statements)
		}
	}
}

func TestOpensADatabaseByItsDriversName(t *testing.T) {
	fakeDrivers()
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	db, err := Open("larabug-fake", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = db.ExecContext(r.Context(), "select 1")
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	Flush(5 * time.Second)

	statement := fake.records("requests_batch", "requests")[0]["sql"].([]any)[0].(map[string]any)
	if statement["connection"] != "larabug-fake" || statement["sql"] != "select ?" {
		t.Errorf("statement: %v", statement)
	}
	if _, err := Open("no-such-driver", ""); err == nil {
		t.Error("an unknown driver opened")
	}
}

func TestSendsLogLinesFromTheConfiguredLevel(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Telemetry.LogsLevel = slog.LevelWarn
	startSDK(t, config)

	var passedOn strings.Builder
	logger := slog.New(NewLogHandler(slog.NewTextHandler(&passedOn, nil))).With("service", "billing").WithGroup("invoice")
	logger.Info("not sent", "id", 1)
	logger.Warn("", "id", 2, slog.Group("customer", "email", "ada@example.com", "plan", "pro"))
	logger.Error("could not reach postgres://app:pa55@db/app", "err", errors.New("token=abc expired"), "took", time.Second)
	Flush(5 * time.Second)

	lines := fake.records("logs_batch", "logs")
	if len(lines) != 2 {
		t.Fatalf("expected two lines, got %d", len(lines))
	}
	warning, failure := lines[0], lines[1]
	if warning["level"] != "warning" || warning["message"] != "github.com/LaraBug/larabug-go" {
		t.Errorf("warning: %v %v", warning["level"], warning["message"])
	}
	context := warning["context"].(map[string]any)
	invoice := context["invoice"].(map[string]any)
	if context["service"] != "billing" || invoice["id"] != float64(2) || invoice["customer"].(map[string]any)["email"] != "***" {
		t.Errorf("context: %v", context)
	}
	if failure["level"] != "error" || failure["message"] != "could not reach postgres://app:***@db/app" {
		t.Errorf("error: %v %v", failure["level"], failure["message"])
	}
	if failed := failure["context"].(map[string]any)["invoice"].(map[string]any); failed["err"] != "token=*** expired" || failed["took"] != "1s" {
		t.Errorf("error context: %v", failed)
	}
	if failure["trace_id"] != "" {
		t.Errorf("a line outside any work has no trace: %v", failure["trace_id"])
	}
	// Everything is passed on, as the handler underneath would have it.
	if strings.Count(passedOn.String(), "\n") != 3 {
		t.Errorf("passed on: %q", passedOn.String())
	}
}

func TestRecordsJobAttemptsAndHowTheyEnded(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	var parent string
	handler := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		parent = TraceID(r.Context())
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/checkout", nil))

	job := Job{Name: "email:send", ID: "01a2", Connection: "redis", Queue: "mail", MaxTries: 3, Timeout: time.Minute, ParentTraceID: parent}
	failing := errors.New("the mail server refused")

	job.Attempt = 1
	if err := RunJob(context.Background(), job, func(context.Context) error { return failing }); err != failing {
		t.Errorf("the error was not passed on: %v", err)
	}
	job.Attempt = 3
	_ = RunJob(context.Background(), job, func(context.Context) error { return failing })
	job.ID, job.Attempt = "01a3", 1
	var inside string
	_ = RunJob(context.Background(), job, func(ctx context.Context) error {
		inside = TraceID(ctx)
		return nil
	})
	Flush(5 * time.Second)

	jobs := fake.records("queue_jobs_batch", "jobs")
	if len(jobs) != 3 {
		t.Fatalf("expected three attempts, got %d", len(jobs))
	}
	statuses := []any{jobs[0]["status"], jobs[1]["status"], jobs[2]["status"]}
	if fmt.Sprint(statuses) != "[released failed completed]" {
		t.Errorf("statuses: %v", statuses)
	}
	completed := jobs[2]
	expect := map[string]any{
		"job_class": "email:send", "display_name": "email:send", "job_id": "01a3", "connection": "redis", "queue": "mail",
		"attempts": float64(1), "max_tries": float64(3), "timeout": float64(60), "parent_trace_id": parent, "trace_id": inside,
		"sample_rate": float64(1), "memory_usage": nil, "environment": "production",
	}
	for key, want := range expect {
		if completed[key] != want {
			t.Errorf("%s: %v, want %v", key, completed[key], want)
		}
	}
	if _, ok := completed["completed_at"]; !ok {
		t.Error("a completed job has completed_at")
	}
	if _, ok := jobs[0]["available_at"]; !ok {
		t.Error("a released job has available_at")
	}
	if _, ok := jobs[1]["failed_at"]; !ok {
		t.Error("a failed job has failed_at")
	}

	// Each failing attempt is reported, linked to the attempt.
	reports := fake.reports()
	if len(reports) != 2 {
		t.Fatalf("expected two reports, got %d", len(reports))
	}
	report := exception(reports[0])
	if report["trace_id"] != jobs[0]["trace_id"] || report["parent_trace_id"] != parent {
		t.Errorf("report ids: %v %v", report["trace_id"], report["parent_trace_id"])
	}
	if data := report["custom_data"].(map[string]any)["job"].(map[string]any); data["name"] != "email:send" || data["attempt"] != float64(1) || data["queue"] != "mail" {
		t.Errorf("job data: %v", data)
	}
	if batch := fake.ofType("queue_jobs_batch")[0].body; batch["additional"] == nil {
		t.Error("a job batch carries additional")
	}
}

func TestSamplesCompletedFirstAttemptsOnly(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Telemetry.JobSampleRate = 0
	startSDK(t, config)

	_ = RunJob(context.Background(), Job{Name: "a", ID: "1", Attempt: 1}, func(context.Context) error { return nil })
	_ = RunJob(context.Background(), Job{Name: "a", ID: "1", Attempt: 2}, func(context.Context) error { return nil })
	_ = RunJob(context.Background(), Job{Name: "a", ID: "2", Attempt: 1}, func(context.Context) error { return errors.New("x") })
	Flush(5 * time.Second)

	jobs := fake.records("queue_jobs_batch", "jobs")
	if len(jobs) != 2 {
		t.Fatalf("expected the retry and the failure, got %d", len(jobs))
	}
	for _, job := range jobs {
		if job["sample_rate"] != float64(1) {
			t.Errorf("sample rate: %v", job["sample_rate"])
		}
	}
}

type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }
func (e exitError) ExitCode() int { return e.code }

func TestRecordsCommandsAndScheduledTasks(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	_ = RunCommand(context.Background(), Command{Name: "orders:prune", Arguments: "--days=30 --api-token=abc"}, func(context.Context) error { return nil })
	_ = RunCommand(context.Background(), Command{Name: "orders:import"}, func(context.Context) error { return exitError{code: 3} })
	_ = RunCommand(context.Background(), Command{Name: "larabug:test"}, func(context.Context) error { return nil })

	task := Task{Name: "prune-carts", Expression: "*/5 * * * *"}
	var commandInTask string
	_ = RunTask(context.Background(), task, func(ctx context.Context) error {
		return RunCommand(ctx, Command{Name: "carts:prune"}, func(inner context.Context) error {
			commandInTask = TraceID(inner)
			return nil
		})
	})
	_ = RunTask(context.Background(), task, func(context.Context) error { return errors.New("the cart table is locked") })
	SkipTask(context.Background(), task)
	Flush(5 * time.Second)

	commands := fake.records("commands_batch", "commands")
	if len(commands) != 3 {
		t.Fatalf("expected three commands, got %d", len(commands))
	}
	if commands[0]["command"] != "orders:prune" || commands[0]["exit_code"] != float64(0) || commands[0]["arguments"] != "--days=30 --api-token=***" {
		t.Errorf("command: %v", commands[0])
	}
	if commands[1]["exit_code"] != float64(3) {
		t.Errorf("exit code: %v", commands[1]["exit_code"])
	}
	if !regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d$`).MatchString(commands[0]["started_at"].(string)) {
		t.Errorf("started_at: %v", commands[0]["started_at"])
	}

	tasks := fake.records("scheduled_tasks_batch", "scheduled_tasks")
	if len(tasks) != 3 {
		t.Fatalf("expected three task runs, got %d", len(tasks))
	}
	if fmt.Sprintln(tasks[0]["status"], tasks[1]["status"], tasks[2]["status"]) != "ran failed skipped\n" {
		t.Errorf("statuses: %v %v %v", tasks[0]["status"], tasks[1]["status"], tasks[2]["status"])
	}
	if tasks[0]["task"] != "prune-carts" || tasks[0]["expression"] != "*/5 * * * *" || tasks[2]["duration_ms"] != float64(0) {
		t.Errorf("task: %v", tasks[0])
	}
	// The command the task ran is linked to the task.
	if commands[2]["trace_id"] != commandInTask || commands[2]["parent_trace_id"] != tasks[0]["trace_id"] {
		t.Errorf("the command run by the task: %v %v", commands[2]["parent_trace_id"], tasks[0]["trace_id"])
	}
	if got := len(fake.reports()); got != 2 {
		t.Errorf("expected the command's and the task's errors, got %d reports", got)
	}
}

func TestEachStreamTurnsOffOnItsOwn(t *testing.T) {
	fake := newFakeLaraBug(t)
	config := testConfig(fake)
	config.Telemetry.Requests = false
	config.Telemetry.Jobs = false
	config.Telemetry.Logs = false
	startSDK(t, config)

	Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	_ = RunJob(context.Background(), Job{Name: "a"}, func(context.Context) error { return nil })
	slog.New(NewLogHandler(nil)).Error("not sent")
	_ = RunCommand(context.Background(), Command{Name: "sent"}, func(context.Context) error { return nil })
	Flush(5 * time.Second)

	for _, r := range fake.all() {
		if r.body["type"] != "commands_batch" {
			t.Errorf("%v was sent", r.body["type"])
		}
	}

	// Without telemetry, errors still say where they came from.
	Close()
	config.Telemetry.Enabled = false
	startSDK(t, config)
	Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		Report(r.Context(), errors.New("no telemetry"))
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	Flush(5 * time.Second)
	report := exception(fake.reports()[0])
	if report["method"] != "GET" {
		t.Errorf("method: %v", report["method"])
	}
}
