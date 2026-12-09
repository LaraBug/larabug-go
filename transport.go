package larabug

import (
	"bytes"
	"context"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Sending error reports, from a goroutine of the SDK's own. The application
// only puts an event in a bounded queue, which never waits: when the queue is
// full, the event is dropped. The goroutine resolves the stack, builds the
// JSON, and posts it with a timeout, so a slow or unreachable LaraBug only
// ever holds up the goroutine.
//
// It keeps two habits of the PHP SDK: the same error (type, message, file and
// line) is sent at most once a minute, and a 402 or 429 stops sending for as
// long as Retry-After says. A report that could not be delivered is not sent
// again. The same goroutine sends the dependencies.

const (
	sameErrorWindow = time.Minute
	// After a 402 that does not say how long, and the longest an answer may
	// ask for. The PHP SDK's values.
	defaultPause = 5 * time.Minute
	longestPause = time.Hour
	// After a 429 that does not say how long. The server's limits are per
	// minute.
	defaultPauseWhenThrottled = time.Minute
	// The largest answer that is read.
	longestAnswer = 64 * 1024
)

// sdkRequestKey marks the SDK's own posts, so the outgoing request transport
// never records them, whatever transport the application installed.
type sdkRequestKey struct{}

// poster posts bodies to LaraBug with the DSN's key.
type poster struct {
	url      string
	loginKey string
	client   *http.Client
	header   string
}

type answer struct {
	status int
	header http.Header
	body   []byte
	took   time.Duration
}

func newPoster(dsn DSN, config Config) *poster {
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Transport: sdkTransport()}
	} else {
		copied := *client
		client = &copied
	}
	client.Timeout = config.Timeout
	// A redirect is not followed: following one would either drop the key or
	// hand it to another host.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &poster{url: dsn.Endpoint, loginKey: dsn.LoginKey, client: client, header: sdkHeader()}
}

// sdkTransport is a transport of the SDK's own, so an application that wraps
// http.DefaultTransport never sees the SDK's posts.
func sdkTransport() http.RoundTripper {
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		return transport.Clone()
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

// post sends a body and reads the answer. An error means there was no answer.
func (p *poster) post(body []byte) (answer, error) {
	ctx := context.WithValue(context.Background(), sdkRequestKey{}, true)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return answer{}, err
	}
	// The headers the PHP SDK sends, so the server authenticates the key the
	// same way.
	request.Header.Set("Authorization", "Bearer "+p.loginKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "larabug-go/"+Version)
	request.Header.Set("X-LaraBug-Sdk", p.header)

	started := time.Now()
	response, err := p.client.Do(request)
	if err != nil {
		return answer{}, err
	}
	defer response.Body.Close()

	read, _ := io.ReadAll(io.LimitReader(response.Body, longestAnswer))
	// What is left is read and thrown away, so the connection is reused.
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))

	return answer{status: response.StatusCode, header: response.Header, body: read, took: time.Since(started)}, nil
}

// pauseFor is how long to pause for an answer's Retry-After: a number of
// seconds, between one second and an hour. A date, or nothing, pauses for the
// default.
func pauseFor(retryAfter string, fallback time.Duration) time.Duration {
	seconds, err := strconv.ParseUint(strings.TrimSpace(retryAfter), 10, 32)
	if err != nil {
		return fallback
	}
	return min(max(time.Duration(seconds)*time.Second, time.Second), longestPause)
}

// errorSender is the goroutine that sends error reports and dependencies.
type errorSender struct {
	poster   *poster
	identity identity
	queue    chan senderMessage
	done     chan struct{}
	stopOnce sync.Once

	// pending counts messages queued or being handled, for flush.
	pending atomic.Int64
	// What happened so far, for the test report and the tests.
	sent       atomic.Int64
	dropped    atomic.Int64
	failed     atomic.Int64
	lastStatus atomic.Int64

	// Only the goroutine touches these.
	lastSent    map[uint64]time.Time
	pausedUntil time.Time
	scans       *scheduledScan
	nextScan    time.Time
}

type senderMessage struct {
	event     *event
	scanNow   *scanRequest
	test      *testRequest
	scheduled bool
}

type scanRequest struct {
	modules modulesList
	answer  chan ScanResult
}

// startErrorSender starts the goroutine. With a scan, it also sends the
// dependencies: now, unless LaraBug answered for the same list less than a day
// ago, and then once a day.
func startErrorSender(p *poster, id identity, queueSize int, scan *scheduledScan) *errorSender {
	s := &errorSender{
		poster:   p,
		identity: id,
		queue:    make(chan senderMessage, max(queueSize, 1)),
		done:     make(chan struct{}),
		lastSent: map[uint64]time.Time{},
		scans:    scan,
	}
	if scan != nil {
		// Queued like a report, so a short program's Close waits for it.
		s.send(senderMessage{scheduled: true})
	}
	go s.run()
	return s
}

// enqueue queues an event without waiting, and reports whether it was queued.
func (s *errorSender) enqueue(e event) bool {
	return s.send(senderMessage{event: &e})
}

func (s *errorSender) send(message senderMessage) bool {
	s.pending.Add(1)
	select {
	case s.queue <- message:
		return true
	default:
		s.pending.Add(-1)
		s.dropped.Add(1)
		return false
	}
}

// flush waits until nothing is queued or being sent, or until the deadline.
func (s *errorSender) flush(deadline time.Time) bool {
	for {
		if s.pending.Load() <= 0 {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *errorSender) stop() {
	s.stopOnce.Do(func() { close(s.done) })
}

func (s *errorSender) run() {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()

	for {
		var due <-chan time.Time
		if !s.nextScan.IsZero() {
			timer.Reset(time.Until(s.nextScan))
			due = timer.C
		}

		select {
		case <-s.done:
			return
		case message := <-s.queue:
			s.safely(func() { s.handle(message) })
			s.pending.Add(-1)
		case <-due:
			s.safely(s.scheduledScan)
		}

		timer.Stop()
	}
}

// safely runs a step so that a bug in it loses what it was working on, not
// the goroutine and every report after it.
func (s *errorSender) safely(step func()) {
	defer func() {
		if recover() != nil {
			s.failed.Add(1)
		}
	}()
	step()
}

func (s *errorSender) handle(message senderMessage) {
	switch {
	case message.event != nil:
		s.report(*message.event)
	case message.scheduled:
		s.scheduledScan()
	case message.test != nil:
		s.test(message.test)
	case message.scanNow != nil:
		result := s.scan(message.scanNow.modules)
		message.scanNow.answer <- result
	}
}

func (s *errorSender) isPaused() bool {
	return time.Now().Before(s.pausedUntil)
}

func (s *errorSender) report(e event) {
	if s.isPaused() {
		s.dropped.Add(1)
		return
	}

	report := buildReport(e, s.identity)
	if s.wasSentRecently(report) {
		s.dropped.Add(1)
		return
	}

	got, err := s.poster.post(encodeReport(report))
	if err != nil {
		s.lastStatus.Store(0)
		s.failed.Add(1)
		return
	}

	s.lastStatus.Store(int64(got.status))
	if got.status >= 200 && got.status < 300 {
		s.sent.Add(1)
		return
	}

	s.failed.Add(1)
	s.pauseIfAsked(got)
}

// pauseIfAsked pauses sending when LaraBug's answer asks for it. 402: the
// plan's limit is reached. 429: too many requests.
func (s *errorSender) pauseIfAsked(got answer) {
	var fallback time.Duration
	switch got.status {
	case http.StatusPaymentRequired:
		fallback = defaultPause
	case http.StatusTooManyRequests:
		fallback = defaultPauseWhenThrottled
	default:
		return
	}
	s.pausedUntil = time.Now().Add(pauseFor(got.header.Get("Retry-After"), fallback))
}

// wasSentRecently reports whether the same error was sent less than a minute
// ago, and remembers that it is sent now when it was not.
func (s *errorSender) wasSentRecently(report reportPayload) bool {
	now := time.Now()
	hash := fnv.New64a()
	exception := report.Exception
	file := ""
	if exception.File != nil {
		file = *exception.File
	}
	for _, part := range []string{exception.Class, exception.Exception, file, strconv.Itoa(exception.Line), exception.Fingerprint} {
		hash.Write([]byte(part))
		hash.Write([]byte{0})
	}
	key := hash.Sum64()

	if len(s.lastSent) > 1000 {
		for known, at := range s.lastSent {
			if now.Sub(at) >= sameErrorWindow {
				delete(s.lastSent, known)
			}
		}
	}

	if at, ok := s.lastSent[key]; ok && now.Sub(at) < sameErrorWindow {
		return true
	}
	s.lastSent[key] = now
	return false
}
