package larabug

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// What each telemetry stream records, and its JSON in the shape the PHP SDK
// posts, so the server reads Go's records as it reads PHP's and Rust's. The
// records are filled on the application's goroutine with what was read
// there; the JSON, the normalised SQL, the templating and the masking happen
// on the telemetry goroutine. Where Go does not know a value, the field is
// sent empty or zero, as the other SDKs send a value they do not have.

type stream int

const (
	streamRequests stream = iota
	streamJobs
	streamCommands
	streamTasks
	streamLogs
	streamCount
)

func (s stream) batchType() string {
	return [...]string{"requests_batch", "queue_jobs_batch", "commands_batch", "scheduled_tasks_batch", "logs_batch"}[s]
}

func (s stream) recordsKey() string {
	return [...]string{"requests", "jobs", "commands", "scheduled_tasks", "logs"}[s]
}

// record is one finished piece of work, or one log line, on its way to a
// batch.
type record interface {
	stream() stream
	toJSON(id identity, known statements) any
}

type queryRecord struct {
	sql        string
	connection string
	started    time.Time
	duration   time.Duration
}

type outgoingRecord struct {
	method   string
	host     string
	url      string
	status   int
	started  time.Time
	duration time.Duration
	// errorType is why there was no response: timeout, dns, tls,
	// connection_refused, or the error's own words.
	errorType string
}

// requestDetails is what the middleware saw of a sampled request.
type requestDetails struct {
	rawQuery       string
	ip             string
	userAgent      string
	headers        http.Header
	requestSize    int64
	userIdentifier string
}

type requestRecord struct {
	traceID, parentTraceID string
	started                time.Time
	duration               time.Duration
	method, route, path    string
	routeAction            string
	status                 int
	sampleRate             float64
	responseSize           int64
	queries                []queryRecord
	queryCount             int
	outgoing               []outgoingRecord
	outgoingCount          int
	cache                  []CacheCall
	cacheHits, cacheMisses int
	mail                   []mailRecord
	mailSent               int
	exceptions, logs       int
	jobsQueued             int
	details                *requestDetails
}

func (*requestRecord) stream() stream { return streamRequests }

func (r *requestRecord) toJSON(id identity, known statements) any {
	path := "/" + strings.TrimLeft(r.path, "/")
	if r.route != "" {
		// A secret route parameter is masked, as it is in an error report.
		path = maskRouteParameters(path, r.route)
	}

	details := r.details
	if details == nil {
		details = &requestDetails{}
	}
	headers := ""
	if len(details.headers) > 0 {
		encoded, _ := json.Marshal(maskValue(headersAsMap(details.headers)))
		headers = truncateRunes(string(encoded), 16_000)
	}

	sql := make([]queryJSON, 0, len(r.queries))
	for _, query := range r.queries {
		normalised, hash := known.normalise(query.connection, query.sql)
		sql = append(sql, queryJSON{
			SQL:        normalised,
			Hash:       hash,
			Connection: query.connection,
			DurationMs: milliseconds(query.duration),
			StartMs:    offsetMilliseconds(r.started, query.started),
		})
	}

	outgoing := make([]outgoingJSON, 0, len(r.outgoing))
	for _, request := range r.outgoing {
		outgoing = append(outgoing, outgoingAsJSON(request, r.started))
	}

	return requestJSON{
		Timestamp:      withMilliseconds(r.started),
		Method:         strings.ToUpper(r.method),
		RoutePath:      r.route,
		RouteAction:    truncateRunes(r.routeAction, 255),
		Path:           path,
		QueryKeys:      queryKeys(details.rawQuery),
		StatusCode:     r.status,
		DurationMs:     milliseconds(r.duration),
		SampleRate:     r.sampleRate,
		TraceID:        r.traceID,
		ParentTraceID:  r.parentTraceID,
		UserAgent:      truncateRunes(details.userAgent, 500),
		Host:           id.host,
		Headers:        headers,
		RequestSize:    max(details.requestSize, 0),
		ResponseSize:   r.responseSize,
		Environment:    id.environment,
		Release:        id.release,
		UserIdentifier: details.userIdentifier,
		IP:             details.ip,
		SQL:            sql,
		Outgoing:       outgoing,
		Mail:           mailAsJSON(r.mail, r.started),
		Notifications:  []any{},
		Cache:          cacheAsJSON(r.cache, r.started),
		CacheHits:      r.cacheHits,
		CacheMisses:    r.cacheMisses,
		MailSent:       r.mailSent,
		Queries:        r.queryCount,
		OutgoingCount:  r.outgoingCount,
		JobsQueued:     r.jobsQueued,
		Exceptions:     r.exceptions,
		Logs:           r.logs,
	}
}

// requestJSON is a request as the PHP SDK sends it. What Go has no value for
// is sent empty or zero.
type requestJSON struct {
	Timestamp      string         `json:"timestamp"`
	Method         string         `json:"method"`
	RoutePath      string         `json:"route_path"`
	RouteName      string         `json:"route_name"`
	RouteDomain    string         `json:"route_domain"`
	RouteAction    string         `json:"route_action"`
	Path           string         `json:"path"`
	QueryKeys      string         `json:"query_keys"`
	StatusCode     int            `json:"status_code"`
	DurationMs     float64        `json:"duration_ms"`
	SampleRate     float64        `json:"sample_rate"`
	TraceID        string         `json:"trace_id"`
	ParentTraceID  string         `json:"parent_trace_id"`
	ExceptionID    string         `json:"exception_id"`
	UserAgent      string         `json:"user_agent"`
	Host           string         `json:"host"`
	Headers        string         `json:"headers"`
	Payload        string         `json:"payload"`
	MemoryPeakKB   int            `json:"memory_peak_kb"`
	RequestSize    int64          `json:"request_size"`
	ResponseSize   int64          `json:"response_size"`
	Environment    string         `json:"environment"`
	Release        string         `json:"release"`
	UserIdentifier string         `json:"user_identifier"`
	IP             string         `json:"ip"`
	SQL            []queryJSON    `json:"sql"`
	Outgoing       []outgoingJSON `json:"outgoing"`
	Mail           []mailJSON     `json:"mail"`
	Notifications  []any          `json:"notifications"`
	Cache          []cacheJSON    `json:"cache"`

	// Go has no phases to time a request by.
	BootstrapMs        float64 `json:"bootstrap_ms"`
	BeforeMiddlewareMs float64 `json:"before_middleware_ms"`
	ActionMs           float64 `json:"action_ms"`
	RenderMs           float64 `json:"render_ms"`
	AfterMiddlewareMs  float64 `json:"after_middleware_ms"`
	SendingMs          float64 `json:"sending_ms"`
	TerminatingMs      float64 `json:"terminating_ms"`

	Queries           int `json:"queries"`
	CacheHits         int `json:"cache_hits"`
	CacheMisses       int `json:"cache_misses"`
	OutgoingCount     int `json:"outgoing_requests"`
	JobsQueued        int `json:"jobs_queued"`
	MailSent          int `json:"mail_sent"`
	NotificationsSent int `json:"notifications_sent"`
	Exceptions        int `json:"exceptions"`
	Logs              int `json:"logs"`
}

type queryJSON struct {
	SQL        string  `json:"sql"`
	Hash       string  `json:"hash"`
	Connection string  `json:"connection"`
	DurationMs float64 `json:"duration_ms"`
	StartMs    float64 `json:"start_ms"`
}

type outgoingJSON struct {
	Method     string  `json:"method"`
	Host       string  `json:"host"`
	URL        string  `json:"url"`
	StatusCode int     `json:"status_code"`
	DurationMs float64 `json:"duration_ms"`
	Failed     int     `json:"failed"`
	Error      string  `json:"error"`
	StartMs    float64 `json:"start_ms"`
}

func outgoingAsJSON(request outgoingRecord, start time.Time) outgoingJSON {
	// The PHP SDK says failed for a request that got no response. One that got
	// an error status has that status, and is not failed.
	failed := request.status == 0
	errorText := ""
	if failed {
		errorText = request.errorType
	}
	return outgoingJSON{
		Method:     strings.ToUpper(request.method),
		Host:       request.host,
		URL:        outgoingURL(request.url),
		StatusCode: request.status,
		DurationMs: milliseconds(request.duration),
		Failed:     boolNumber(failed),
		Error:      truncateRunes(errorText, 255),
		StartMs:    offsetMilliseconds(start, request.started),
	}
}

// JobStatus is how a job attempt ended, in the words the PHP SDK sends.
type JobStatus string

const (
	// JobCompleted: the attempt finished.
	JobCompleted JobStatus = "completed"
	// JobReleased: the attempt failed or was put back, and the job will run
	// again.
	JobReleased JobStatus = "released"
	// JobFailed: the attempt failed and the job will not run again.
	JobFailed JobStatus = "failed"
)

type jobRecord struct {
	traceID, parentTraceID string
	started, ended         time.Time
	name, id               string
	connection, queue      string
	attempt                int
	maxTries, timeout      int
	status                 JobStatus
	sampleRate             float64
	mail                   []mailRecord
	mailSent               int
}

func (*jobRecord) stream() stream { return streamJobs }

func (r *jobRecord) toJSON(id identity, _ statements) any {
	ended := iso8601(r.ended)
	record := map[string]any{
		"job_id":          r.id,
		"job_class":       truncateRunes(r.name, 252),
		"display_name":    truncateRunes(r.name, 252),
		"connection":      r.connection,
		"queue":           r.queue,
		"status":          string(r.status),
		"attempts":        r.attempt,
		"max_tries":       positiveOrNil(r.maxTries),
		"timeout":         positiveOrNil(r.timeout),
		"tags":            []any{},
		"trace_id":        r.traceID,
		"parent_trace_id": r.parentTraceID,
		// When the job was queued is not known, so it is when the attempt
		// ended, as the Rust SDK sends it.
		"created_at":   ended,
		"reserved_at":  iso8601(r.started),
		"duration_ms":  milliseconds(r.ended.Sub(r.started)),
		"memory_usage": nil,
		"mail":         mailAsJSON(r.mail, r.started),
		"mail_sent":    r.mailSent,
		"sample_rate":  r.sampleRate,
		"environment":  id.environment,
	}
	switch r.status {
	case JobCompleted:
		record["completed_at"] = ended
	case JobFailed:
		record["failed_at"] = ended
	case JobReleased:
		record["available_at"] = ended
	}
	return record
}

type commandRecord struct {
	traceID, parentTraceID string
	started                time.Time
	duration               time.Duration
	name, arguments        string
	exitCode               int
	mail                   []mailRecord
	mailSent               int
}

func (*commandRecord) stream() stream { return streamCommands }

func (r *commandRecord) toJSON(id identity, _ statements) any {
	return map[string]any{
		"command":         truncateRunes(r.name, 255),
		"exit_code":       max(r.exitCode, 0),
		"duration_ms":     milliseconds(r.duration),
		"memory_peak_kb":  0,
		"trace_id":        r.traceID,
		"parent_trace_id": r.parentTraceID,
		"arguments":       truncateRunes(maskText(r.arguments), 1000),
		"mail":            mailAsJSON(r.mail, r.started),
		"mail_sent":       r.mailSent,
		"environment":     id.environment,
		"release":         id.release,
		"host":            id.host,
		"started_at":      plainTime(r.started),
	}
}

// TaskStatus is how a scheduled task run ended, in the PHP SDK's words.
type TaskStatus string

const (
	// TaskRan: the task ran and succeeded.
	TaskRan TaskStatus = "ran"
	// TaskFailed: the task ran and failed.
	TaskFailed TaskStatus = "failed"
	// TaskSkipped: the task was due but did not run.
	TaskSkipped TaskStatus = "skipped"
)

type taskRecord struct {
	traceID, parentTraceID string
	name, expression       string
	withoutOverlapping     bool
	status                 TaskStatus
	duration               time.Duration
	ranAt                  time.Time
}

func (*taskRecord) stream() stream { return streamTasks }

func (r *taskRecord) toJSON(id identity, _ statements) any {
	return map[string]any{
		"task":                truncateRunes(r.name, 255),
		"expression":          truncateRunes(r.expression, 100),
		"status":              string(r.status),
		"duration_ms":         milliseconds(r.duration),
		"trace_id":            r.traceID,
		"parent_trace_id":     r.parentTraceID,
		"without_overlapping": boolNumber(r.withoutOverlapping),
		"environment":         id.environment,
		"release":             id.release,
		"host":                id.host,
		"ran_at":              plainTime(r.ranAt),
	}
}

type logRecord struct {
	level                  slog.Level
	channel                string
	message                string
	context                map[string]any
	traceID, parentTraceID string
	occurred               time.Time
}

func (*logRecord) stream() stream { return streamLogs }

func (r *logRecord) toJSON(id identity, _ statements) any {
	message := maskText(strings.TrimSpace(r.message))
	if message == "" {
		// The server drops a line without a message.
		message = r.channel
	}
	context := map[string]any{}
	if len(r.context) > 0 {
		context, _ = maskValue(normaliseValue(r.context)).(map[string]any)
	}
	return logJSON{
		Timestamp:     iso8601WithMilliseconds(r.occurred),
		Level:         levelName(r.level),
		Channel:       truncateRunes(r.channel, 64),
		Message:       truncateRunes(message, maxMessageLength),
		Context:       context,
		Extra:         map[string]any{},
		TraceID:       r.traceID,
		ParentTraceID: r.parentTraceID,
		Environment:   id.environment,
		Release:       id.release,
	}
}

type logJSON struct {
	Timestamp      string         `json:"timestamp"`
	Level          string         `json:"level"`
	Channel        string         `json:"channel"`
	Message        string         `json:"message"`
	Context        map[string]any `json:"context"`
	Extra          map[string]any `json:"extra"`
	TraceID        string         `json:"trace_id"`
	ParentTraceID  string         `json:"parent_trace_id"`
	ExceptionID    string         `json:"exception_id"`
	UserIdentifier string         `json:"user_identifier"`
	Environment    string         `json:"environment"`
	Release        string         `json:"release"`
}

// levelName is a slog level in the PHP SDK's words.
func levelName(level slog.Level) string {
	switch {
	case level >= slog.LevelError:
		return "error"
	case level >= slog.LevelWarn:
		return "warning"
	case level >= slog.LevelInfo:
		return "info"
	default:
		return "debug"
	}
}

// batchBody is the body of a batch. Logs and jobs carry "additional", as the
// PHP SDK's envelope adds it to those two. The records are JSON already, so
// they are joined as they are rather than encoded again.
func batchBody(s stream, records []json.RawMessage, id identity) []byte {
	project, _ := json.Marshal(id.projectKey)
	size := 100 + len(project)
	for _, record := range records {
		size += len(record) + 1
	}

	body := make([]byte, 0, size)
	body = append(body, `{"type":"`...)
	body = append(body, s.batchType()...)
	body = append(body, `","project":`...)
	body = append(body, project...)
	body = append(body, `,"`...)
	body = append(body, s.recordsKey()...)
	body = append(body, `":[`...)
	for index, record := range records {
		if index > 0 {
			body = append(body, ',')
		}
		body = append(body, record...)
	}
	body = append(body, `],"count":`...)
	body = strconv.AppendInt(body, int64(len(records)), 10)
	if s == streamLogs || s == streamJobs {
		body = append(body, `,"additional":[]`...)
	}
	return append(body, '}')
}

func boolNumber(value bool) int {
	if value {
		return 1
	}
	return 0
}

func positiveOrNil(value int) any {
	if value > 0 {
		return value
	}
	return nil
}
