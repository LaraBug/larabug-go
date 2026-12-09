package larabug

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// Middleware records each request on any net/http router: its method, route,
// status and duration, the queries and outgoing requests made with its
// context, and its user. Errors reported with the request's context say they
// came from it. Outermost, so it sees every request:
//
//	handler := larabug.Middleware(mux)
//
// A panic in the handler is reported with the stack of where it happened,
// and the request answered with 500 Internal Server Error, as net/http would
// otherwise close the connection without an answer. When the handler had
// already started its answer, the connection is closed instead. An
// application with a recoverer of its own sets Config.RepanicInMiddleware,
// and the panic is passed on to it once it is reported. http.ErrAbortHandler
// is always passed on and never reported.
//
// The route is the pattern Go's ServeMux matched (Request.Pattern), or what
// SetRoute was given. A request is sampled at LB_REQUEST_SAMPLE_RATE, and a
// 5xx is kept at LB_REQUEST_EXCEPTION_SAMPLE_RATE.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, recording := StartRequest(r)
		if recording == nil {
			next.ServeHTTP(w, r)
			return
		}

		writer := &responseWriter{ResponseWriter: w}
		defer func() {
			value := recover()
			if value == nil {
				return
			}
			recording.Panicked(value)
			recording.Finish(http.StatusInternalServerError, writer.size)

			if value == http.ErrAbortHandler || recording.client.config.RepanicInMiddleware {
				panic(value)
			}
			if writer.status != 0 {
				// Too late to answer 500: the answer has begun. Closing the
				// connection tells the client it is broken, and net/http
				// logs nothing for this value.
				panic(http.ErrAbortHandler)
			}
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}()

		next.ServeHTTP(writer, r)

		// The route is read from r.Pattern when the record is made.
		recording.Finish(writer.statusCode(), writer.size)
	})
}

// SetRoute names the route of the request a context belongs to, for a router
// that does not set Request.Pattern. Parameters may be written as the router
// writes them: /orders/{id}, /orders/:id and /orders/{id:[0-9]+} are all
// /orders/{id}.
func SetRoute(ctx context.Context, pattern string) {
	if w := workFrom(ctx); w != nil && w.kind == kindRequest {
		w.mu.Lock()
		w.origin.route = routePattern(pattern)
		w.mu.Unlock()
	}
}

// RequestRecording is one request being recorded, for a router whose
// handlers are not net/http's. The adapters in this repository use it; an
// application with net/http uses Middleware.
type RequestRecording struct {
	client   *client
	work     *work
	request  *http.Request
	record   bool
	finished bool
	action   string
}

// StartRequest starts recording a request, and returns the request with a
// context that carries it. Call Finish when the response is written. It
// returns a nil recording when the SDK is not running; every method of a nil
// recording does nothing.
func StartRequest(r *http.Request) (*http.Request, *RequestRecording) {
	c := current.Load()
	if c == nil {
		return r, nil
	}

	parent := ""
	if header := r.Header.Get("traceparent"); header != "" {
		parent = parseTraceparent(header)
	}
	w := newWork(kindRequest, parent)

	recording := &RequestRecording{client: c, work: w}
	if t := c.telemetry; t != nil && t.config.Requests && !isIgnoredPath(r.URL.Path) {
		recording.record = true
		w.detail = kept(w.roll, t.config.RequestSampleRate)
	}

	r = r.WithContext(withWork(r.Context(), w))
	recording.request = r
	w.request = r
	return r, recording
}

// SetRoute names the request's route, as SetRoute does. An empty pattern
// leaves the route as it was.
func (rec *RequestRecording) SetRoute(pattern string) {
	if rec == nil || pattern == "" {
		return
	}
	rec.work.mu.Lock()
	rec.work.origin.route = routePattern(pattern)
	rec.work.mu.Unlock()
}

// SetRouteAction names the handler that served the request.
func (rec *RequestRecording) SetRouteAction(name string) {
	if rec == nil {
		return
	}
	rec.action = name
}

// Panicked reports a panic of the handler, with the stack of where it
// happened. Call it from the deferred function that recovered the panic.
func (rec *RequestRecording) Panicked(value any) {
	if rec == nil || value == nil || value == http.ErrAbortHandler || !rec.client.config.CapturePanics {
		return
	}
	rec.client.capture(rec.request.Context(), nil, value, callers(1))
}

// Finish ends the recording with the response's status and size, and sends
// the request's record when it is sampled. Only the first call counts.
func (rec *RequestRecording) Finish(status int, responseSize int64) {
	if rec == nil || rec.finished {
		return
	}
	rec.finished = true
	if !rec.record {
		return
	}

	t := rec.client.telemetry
	w := rec.work
	if status == 0 {
		status = http.StatusOK
	}

	sampleRate := 0.0
	head := t.config.RequestSampleRate
	switch {
	case w.detail:
		sampleRate = reportedRate(head)
	case status >= 500 && kept(rand.Float64(), t.config.RequestExceptionSampleRate):
		sampleRate = reportedRate(head + (1-head)*t.config.RequestExceptionSampleRate)
	default:
		return
	}

	r := rec.request
	w.mu.Lock()
	route := w.origin.route
	if route == "" && r.Pattern != "" {
		route = routePattern(r.Pattern)
	}
	record := &requestRecord{
		traceID:       w.traceID,
		parentTraceID: w.parentTraceID,
		started:       w.started,
		duration:      time.Since(w.started),
		method:        r.Method,
		route:         route,
		path:          r.URL.Path,
		routeAction:   rec.action,
		status:        status,
		sampleRate:    sampleRate,
		responseSize:  max(responseSize, 0),
		queries:       w.queries,
		queryCount:    w.queryCount,
		outgoing:      w.outgoing,
		outgoingCount: w.outgoingCount,
		cache:         w.cache,
		cacheHits:     w.cacheHits,
		cacheMisses:   w.cacheMisses,
		mail:          w.mail,
		mailSent:      w.mailSent,
		exceptions:    w.exceptions,
		logs:          w.logs,
		jobsQueued:    w.jobsQueued,
	}
	user := w.user
	w.mu.Unlock()

	// The details of a sampled request; a 5xx kept anyway carries its counts
	// without them.
	if w.detail {
		record.details = &requestDetails{
			rawQuery:       r.URL.RawQuery,
			ip:             remoteIP(r),
			userAgent:      r.UserAgent(),
			headers:        r.Header.Clone(),
			requestSize:    r.ContentLength,
			userIdentifier: userIdentifier(user),
		}
	}

	t.send(record)
}

// kept reports whether a value chosen evenly between 0 and 1 is kept at a
// rate.
func kept(roll, rate float64) bool {
	return rate >= 1 || (rate > 0 && roll < rate)
}

// reportedRate is a rate as the PHP SDK sends it: anything outside (0, 1] is 1.
func reportedRate(rate float64) float64 {
	if rate > 0 && rate <= 1 {
		return rate
	}
	return 1
}

// The paths whose requests are never sent: health checks and metrics, which
// a load balancer or Prometheus calls all day.
func isIgnoredPath(path string) bool {
	switch {
	case path == "/up", path == "/livez", path == "/readyz", path == "/metrics":
		return true
	case strings.HasPrefix(path, "/health"):
		return true
	}
	return false
}

func userIdentifier(user User) string {
	if user == nil {
		return ""
	}
	switch id := user["id"].(type) {
	case string:
		return truncateRunes(id, 255)
	case nil:
		return ""
	default:
		if normalised := normaliseValue(id); normalised != nil {
			switch normalised.(type) {
			case float64, string, bool:
				return truncateRunes(strings.TrimSpace(strings.Trim(jsonText(normalised), `"`)), 255)
			}
		}
	}
	return ""
}

func fullURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	if host == "" {
		return r.URL.RequestURI()
	}
	return scheme + "://" + host + r.URL.RequestURI()
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// responseWriter notes the status and the size of a response. It passes
// Flush and Hijack on, and Unwrap lets http.ResponseController reach the
// writer underneath.
type responseWriter struct {
	http.ResponseWriter
	status int
	size   int64
}

func (w *responseWriter) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(data)
	w.size += int64(n)
	return n, err
}

func (w *responseWriter) ReadFrom(reader io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := io.Copy(writerOnly{w.ResponseWriter}, reader)
	w.size += n
	return n, err
}

type writerOnly struct{ io.Writer }

func (w *responseWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffer, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil && w.status == 0 {
		// A hijacked connection, such as a WebSocket, switched protocols.
		w.status = http.StatusSwitchingProtocols
	}
	return conn, buffer, err
}

func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *responseWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// Transport records the outgoing requests made with a request's, job's or
// command's context, and sends a traceparent header to the hosts in
// LB_TRACE_PROPAGATION_TARGETS. A nil base is http.DefaultTransport.
//
//	client := &http.Client{Transport: larabug.Transport(nil)}
//	request, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
func Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{base: base}
}

type transport struct {
	base http.RoundTripper
}

func (t *transport) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	w := workFrom(ctx)
	c := current.Load()
	if w == nil || c == nil || ctx.Value(sdkRequestKey{}) != nil {
		return t.base.RoundTrip(request)
	}

	if request.Header.Get("traceparent") == "" && isPropagationTarget(c.config.TracePropagationTargets, request.URL.Hostname()) {
		// A RoundTripper must not change the request it was given.
		request = request.Clone(ctx)
		request.Header.Set("traceparent", traceparent(w.traceID))
	}

	started := time.Now()
	response, err := t.base.RoundTrip(request)

	if c.telemetry != nil && c.telemetry.config.Requests {
		record := outgoingRecord{
			method: request.Method,
			// The host alone, as the other SDKs send it.
			host:     request.URL.Hostname(),
			url:      request.URL.String(),
			started:  started,
			duration: time.Since(started),
		}
		if err != nil {
			record.errorType = errorType(err)
		} else {
			record.status = response.StatusCode
		}
		w.mu.Lock()
		w.outgoingCount++
		if w.detail && len(w.outgoing) < c.telemetry.config.RequestMaxOutgoing {
			w.outgoing = append(w.outgoing, record)
		}
		w.mu.Unlock()
	}

	return response, err
}

func isPropagationTarget(targets []string, host string) bool {
	host = strings.ToLower(host)
	if host == "" {
		return false
	}
	for _, target := range targets {
		target = strings.ToLower(strings.TrimSpace(target))
		if suffix, ok := strings.CutPrefix(target, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if host == target {
			return true
		}
	}
	return false
}

// errorType is why an outgoing request got no response, in the words the
// Rust SDK sends: timeout, dns, tls, connection_refused, or the error's own.
func errorType(err error) string {
	var dnsError *net.DNSError
	var certificateError *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameError x509.HostnameError
	var recordHeader tls.RecordHeaderError
	var timeout interface{ Timeout() bool }

	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.As(err, &dnsError):
		return "dns"
	case errors.As(err, &certificateError), errors.As(err, &unknownAuthority), errors.As(err, &hostnameError), errors.As(err, &recordHeader):
		return "tls"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return truncateRunes(maskText(err.Error()), 255)
}
