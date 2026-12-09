package larabug

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLaraBug is a local server that takes what the SDK posts and answers as
// told. Nothing in the tests is ever sent anywhere else.
type fakeLaraBug struct {
	*httptest.Server

	mu       sync.Mutex
	received []received
	// answer decides the status, headers and body of each answer.
	answer func(body map[string]any) (int, map[string]string, string)
}

type received struct {
	header http.Header
	body   map[string]any
	at     time.Time
}

func newFakeLaraBug(t *testing.T) *fakeLaraBug {
	t.Helper()
	fake := &fakeLaraBug{answer: func(map[string]any) (int, map[string]string, string) { return 200, nil, `{"id":"1"}` }}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)

		fake.mu.Lock()
		fake.received = append(fake.received, received{header: r.Header.Clone(), body: body, at: time.Now()})
		answer := fake.answer
		fake.mu.Unlock()

		status, headers, text := answer(body)
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
	}))
	t.Cleanup(fake.Close)
	return fake
}

func (fake *fakeLaraBug) answerWith(status int, headers map[string]string, body string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.answer = func(map[string]any) (int, map[string]string, string) { return status, headers, body }
}

func (fake *fakeLaraBug) dsn() string {
	return strings.Replace(fake.URL, "http://", "http://login-key:project-key@", 1) + "/api/log"
}

// all is everything received so far.
func (fake *fakeLaraBug) all() []received {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]received(nil), fake.received...)
}

// ofType is what was received with this type; "exception" for error reports.
func (fake *fakeLaraBug) ofType(kind string) []received {
	var found []received
	for _, r := range fake.all() {
		got, _ := r.body["type"].(string)
		if got == "" {
			got = "exception"
		}
		if got == kind {
			found = append(found, r)
		}
	}
	return found
}

// reports are the error reports received so far.
func (fake *fakeLaraBug) reports() []map[string]any {
	var reports []map[string]any
	for _, r := range fake.ofType("exception") {
		reports = append(reports, r.body)
	}
	return reports
}

// records are the records of every batch of this type received so far.
func (fake *fakeLaraBug) records(kind, key string) []map[string]any {
	var records []map[string]any
	for _, r := range fake.ofType(kind) {
		items, _ := r.body[key].([]any)
		for _, item := range items {
			if item, ok := item.(map[string]any); ok {
				records = append(records, item)
			}
		}
	}
	return records
}

// testConfig is the default configuration reporting to the fake server, read
// without the environment of whoever runs the tests.
func testConfig(fake *fakeLaraBug) Config {
	config := defaultConfig()
	config.DSN = fake.dsn()
	config.Host = "web-1"
	config.Release = "1.4.2"
	config.CVEScan = CVEScanOff
	config.Telemetry.RequestSampleRate = 1
	return config
}

// startSDK starts the SDK for one test, and stops it when the test ends.
func startSDK(t *testing.T, config Config) *client {
	t.Helper()
	Close()
	if err := start(config.normalised()); err != nil {
		t.Fatalf("the SDK did not start: %v", err)
	}
	t.Cleanup(Close)
	c := current.Load()
	if c == nil {
		t.Fatal("the SDK is not running")
	}
	return c
}

// exception is a report's "exception" object.
func exception(report map[string]any) map[string]any {
	inner, _ := report["exception"].(map[string]any)
	return inner
}

// eventually waits for a condition, for a second at most.
func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
