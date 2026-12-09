// Package larabugtest is a LaraBug server for the tests of the adapters in
// this repository. It takes what the SDK posts and answers 200, so nothing in
// a test is ever sent anywhere else.
package larabugtest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	larabug "github.com/LaraBug/larabug-go"
)

// Server is a local LaraBug.
type Server struct {
	*httptest.Server

	mu     sync.Mutex
	bodies []map[string]any
}

// Start starts a server and the SDK reporting to it, with every request
// sampled and no module scan, whatever the environment of whoever runs the
// tests says. Each change may adjust the configuration. Both stop when the
// test ends.
func Start(t testing.TB, changes ...func(*larabug.Config)) *Server {
	t.Helper()
	s := &Server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()
		_, _ = io.WriteString(w, `{"id":"1"}`)
	}))
	t.Cleanup(s.Close)

	larabug.Close()
	err := larabug.Init(func(config *larabug.Config) {
		config.DSN = strings.Replace(s.URL, "http://", "http://login-key:project-key@", 1) + "/api/log"
		config.Environment = "production"
		config.Environments = []string{"production"}
		config.CVEScan = larabug.CVEScanOff
		config.CapturePanics = true
		config.Telemetry = larabug.TelemetryConfig{
			Enabled: true, Requests: true, RequestSampleRate: 1, RequestExceptionSampleRate: 1,
			RequestMaxQueries: 100, RequestMaxOutgoing: 50, RequestMaxCacheEvents: 100, RequestMaxMail: 50, RequestBatchSize: 100,
			Jobs: true, JobSampleRate: 1, JobBatchSize: 50, Commands: true, CommandBatchSize: 20,
			ScheduledTasks: true, ScheduledTaskBatchSize: 20, Logs: true, LogBatchSize: 50,
			FlushInterval: 10 * time.Second, QueueSize: 10_000,
		}
		for _, change := range changes {
			change(config)
		}
	})
	if err != nil || !larabug.Enabled() {
		t.Fatalf("the SDK did not start: %v", err)
	}
	t.Cleanup(larabug.Close)

	return s
}

// Flush sends everything the SDK holds, and fails the test if it cannot.
func (s *Server) Flush(t testing.TB) {
	t.Helper()
	if !larabug.Flush(5 * time.Second) {
		t.Fatal("the SDK did not send everything in time")
	}
}

// Bodies is everything posted so far.
func (s *Server) Bodies() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.bodies...)
}

// Reports are the error reports posted so far, each its "exception" object.
func (s *Server) Reports() []map[string]any {
	var reports []map[string]any
	for _, body := range s.Bodies() {
		if _, typed := body["type"]; typed {
			continue
		}
		if exception, ok := body["exception"].(map[string]any); ok {
			reports = append(reports, exception)
		}
	}
	return reports
}

// Records are the records of every batch of a type posted so far:
// Records("requests_batch", "requests").
func (s *Server) Records(batchType, key string) []map[string]any {
	var records []map[string]any
	for _, body := range s.Bodies() {
		if body["type"] != batchType {
			continue
		}
		items, _ := body[key].([]any)
		for _, item := range items {
			if record, ok := item.(map[string]any); ok {
				records = append(records, record)
			}
		}
	}
	return records
}

// Requests, Jobs, Commands and Tasks are the records of each stream.
func (s *Server) Requests() []map[string]any { return s.Records("requests_batch", "requests") }
func (s *Server) Jobs() []map[string]any     { return s.Records("queue_jobs_batch", "jobs") }
func (s *Server) Commands() []map[string]any { return s.Records("commands_batch", "commands") }
func (s *Server) Tasks() []map[string]any {
	return s.Records("scheduled_tasks_batch", "scheduled_tasks")
}
