package larabug

import (
	"encoding/json"
	"log/slog"
	"net/http"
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
	toJSON(id identity, known statements) map[string]any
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
	exceptions, logs       int
	jobsQueued             int
	details                *requestDetails
}

func (*requestRecord) stream() stream { return streamRequests }

func (r *requestRecord) toJSON(id identity, known statements) map[string]any {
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

	sql := make([]map[string]any, 0, len(r.queries))
	for _, query := range r.queries {
		normalised, hash := known.normalise(query.connection, query.sql)
		sql = append(sql, map[string]any{
			"sql":         normalised,
			"hash":        hash,
			"connection":  query.connection,
			"duration_ms": milliseconds(query.duration),
			"start_ms":    offsetMilliseconds(r.started, query.started),
		})
	}

	outgoing := make([]map[string]any, 0, len(r.outgoing))
	for _, request := range r.outgoing {
		outgoing = append(outgoing, outgoingJSON(request, r.started))
	}

	record := map[string]any{
		"timestamp":       withMilliseconds(r.started),
		"method":          strings.ToUpper(r.method),
		"route_path":      r.route,
		"route_name":      "",
		"route_domain":    "",
		"route_action":    truncateRunes(r.routeAction, 255),
		"path":            path,
		"query_keys":      queryKeys(details.rawQuery),
		"status_code":     r.status,
		"duration_ms":     milliseconds(r.duration),
		"sample_rate":     r.sampleRate,
		"trace_id":        r.traceID,
		"parent_trace_id": r.parentTraceID,
		"exception_id":    "",
		"user_agent":      truncateRunes(details.userAgent, 500),
		"host":            id.host,
		"headers":         headers,
		"payload":         "",
		"memory_peak_kb":  0,
		"request_size":    max(details.requestSize, 0),
		"response_size":   r.responseSize,
		"environment":     id.environment,
		"release":         id.release,
		"user_identifier": details.userIdentifier,
		"ip":              details.ip,
		"sql":             sql,
		"outgoing":        outgoing,
		"mail":            []any{},
		"notifications":   []any{},
		"cache":           []any{},

		// Go has no phases to time a request by.
		"bootstrap_ms":         0.0,
		"before_middleware_ms": 0.0,
		"action_ms":            0.0,
		"render_ms":            0.0,
		"after_middleware_ms":  0.0,
		"sending_ms":           0.0,
		"terminating_ms":       0.0,

		"queries":            r.queryCount,
		"cache_hits":         0,
		"cache_misses":       0,
		"outgoing_requests":  r.outgoingCount,
		"jobs_queued":        r.jobsQueued,
		"mail_sent":          0,
		"notifications_sent": 0,
		"exceptions":         r.exceptions,
		"logs":               r.logs,
	}

	return record
}

func outgoingJSON(request outgoingRecord, start time.Time) map[string]any {
	// The PHP SDK says failed for a request that got no response. One that got
	// an error status has that status, and is not failed.
	failed := request.status == 0
	errorText := ""
	if failed {
		errorText = request.errorType
	}
	return map[string]any{
		"method":      strings.ToUpper(request.method),
		"host":        request.host,
		"url":         outgoingURL(request.url),
		"status_code": request.status,
		"duration_ms": milliseconds(request.duration),
		"failed":      boolNumber(failed),
		"error":       truncateRunes(errorText, 255),
		"start_ms":    offsetMilliseconds(start, request.started),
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
}

func (*jobRecord) stream() stream { return streamJobs }

func (r *jobRecord) toJSON(id identity, _ statements) map[string]any {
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
		"mail":         []any{},
		"mail_sent":    0,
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
}

func (*commandRecord) stream() stream { return streamCommands }

func (r *commandRecord) toJSON(id identity, _ statements) map[string]any {
	return map[string]any{
		"command":         truncateRunes(r.name, 255),
		"exit_code":       max(r.exitCode, 0),
		"duration_ms":     milliseconds(r.duration),
		"memory_peak_kb":  0,
		"trace_id":        r.traceID,
		"parent_trace_id": r.parentTraceID,
		"arguments":       truncateRunes(maskText(r.arguments), 1000),
		"mail":            []any{},
		"mail_sent":       0,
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

func (r *taskRecord) toJSON(id identity, _ statements) map[string]any {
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

func (r *logRecord) toJSON(id identity, _ statements) map[string]any {
	message := maskText(strings.TrimSpace(r.message))
	if message == "" {
		// The server drops a line without a message.
		message = r.channel
	}
	context := map[string]any{}
	if len(r.context) > 0 {
		context, _ = maskValue(normaliseValue(r.context)).(map[string]any)
	}
	return map[string]any{
		"timestamp":       iso8601WithMilliseconds(r.occurred),
		"level":           levelName(r.level),
		"channel":         truncateRunes(r.channel, 64),
		"message":         truncateRunes(message, maxMessageLength),
		"context":         context,
		"extra":           map[string]any{},
		"trace_id":        r.traceID,
		"parent_trace_id": r.parentTraceID,
		"exception_id":    "",
		"user_identifier": "",
		"environment":     id.environment,
		"release":         id.release,
	}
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
// PHP SDK's envelope adds it to those two.
func batchBody(s stream, records []json.RawMessage, id identity) []byte {
	body := map[string]any{
		"type":         s.batchType(),
		"project":      id.projectKey,
		s.recordsKey(): records,
		"count":        len(records),
	}
	if s == streamLogs || s == streamJobs {
		body["additional"] = []any{}
	}
	encoded, _ := json.Marshal(body)
	return encoded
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
