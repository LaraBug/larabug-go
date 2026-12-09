package larabug

import (
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// The telemetry goroutine: records in, batches out. The application only
// puts a finished record in a bounded queue, which never waits: when it is
// full, the record is dropped. The goroutine turns each record into JSON,
// keeps one queue per stream, and posts a batch when it is full or when its
// oldest record has waited long enough.
//
// It listens to LaraBug the way the PHP and Rust SDKs do:
//
//   - 402 (the plan's telemetry allowance is used up, or the project is
//     deactivated): nothing is posted or kept for as long as Retry-After
//     says, five minutes without one, an hour at most.
//   - 429: the batch goes back to the front of its queue and nothing is
//     posted for as long as Retry-After says, 30 seconds without one, a
//     minute at most. Records keep being collected.
//   - 403 (the stream is switched off for the application): that stream is
//     dropped for an hour. The others carry on.
//   - No answer, or a 5xx: the batch goes back, and the next post waits five
//     seconds, twice as long after each failure in a row, up to five
//     minutes, or as long as a 5xx's Retry-After says, up to ten minutes. An
//     accepted post that took two seconds or more makes the next wait 30
//     seconds.
//   - Any other refusal: the batch is dropped.
//
// While posts wait, each stream keeps at most ten batches of records and
// drops its oldest beyond that. Error reports have a goroutine of their own,
// so telemetry never holds them up.

// backOff holds the waits, so the tests can shorten them.
type backOff struct {
	holdWhenOverTheLimit        time.Duration
	longestHoldWhenOverTheLimit time.Duration
	waitWhenThrottled           time.Duration
	longestWaitWhenThrottled    time.Duration
	stopWhenForbidden           time.Duration
	first                       time.Duration
	longest                     time.Duration
	longestWaitWhenDown         time.Duration
	slowAnswer                  time.Duration
	waitWhenSlow                time.Duration
}

var defaultBackOff = backOff{
	holdWhenOverTheLimit:        5 * time.Minute,
	longestHoldWhenOverTheLimit: time.Hour,
	waitWhenThrottled:           30 * time.Second,
	longestWaitWhenThrottled:    time.Minute,
	stopWhenForbidden:           time.Hour,
	first:                       5 * time.Second,
	longest:                     5 * time.Minute,
	longestWaitWhenDown:         10 * time.Minute,
	slowAnswer:                  2 * time.Second,
	waitWhenSlow:                30 * time.Second,
}

const batchesKeptWhileWaiting = 10

type telemetryMessage struct {
	record record
	flush  chan struct{}
}

// telemetrySender is the application's side of the telemetry goroutine, and
// the settings the instrumentation reads.
type telemetrySender struct {
	config   TelemetryConfig
	poster   *poster
	identity identity
	backOff  backOff
	queue    chan telemetryMessage
	done     chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once

	// What happened so far, for the tests.
	queued        atomic.Int64
	dropped       atomic.Int64
	postedBatches atomic.Int64
	postedRecords atomic.Int64
	failedBatches atomic.Int64

	// Only the goroutine touches these.
	queues          [streamCount]streamQueue
	oldest          time.Time
	heldUntil       time.Time
	waitingUntil    time.Time
	failuresInARow  int
	knownStatements statements
}

type streamQueue struct {
	records      []json.RawMessage
	stoppedUntil time.Time
}

func startTelemetrySender(p *poster, id identity, config TelemetryConfig) *telemetrySender {
	return startTelemetrySenderWith(p, id, config, defaultBackOff)
}

func startTelemetrySenderWith(p *poster, id identity, config TelemetryConfig, waits backOff) *telemetrySender {
	t := &telemetrySender{
		config:          config,
		poster:          p,
		identity:        id,
		backOff:         waits,
		queue:           make(chan telemetryMessage, max(config.QueueSize, 1)),
		done:            make(chan struct{}),
		stopped:         make(chan struct{}),
		knownStatements: statements{},
	}
	go t.run()
	return t
}

// send queues a record without waiting.
func (t *telemetrySender) send(r record) {
	select {
	case t.queue <- telemetryMessage{record: r}:
		t.queued.Add(1)
	default:
		t.dropped.Add(1)
	}
}

// flush asks the goroutine to post everything waiting, and waits for it until
// the deadline.
func (t *telemetrySender) flush(deadline time.Time) bool {
	done := make(chan struct{})
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	select {
	case t.queue <- telemetryMessage{flush: done}:
	case <-timer.C:
		return false
	case <-t.stopped:
		return true
	}

	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	case <-t.stopped:
		return true
	}
}

func (t *telemetrySender) stop() {
	t.stopOnce.Do(func() { close(t.done) })
	<-t.stopped
}

func (t *telemetrySender) size(s stream) int {
	switch s {
	case streamRequests:
		return t.config.RequestBatchSize
	case streamJobs:
		return t.config.JobBatchSize
	case streamCommands:
		return t.config.CommandBatchSize
	case streamTasks:
		return t.config.ScheduledTaskBatchSize
	default:
		return t.config.LogBatchSize
	}
}

func (t *telemetrySender) run() {
	defer close(t.stopped)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()

	for {
		var due <-chan time.Time
		if !t.oldest.IsZero() {
			// When the oldest record has waited long enough, or when a wait
			// LaraBug asked for is over, whichever is later.
			at := t.oldest.Add(t.config.FlushInterval)
			if t.waitingUntil.After(at) {
				at = t.waitingUntil
			}
			timer.Reset(time.Until(at))
			due = timer.C
		}

		select {
		case <-t.done:
			return
		case message := <-t.queue:
			if message.flush != nil {
				t.safely(t.postAll)
				close(message.flush)
			} else {
				t.safely(func() { t.add(message.record) })
			}
		case <-due:
			t.safely(t.postAll)
		}

		timer.Stop()
	}
}

// safely runs a step so that a bug in it loses what was waiting, not the
// goroutine.
func (t *telemetrySender) safely(step func()) {
	defer func() {
		if recover() != nil {
			for index := range t.queues {
				t.queues[index].records = nil
			}
			t.oldest = time.Time{}
			t.failedBatches.Add(1)
		}
	}()
	step()
}

func (t *telemetrySender) add(r record) {
	s := r.stream()
	queue := &t.queues[s]
	now := time.Now()
	if now.Before(t.heldUntil) || now.Before(queue.stoppedUntil) {
		t.dropped.Add(1)
		return
	}

	encoded, err := json.Marshal(r.toJSON(t.identity, t.knownStatements))
	if err != nil {
		t.dropped.Add(1)
		return
	}

	size := t.size(s)
	queue.records = append(queue.records, encoded)
	if len(queue.records) > size*batchesKeptWhileWaiting {
		queue.records = queue.records[1:]
		t.dropped.Add(1)
	}
	if t.oldest.IsZero() {
		t.oldest = now
	}

	if len(queue.records) >= size && !now.Before(t.waitingUntil) {
		t.post(s)
	}
}

// postAll posts every queue, a batch at a time, unless LaraBug asked to wait.
func (t *telemetrySender) postAll() {
	for s := stream(0); s < streamCount; s++ {
		for len(t.queues[s].records) > 0 && !time.Now().Before(t.waitingUntil) && !time.Now().Before(t.heldUntil) {
			t.post(s)
		}
		// Held: what waits is dropped rather than kept for later.
		if time.Now().Before(t.heldUntil) {
			t.dropped.Add(int64(len(t.queues[s].records)))
			t.queues[s].records = nil
		}
	}

	t.oldest = time.Time{}
	for s := range t.queues {
		if len(t.queues[s].records) > 0 {
			t.oldest = time.Now()
			break
		}
	}
}

// post posts up to a batch from the front of one queue.
func (t *telemetrySender) post(s stream) {
	queue := &t.queues[s]
	take := min(t.size(s), len(queue.records))
	if take == 0 {
		return
	}
	batch := queue.records[:take:take]
	queue.records = queue.records[take:]

	got, err := t.poster.post(batchBody(s, batch, t.identity))
	switch {
	case err != nil:
		t.failedBatches.Add(1)
		t.waitingUntil = time.Now().Add(t.nextBackOff())
		t.putBack(s, batch)
	case got.status >= 200 && got.status < 300:
		t.failuresInARow = 0
		t.postedBatches.Add(1)
		t.postedRecords.Add(int64(len(batch)))
		if got.took >= t.backOff.slowAnswer {
			t.waitingUntil = time.Now().Add(t.backOff.waitWhenSlow)
		}
	default:
		t.failedBatches.Add(1)
		t.refused(s, got, batch)
	}
}

func (t *telemetrySender) refused(s stream, got answer, batch []json.RawMessage) {
	now := time.Now()
	retryAfter, hasRetryAfter := retryAfterOf(got)
	waits := t.backOff

	switch {
	case got.status == http.StatusPaymentRequired:
		hold := waits.holdWhenOverTheLimit
		if hasRetryAfter {
			hold = retryAfter
		}
		t.heldUntil = now.Add(min(hold, waits.longestHoldWhenOverTheLimit))
		t.dropped.Add(int64(len(batch)))
	case got.status == http.StatusTooManyRequests:
		wait := waits.waitWhenThrottled
		if hasRetryAfter {
			wait = retryAfter
		}
		t.waitingUntil = now.Add(min(max(wait, time.Second), waits.longestWaitWhenThrottled))
		t.putBack(s, batch)
	case got.status == http.StatusForbidden:
		queue := &t.queues[s]
		queue.stoppedUntil = now.Add(waits.stopWhenForbidden)
		t.dropped.Add(int64(len(batch) + len(queue.records)))
		queue.records = nil
	case got.status >= 500:
		var wait time.Duration
		if hasRetryAfter {
			t.failuresInARow++
			wait = min(retryAfter, waits.longestWaitWhenDown)
		} else {
			wait = t.nextBackOff()
		}
		t.waitingUntil = now.Add(wait)
		t.putBack(s, batch)
	default:
		t.dropped.Add(int64(len(batch)))
	}
}

// retryAfterOf is how long an answer asks to wait: Retry-After in seconds, or
// for a 429 X-RateLimit-Reset, which is a time when it is that large.
func retryAfterOf(got answer) (time.Duration, bool) {
	number := func(name string) (int64, bool) {
		value, err := strconv.ParseInt(got.header.Get(name), 10, 64)
		return value, err == nil && value >= 0
	}
	if seconds, ok := number("Retry-After"); ok {
		return time.Duration(seconds) * time.Second, true
	}
	if got.status == http.StatusTooManyRequests {
		if reset, ok := number("X-RateLimit-Reset"); ok {
			if reset >= 1_000_000_000 {
				reset = max(reset-time.Now().Unix(), 0)
			}
			return time.Duration(reset) * time.Second, true
		}
	}
	return 0, false
}

// putBack puts a batch that was not taken back at the front of its queue.
func (t *telemetrySender) putBack(s stream, batch []json.RawMessage) {
	queue := &t.queues[s]
	queue.records = append(append([]json.RawMessage{}, batch...), queue.records...)
	most := t.size(s) * batchesKeptWhileWaiting
	if over := len(queue.records) - most; over > 0 {
		queue.records = queue.records[over:]
		t.dropped.Add(int64(over))
	}
}

// nextBackOff is how long to wait after another failure in a row: five
// seconds, then twice as long each time, up to five minutes.
func (t *telemetrySender) nextBackOff() time.Duration {
	wait := t.backOff.first << min(t.failuresInARow, 16)
	t.failuresInARow++
	return min(wait, t.backOff.longest)
}
