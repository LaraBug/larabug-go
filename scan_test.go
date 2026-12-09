package larabug

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func buildInfo() *debug.BuildInfo {
	return &debug.BuildInfo{
		GoVersion: "go1.25.4",
		Path:      "example.com/shop/cmd/server",
		Main:      debug.Module{Path: "example.com/shop", Version: "(devel)"},
		Deps: []*debug.Module{
			{Path: "github.com/jackc/pgx/v5", Version: "v5.5.0"},
			{Path: "golang.org/x/net", Version: "v0.0.0-20240112150000-abcdef123456"},
			{Path: "github.com/acme/billing", Version: "v1.0.0", Replace: &debug.Module{Path: "github.com/acme/billing-fork", Version: "v1.0.1"}},
			{Path: "github.com/acme/local", Version: "v0.1.0", Replace: &debug.Module{Path: "../local"}},
		},
	}
}

const queued = `{"scans":{"go":{"snapshot_id":"a1","queued":true}}}`

func TestListsTheModulesBuiltIntoTheBinary(t *testing.T) {
	list := modulesOf(buildInfo())
	want := "example.com/shop (devel)\n" +
		"github.com/jackc/pgx/v5 v5.5.0\n" +
		"golang.org/x/net v0.0.0-20240112150000-abcdef123456\n" +
		"github.com/acme/billing-fork v1.0.1\n" +
		"github.com/acme/local (devel)\n"
	if list.content != want || list.count != 5 || list.goVersion != "go1.25.4" {
		t.Errorf("list:\n%s", list.content)
	}

	own, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("the test binary has no build information")
	}
	if !strings.HasPrefix(modulesOf(own).content, "github.com/LaraBug/larabug-go ") {
		t.Errorf("this binary's list: %q", modulesOf(own).content)
	}
}

// The contract with the server (docs/cve-scan-payload.md and the go_modules
// key agreed for Go).
func TestBuildsAScanTheServerAccepts(t *testing.T) {
	list := modulesOf(buildInfo())
	fake := newFakeLaraBug(t)
	fake.answerWith(202, nil, queued)
	sender := startScanSender(t, fake, nil)
	if result := sender.scanNowForTest(list); result.Outcome != ScanQueued {
		t.Fatalf("result: %+v", result)
	}

	body := fake.ofType("cve_scan")[0].body
	modules := body["go_modules"].(map[string]any)
	if body["project"] != "project-key" || modules["lockfile"] != "go.modules" || modules["source"] != "go-sdk" ||
		modules["go_version"] != "go1.25.4" || modules["environment"] != "production" || modules["content"] != list.content {
		t.Errorf("body: %v", body)
	}
	if hash := modules["content_hash"].(string); len(hash) != 64 || hash != list.hash() {
		t.Errorf("hash: %v", hash)
	}
}

func startScanSender(t *testing.T, fake *fakeLaraBug, scan *scheduledScan) *errorSender {
	t.Helper()
	config := testConfig(fake).normalised()
	dsn, _ := ParseDSN(config.DSN)
	sender := startErrorSender(newPoster(dsn, config), identity{projectKey: "project-key", environment: "production"}, 10, scan)
	t.Cleanup(sender.stop)
	return sender
}

func (s *errorSender) scanNowForTest(list modulesList) ScanResult {
	answer := make(chan ScanResult, 1)
	s.send(senderMessage{scanNow: &scanRequest{modules: list, answer: answer}})
	return <-answer
}

func TestSendsTheModulesOnceADayHoweverOftenTheProgramStarts(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(202, nil, queued)
	stamps := t.TempDir()

	// Like a command cron starts every minute.
	for range 3 {
		sender := startScanSender(t, fake, &scheduledScan{modules: modulesOf(buildInfo()), stamps: stamps, every: scanEvery})
		if !sender.flush(time.Now().Add(5 * time.Second)) {
			t.Fatal("the scan was not sent")
		}
	}
	if got := len(fake.ofType("cve_scan")); got != 1 {
		t.Errorf("expected one scan, got %d", got)
	}
	if entries, _ := os.ReadDir(stamps); len(entries) != 1 {
		t.Errorf("expected one stamp and nothing else, got %d files", len(entries))
	}
}

func TestSendsThemAgainOnceTheLastAnswerIsADayOld(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(202, nil, queued)
	stamps := t.TempDir()
	list := modulesOf(buildInfo())
	dsn, _ := ParseDSN(fake.dsn())
	stamp := stampPath(stamps, dsn.Endpoint, "project-key", list.hash())

	writeStamp(stamp, time.Now().Add(-scanEvery-time.Minute))
	sender := startScanSender(t, fake, &scheduledScan{modules: list, stamps: stamps, every: scanEvery})
	sender.flush(time.Now().Add(5 * time.Second))
	if got := len(fake.ofType("cve_scan")); got != 1 {
		t.Errorf("an old stamp: %d scans", got)
	}
	if answered, ok := readStamp(stamp); !ok || time.Since(answered) > time.Minute {
		t.Errorf("the stamp was not renewed: %v", answered)
	}

	// A stamp from the future, after the clock was set back, is ignored.
	writeStamp(stamp, time.Now().Add(30*scanEvery))
	sender = startScanSender(t, fake, &scheduledScan{modules: list, stamps: stamps, every: scanEvery})
	sender.flush(time.Now().Add(5 * time.Second))
	if got := len(fake.ofType("cve_scan")); got != 2 {
		t.Errorf("a stamp from the future: %d scans", got)
	}
}

func TestSendsThemEachDayWhileItRuns(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(202, nil, queued)

	// A day of 100 milliseconds.
	startScanSender(t, fake, &scheduledScan{modules: modulesOf(buildInfo()), stamps: t.TempDir(), every: 100 * time.Millisecond})
	time.Sleep(350 * time.Millisecond)

	if got := len(fake.ofType("cve_scan")); got < 3 || got > 5 {
		t.Errorf("%d scans in three and a half days", got)
	}
}

func TestTakesARefusalAsTheAnswerForTheDayAndAServerErrorNot(t *testing.T) {
	for status, wantScans := range map[int]int{403: 1, 200: 1, 503: 2} {
		fake := newFakeLaraBug(t)
		body := `{"error":"feature_disabled","feature":"cve","message":"The cve feature is not enabled for this project."}`
		if status == 200 {
			body = `{"skipped":"plan","message":"CVE scanning is not included in the Free plan."}`
		}
		fake.answerWith(status, nil, body)
		stamps := t.TempDir()
		for range 2 {
			sender := startScanSender(t, fake, &scheduledScan{modules: modulesOf(buildInfo()), stamps: stamps, every: scanEvery})
			sender.flush(time.Now().Add(5 * time.Second))
		}
		if got := len(fake.ofType("cve_scan")); got != wantScans {
			t.Errorf("status %d: %d scans, want %d", status, got, wantScans)
		}
	}
}

func TestALimitReachedWhileScanningPausesTheReportsToo(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(402, map[string]string{"Retry-After": "120"}, "{}")
	sender := startScanSender(t, fake, &scheduledScan{modules: modulesOf(buildInfo()), stamps: t.TempDir(), every: scanEvery})
	sender.flush(time.Now().Add(5 * time.Second))

	sender.enqueue(event{class: "x", message: "during the pause", occurredAt: time.Now()})
	sender.flush(time.Now().Add(5 * time.Second))
	if got := len(fake.all()); got != 1 || sender.dropped.Load() != 1 {
		t.Errorf("posts %d, dropped %d", got, sender.dropped.Load())
	}
	if result := sender.scanNowForTest(modulesOf(buildInfo())); result.Outcome != ScanNotSent {
		t.Errorf("scan during the pause: %+v", result)
	}
}

func TestReadsWhatLaraBugAnswered(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   ScanResult
	}{
		{202, queued, ScanResult{Outcome: ScanQueued, Status: 202}},
		{200, `{"scans":{"go":{"skipped":"unchanged","snapshot_id":"a1"}}}`, ScanResult{Outcome: ScanUnchanged, Status: 200}},
		{200, `{"skipped":"unchanged","snapshot_id":"a1"}`, ScanResult{Outcome: ScanUnchanged, Status: 200}},
		{200, `{"skipped":"plan","message":"CVE scanning is not included in the Free plan."}`, ScanResult{Outcome: ScanSkipped, Status: 200, Reason: "plan", Message: "CVE scanning is not included in the Free plan."}},
		{403, `{"error":"feature_disabled","message":"The cve feature is not enabled for this project."}`, ScanResult{Outcome: ScanRefused, Status: 403, Message: "The cve feature is not enabled for this project."}},
		{422, `{"error":"Did not receive a valid go_modules payload"}`, ScanResult{Outcome: ScanRefused, Status: 422, Message: "Did not receive a valid go_modules payload"}},
		{200, "not json", ScanResult{Outcome: ScanAccepted, Status: 200}},
		{502, "<html>", ScanResult{Outcome: ScanRefused, Status: 502}},
	}
	for _, c := range cases {
		if got := scanResultFrom(c.status, []byte(c.body)); got != c.want {
			t.Errorf("%d %s: %+v", c.status, c.body, got)
		}
	}
	if !(ScanResult{Outcome: ScanRefused, Status: 402}).isAnAnswer() || (ScanResult{Outcome: ScanRefused, Status: 503}).isAnAnswer() || (ScanResult{Outcome: ScanNoAnswer}).isAnAnswer() {
		t.Error("only an answer counts for a day")
	}
}

func TestSendsByItselfOnlyOutsideLocalAndNotFromATestOrGoRun(t *testing.T) {
	info := buildInfo()
	if !sendsByItself(info, "production", "/srv/shop/server") || sendsByItself(info, "local", "/srv/shop/server") {
		t.Error("the environment rule")
	}
	if sendsByItself(info, "production", "/tmp/go-build2755410078/b001/exe/shop") {
		t.Error("go run sends")
	}
	info.Path = "example.com/shop/orders.test"
	if sendsByItself(info, "production", "/srv/shop/orders.test") {
		t.Error("a test binary sends")
	}
	if scheduledScanFor(Config{CVEScan: CVEScanAuto, Environment: "production"}) != nil {
		t.Error("this test binary would send")
	}
	if scan := scheduledScanFor(Config{CVEScan: CVEScanAlways, Environment: "local"}); scan == nil || scan.modules.count == 0 {
		t.Error("always sends")
	}
	if scheduledScanFor(Config{CVEScan: CVEScanOff}) != nil {
		t.Error("off sends")
	}
}

func TestScansAnotherBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	fake := newFakeLaraBug(t)
	fake.answerWith(202, nil, queued)
	startSDK(t, testConfig(fake))

	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "go.mod"), []byte("module example.com/tool\n\ngo 1.25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(directory, "tool")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = directory
	build.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}

	result, err := ScanBinary(context.Background(), binary)
	if err != nil || result.Outcome != ScanQueued || result.Modules != 1 {
		t.Fatalf("result: %+v %v", result, err)
	}
	content := fake.ofType("cve_scan")[0].body["go_modules"].(map[string]any)["content"]
	if content != "example.com/tool (devel)\n" {
		t.Errorf("content: %q", content)
	}
	if _, err := ScanBinary(context.Background(), filepath.Join(directory, "go.mod")); err == nil {
		t.Error("a file that is not a binary was read")
	}
}
