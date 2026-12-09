package larabug

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSendsATestReportAndSaysLaraBugAcceptedIt(t *testing.T) {
	fake := newFakeLaraBug(t)
	startSDK(t, testConfig(fake))

	result := SendTestReport(context.Background())
	if !result.OK() || result.String() != "LaraBug accepted the test report. It is in your application's issues." {
		t.Fatalf("result: %+v %s", result, result)
	}
	report := exception(fake.reports()[0])
	if report["class"] != "larabug.TestReport" || !strings.HasPrefix(report["exception"].(string), "This is a test report from the LaraBug SDK for Go (") {
		t.Errorf("report: %v %v", report["class"], report["exception"])
	}

	// A second one right after is sent too.
	if !SendTestReport(context.Background()).OK() {
		t.Error("a second test report was held back")
	}
}

func TestSaysWhyLaraBugRefusedTheTestReport(t *testing.T) {
	cases := map[int]string{
		401: "The keys in LB_DSN are not accepted. Copy the DSN from LaraBug again.",
		402: "The plan's limit is reached, or the application is deactivated.",
		403: "This application does not accept error reports.",
		404: "The DSN's address is not a LaraBug endpoint. It ends in /api/log.",
		422: "The account is not verified, or the report was not understood.",
		500: "See the status for what went wrong.",
	}
	for status, explanation := range cases {
		fake := newFakeLaraBug(t)
		fake.answerWith(status, nil, "{}")
		startSDK(t, testConfig(fake))

		result := SendTestReport(context.Background())
		if result.Outcome != TestRefused || result.Status != status || !strings.HasSuffix(result.String(), "\n"+explanation) {
			t.Errorf("%d: %+v %s", status, result, result)
		}
		Close()
	}
}

func TestSaysWhenLaraBugDidNotAnswer(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeLaraBug(t)
	fake.answer = func(map[string]any) (int, map[string]string, string) {
		<-release
		return 200, nil, "{}"
	}
	defer close(release)
	startSDK(t, testConfig(fake))

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if result := SendTestReport(ctx); result.Outcome != TestNoAnswer {
		t.Errorf("result: %+v", result)
	}
}

func TestSaysTheSDKIsNotRunning(t *testing.T) {
	Close()
	if result := SendTestReport(context.Background()); result.Outcome != TestNotRunning || result.OK() {
		t.Errorf("result: %+v", result)
	}
}
