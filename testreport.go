package larabug

import (
	"context"
	"debug/buildinfo"
	"fmt"
	"runtime/debug"
	"strings"
	"time"
)

// NotRunningReason is why the SDK is not running.
type NotRunningReason int

const (
	// ReasonRunning: it is running.
	ReasonRunning NotRunningReason = iota
	// ReasonNotStarted: Init was not called, or Close was.
	ReasonNotStarted
	// ReasonNoDSN: LB_DSN is not set.
	ReasonNoDSN
	// ReasonInvalidDSN: LB_DSN is set but is not a DSN.
	ReasonInvalidDSN
	// ReasonEnvironment: the environment is not one of LB_ENVIRONMENTS.
	ReasonEnvironment
)

// TestOutcome is what became of a test report.
type TestOutcome int

const (
	// TestNotRunning: the SDK is not running; TestResult.Reason says why.
	TestNotRunning TestOutcome = iota
	// TestAccepted: LaraBug accepted the report.
	TestAccepted
	// TestRefused: LaraBug answered with TestResult.Status instead.
	TestRefused
	// TestNoAnswer: LaraBug could not be reached, or was too slow.
	TestNoAnswer
	// TestNotSent: the report was not sent, because the queue is full or
	// LaraBug asked the SDK to pause a moment ago.
	TestNotSent
)

// TestResult is what SendTestReport found out.
type TestResult struct {
	Outcome TestOutcome
	// Status is LaraBug's answer, when it refused the report.
	Status int
	// Reason is why the SDK is not running, when it is not.
	Reason NotRunningReason
	// Environment and Environments are the environment the SDK runs in and
	// the ones it reports in.
	Environment  string
	Environments []string
}

// OK reports whether LaraBug accepted the report.
func (r TestResult) OK() bool {
	return r.Outcome == TestAccepted
}

// String says what happened and, when it went wrong, why, on two lines.
func (r TestResult) String() string {
	switch r.Outcome {
	case TestAccepted:
		return "LaraBug accepted the test report. It is in your application's issues."
	case TestRefused:
		explanation := map[int]string{
			401: "The keys in LB_DSN are not accepted. Copy the DSN from LaraBug again.",
			402: "The plan's limit is reached, or the application is deactivated.",
			403: "This application does not accept error reports.",
			404: "The DSN's address is not a LaraBug endpoint. It ends in /api/log.",
			422: "The account is not verified, or the report was not understood.",
			429: "Too many requests. Wait a minute and try again.",
		}[r.Status]
		if explanation == "" {
			explanation = "See the status for what went wrong."
		}
		return fmt.Sprintf("LaraBug answered with status %d.\n%s", r.Status, explanation)
	case TestNoAnswer:
		return "LaraBug did not answer.\nCheck that this machine can reach the address in LB_DSN."
	case TestNotSent:
		return "The test report was not sent.\nLaraBug asked the SDK to pause a moment ago. Wait a minute and try again."
	}

	switch r.Reason {
	case ReasonNoDSN:
		return "LB_DSN is not set, so LaraBug is not reporting.\nCopy the DSN of your application from LaraBug into the environment."
	case ReasonInvalidDSN:
		return "LB_DSN is set, but it is not a valid DSN.\nIt looks like https://login-key:project-key@www.larabug.com/api/log."
	case ReasonEnvironment:
		return fmt.Sprintf("LaraBug does not report in the %q environment.\nIt reports in: %s. Add %q to LB_ENVIRONMENTS to report here too.",
			r.Environment, strings.Join(r.Environments, ", "), r.Environment)
	}
	return "LaraBug is not running in this application.\nCall larabug.Init first."
}

type testRequest struct {
	event  event
	answer chan TestResult
}

// SendTestReport sends a test report and waits up to the context's deadline
// (ten seconds without one) for LaraBug's answer, to check that the
// application is set up. It is what the larabug command's test runs, and an
// application can offer it as a command of its own. The report arrives in
// the application's issues as larabug.TestReport.
func SendTestReport(ctx context.Context) TestResult {
	c := current.Load()
	if c == nil {
		why, _ := state.Load().(notRunning)
		if why.reason == ReasonRunning {
			why.reason = ReasonNotStarted
		}
		return TestResult{Outcome: TestNotRunning, Reason: why.reason, Environment: why.environment, Environments: why.allowed}
	}

	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}

	now := time.Now()
	request := &testRequest{
		event: event{
			class: "larabug.TestReport",
			// The time makes each test report its own, or a second one within a
			// minute would be held back as a repeat of the first.
			message:    fmt.Sprintf("This is a test report from the LaraBug SDK for Go (%d)", now.Unix()),
			occurredAt: now,
		},
		answer: make(chan TestResult, 1),
	}

	if !c.errors.send(senderMessage{test: request}) {
		return TestResult{Outcome: TestNotSent}
	}

	select {
	case result := <-request.answer:
		return result
	case <-ctx.Done():
		return TestResult{Outcome: TestNoAnswer}
	}
}

// test posts a test report and says what LaraBug answered.
func (s *errorSender) test(request *testRequest) {
	if s.isPaused() {
		request.answer <- TestResult{Outcome: TestNotSent}
		return
	}

	got, err := s.poster.post(encodeReport(buildReport(request.event, s.identity)))
	switch {
	case err != nil:
		request.answer <- TestResult{Outcome: TestNoAnswer}
	case got.status >= 200 && got.status < 300:
		s.sent.Add(1)
		request.answer <- TestResult{Outcome: TestAccepted, Status: got.status}
	default:
		s.pauseIfAsked(got)
		request.answer <- TestResult{Outcome: TestRefused, Status: got.status}
	}
}

func readBuildInfoFile(path string) (*debug.BuildInfo, error) {
	return buildinfo.ReadFile(path)
}
