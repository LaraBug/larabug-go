package larabug

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// A telemetry goroutine of its own, posting to the fake server, with short
// waits so the back off can be seen in a test.
func startTestSender(t *testing.T, fake *fakeLaraBug, change func(*TelemetryConfig)) *telemetrySender {
	t.Helper()
	config := testConfig(fake).normalised()
	if change != nil {
		change(&config.Telemetry)
	}
	dsn, _ := ParseDSN(config.DSN)
	waits := backOff{
		holdWhenOverTheLimit:        300 * time.Millisecond,
		longestHoldWhenOverTheLimit: time.Second,
		waitWhenThrottled:           150 * time.Millisecond,
		longestWaitWhenThrottled:    300 * time.Millisecond,
		stopWhenForbidden:           300 * time.Millisecond,
		first:                       50 * time.Millisecond,
		longest:                     200 * time.Millisecond,
		longestWaitWhenDown:         300 * time.Millisecond,
		slowAnswer:                  time.Second,
		waitWhenSlow:                time.Second,
	}
	sender := startTelemetrySenderWith(newPoster(dsn, config), identity{projectKey: dsn.ProjectKey, environment: "production", host: "web-1"}, config.Telemetry, waits)
	t.Cleanup(sender.stop)
	return sender
}

func command(name string) record {
	return &commandRecord{name: name, started: time.Now()}
}

func task(name string) record {
	return &taskRecord{name: name, status: TaskRan, ranAt: time.Now()}
}

func TestPostsABatchWhenItIsFullOrHasWaitedLongEnough(t *testing.T) {
	fake := newFakeLaraBug(t)
	sender := startTestSender(t, fake, func(config *TelemetryConfig) {
		config.CommandBatchSize = 2
		config.FlushInterval = 200 * time.Millisecond
	})

	sender.send(command("a"))
	sender.send(command("b"))
	eventually(t, "the full batch", func() bool { return len(fake.ofType("commands_batch")) == 1 })

	sender.send(command("c"))
	time.Sleep(50 * time.Millisecond)
	if got := len(fake.ofType("commands_batch")); got != 1 {
		t.Errorf("a batch of one was posted before the interval: %d", got)
	}
	eventually(t, "the batch after the interval", func() bool { return len(fake.ofType("commands_batch")) == 2 })

	batches := fake.ofType("commands_batch")
	first := batches[0].body
	if first["project"] != "project-key" || first["count"] != float64(2) || len(first["commands"].([]any)) != 2 {
		t.Errorf("batch: %v", first)
	}
	if _, ok := first["additional"]; ok {
		t.Error("a commands batch has no additional")
	}
	if header := batches[0].header.Get("X-LaraBug-Sdk"); header != sdkHeader() {
		t.Errorf("header: %q", header)
	}
}

func TestHoldsEverythingWhenOverTheAllowance(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(http.StatusPaymentRequired, nil, `{"limit_exceeded":true}`)
	sender := startTestSender(t, fake, nil)

	sender.send(command("refused"))
	sender.flush(time.Now().Add(time.Second))
	fake.answerWith(200, nil, "{}")
	sender.send(command("dropped while held"))
	sender.send(task("dropped while held"))
	sender.flush(time.Now().Add(time.Second))

	if got := len(fake.all()); got != 1 {
		t.Errorf("expected one post while held, got %d", got)
	}
	if got := sender.dropped.Load(); got != 3 {
		t.Errorf("expected three dropped, got %d", got)
	}

	time.Sleep(350 * time.Millisecond)
	sender.send(command("after the hold"))
	sender.flush(time.Now().Add(time.Second))
	if got := len(fake.ofType("commands_batch")); got != 2 {
		t.Errorf("expected a post after the hold, got %d", got)
	}
}

func TestWaitsAndSendsAgainWhenThrottled(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(http.StatusTooManyRequests, nil, "{}")
	sender := startTestSender(t, fake, func(config *TelemetryConfig) { config.FlushInterval = time.Second })

	sender.send(command("first"))
	sender.flush(time.Now().Add(time.Second))
	fake.answerWith(200, nil, "{}")
	sender.send(command("second"))
	sender.flush(time.Now().Add(time.Second))
	if got := len(fake.all()); got != 1 {
		t.Fatalf("a post while throttled: %d", got)
	}

	// Once the wait is over, both go in one batch.
	time.Sleep(350 * time.Millisecond)
	sender.flush(time.Now().Add(time.Second))
	all := fake.all()
	if len(all) != 2 || all[1].body["count"] != float64(2) {
		t.Errorf("expected both records in the second post, got %d posts", len(all))
	}
	if sender.dropped.Load() != 0 {
		t.Errorf("dropped %d", sender.dropped.Load())
	}
}

func TestStopsOnlyTheForbiddenStream(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answer = func(body map[string]any) (int, map[string]string, string) {
		if body["type"] == "commands_batch" {
			return http.StatusForbidden, nil, `{"error":"feature_disabled"}`
		}
		return 200, nil, "{}"
	}
	sender := startTestSender(t, fake, nil)

	sender.send(command("refused"))
	sender.flush(time.Now().Add(time.Second))
	sender.send(command("dropped"))
	sender.send(task("still sent"))
	sender.flush(time.Now().Add(time.Second))

	if got := len(fake.ofType("commands_batch")); got != 1 {
		t.Errorf("commands posted: %d", got)
	}
	if got := len(fake.ofType("scheduled_tasks_batch")); got != 1 {
		t.Errorf("tasks posted: %d", got)
	}

	time.Sleep(350 * time.Millisecond)
	sender.send(command("after an hour"))
	sender.flush(time.Now().Add(time.Second))
	if got := len(fake.ofType("commands_batch")); got != 2 {
		t.Errorf("commands posted after the stop: %d", got)
	}
}

func TestBacksOffWhenLaraBugIsDownAndKeepsTheRecords(t *testing.T) {
	var answers atomic.Int64
	fake := newFakeLaraBug(t)
	fake.answer = func(map[string]any) (int, map[string]string, string) {
		if answers.Add(1) <= 2 {
			return http.StatusServiceUnavailable, nil, "{}"
		}
		return 200, nil, "{}"
	}
	// A batch that goes again also waits for the flush interval, kept short here.
	sender := startTestSender(t, fake, func(config *TelemetryConfig) { config.FlushInterval = 10 * time.Millisecond })

	sender.send(command("kept"))
	sender.flush(time.Now().Add(time.Second))
	started := time.Now()
	eventually(t, "the post that is taken", func() bool { return sender.postedRecords.Load() == 1 })

	// 50 ms, then 100 ms.
	if took := time.Since(started); took < 120*time.Millisecond {
		t.Errorf("the posts did not back off: %v", took)
	}
	if got := len(fake.all()); got != 3 {
		t.Errorf("expected three posts, got %d", got)
	}
}

func TestDropsABatchLaraBugDidNotUnderstand(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(http.StatusUnprocessableEntity, nil, `{"error":"no"}`)
	sender := startTestSender(t, fake, nil)

	sender.send(command("not understood"))
	sender.flush(time.Now().Add(time.Second))
	sender.flush(time.Now().Add(time.Second))

	if got := len(fake.all()); got != 1 || sender.dropped.Load() != 1 {
		t.Errorf("posts %d, dropped %d", got, sender.dropped.Load())
	}
}

func TestKeepsTenBatchesAtMostWhileWaiting(t *testing.T) {
	fake := newFakeLaraBug(t)
	fake.answerWith(http.StatusServiceUnavailable, map[string]string{"Retry-After": "1"}, "{}")
	sender := startTestSender(t, fake, func(config *TelemetryConfig) {
		config.CommandBatchSize = 2
		config.FlushInterval = time.Hour
	})

	for range 30 {
		sender.send(command("x"))
	}
	sender.flush(time.Now().Add(time.Second))

	if dropped := sender.dropped.Load(); dropped != 10 {
		t.Errorf("expected ten dropped, got %d", dropped)
	}
}

func TestDropsRecordsWhenTheQueueIsFull(t *testing.T) {
	fake := newFakeLaraBug(t)
	release := make(chan struct{})
	fake.answer = func(map[string]any) (int, map[string]string, string) {
		<-release
		return 200, nil, "{}"
	}
	defer close(release)
	sender := startTestSender(t, fake, func(config *TelemetryConfig) {
		config.QueueSize = 5
		config.CommandBatchSize = 1
	})

	started := time.Now()
	for range 100 {
		sender.send(command("x"))
	}
	if took := time.Since(started); took > 50*time.Millisecond {
		t.Errorf("queueing took %v", took)
	}
	if sender.dropped.Load() < 90 {
		t.Errorf("dropped %d", sender.dropped.Load())
	}
}

func TestReadsHowLongTelemetryShouldWait(t *testing.T) {
	cases := []struct {
		status  int
		headers map[string]string
		want    time.Duration
		has     bool
	}{
		{429, map[string]string{"Retry-After": "20"}, 20 * time.Second, true},
		{429, map[string]string{"X-RateLimit-Reset": "12"}, 12 * time.Second, true},
		{503, map[string]string{"X-RateLimit-Reset": "12"}, 0, false},
		{503, map[string]string{"Retry-After": "Wed, 21 Oct 2026 07:28:00 GMT"}, 0, false},
	}
	for _, c := range cases {
		header := http.Header{}
		for name, value := range c.headers {
			header.Set(name, value)
		}
		got, has := retryAfterOf(answer{status: c.status, header: header})
		if got != c.want || has != c.has {
			t.Errorf("%d %v: %v %v", c.status, c.headers, got, has)
		}
	}

	header := http.Header{}
	header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(30*time.Second).Unix(), 10))
	if got, _ := retryAfterOf(answer{status: 429, header: header}); got < 28*time.Second || got > 31*time.Second {
		t.Errorf("a reset time: %v", got)
	}
}
