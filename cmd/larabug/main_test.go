package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

type server struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
}

func fakeLaraBug(t *testing.T, status int, answer string) *server {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	t.Setenv("LB_DSN", strings.Replace(s.URL, "http://", "http://login:project@", 1)+"/api/log")
	t.Setenv("APP_ENV", "production")
	t.Setenv("LB_ENVIRONMENTS", "")
	return s
}

func TestSendsATestReport(t *testing.T) {
	s := fakeLaraBug(t, 200, `{"id":"1"}`)
	var out, errOut strings.Builder

	if code := run([]string{"test"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "LaraBug accepted the test report.") {
		t.Errorf("output: %s", out.String())
	}
	if len(s.bodies) != 1 {
		t.Errorf("expected only the test report, got %d posts", len(s.bodies))
	}
}

func TestSaysWhyTheTestReportWasRefused(t *testing.T) {
	fakeLaraBug(t, 401, "{}")
	var out, errOut strings.Builder

	if code := run([]string{"test"}, &out, &errOut); code != 1 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(errOut.String(), "LaraBug answered with status 401.\nThe keys in LB_DSN are not accepted.") {
		t.Errorf("output: %s", errOut.String())
	}
}

func TestSaysWhenThereIsNoDSN(t *testing.T) {
	t.Setenv("LB_DSN", "")
	var out, errOut strings.Builder

	if code := run([]string{"test"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "LB_DSN is not set") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}

	t.Setenv("LB_DSN", "https://only-a-login@www.larabug.com/api/log")
	errOut.Reset()
	if code := run([]string{"test"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "not a valid DSN") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
}

func TestScansABinary(t *testing.T) {
	s := fakeLaraBug(t, 202, `{"scans":{"go":{"queued":true}}}`)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder

	if code := run([]string{"scan", executable}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "LaraBug is checking them.") {
		t.Errorf("output: %s", out.String())
	}
	if len(s.bodies) != 1 || s.bodies[0]["type"] != "cve_scan" {
		t.Errorf("posts: %v", s.bodies)
	}

	t.Setenv("LB_CVE_ENABLED", "false")
	if code := run([]string{"scan", executable}, &out, &errOut); code != 1 {
		t.Errorf("scanning with LB_CVE_ENABLED=false: exit %d", code)
	}
}

func TestPrintsUsage(t *testing.T) {
	var out, errOut strings.Builder
	if code := run(nil, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "Usage:") {
		t.Errorf("exit %d", code)
	}
	if code := run([]string{"nope"}, &out, &errOut); code != 2 {
		t.Errorf("exit %d", code)
	}
	if code := run([]string{"version"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "larabug-go ") {
		t.Errorf("version: %s", out.String())
	}
}
