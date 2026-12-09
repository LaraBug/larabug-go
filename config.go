package larabug

import (
	"log/slog"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is how the SDK reports. Init reads it from the environment, with
// the same LB_ names the other LaraBug SDKs read, and hands it to the
// functions passed to Init to change before anything starts:
//
//	larabug.Init(func(config *larabug.Config) {
//		config.Release = version
//		config.Telemetry.RequestSampleRate = 0.25
//	})
type Config struct {
	// DSN is where reports go, and the keys they are sent with. LB_DSN.
	// Without it nothing is reported and nothing is sent.
	DSN string

	// Environment is the environment the application runs in. APP_ENV, else
	// production.
	Environment string

	// Environments are the environments the SDK runs in. LB_ENVIRONMENTS,
	// comma separated, else production only. Outside them the SDK starts
	// nothing: no reports, no telemetry, no dependencies.
	Environments []string

	// Release is the application's version, such as a tag or a commit hash,
	// sent with each report and each telemetry record. LB_RELEASE.
	Release string

	// Host is the machine's name, sent with each report. Defaults to the
	// host name.
	Host string

	// CapturePanics says whether the middleware and the wrappers for jobs,
	// commands and scheduled tasks report a panic before passing it on.
	// LB_CAPTURE_PANICS, else true. Recover and Repanic always report.
	CapturePanics bool

	// QueueSize is how many error reports may wait to be sent. One more is
	// dropped. 100.
	QueueSize int

	// Timeout is how long one post to LaraBug may take. Five seconds.
	Timeout time.Duration

	// CVEScan says whether the modules built into the binary are sent to be
	// checked for known vulnerabilities. LB_CVE_ENABLED: not set is
	// CVEScanAuto, true is CVEScanAlways, false is CVEScanOff.
	CVEScan CVEScan

	// TracePropagationTargets are the hosts the outgoing request transport
	// sends a traceparent header to, so a LaraBug application there links
	// its request to this one. LB_TRACE_PROPAGATION_TARGETS, comma separated;
	// "*.example.com" matches every host under example.com. None by default.
	TracePropagationTargets []string

	// Ignore lists the errors that are never reported, as the PHP SDK's
	// dont_report does: ErrorIs(err) for an error value, ErrorAs[T]() for an
	// error type, or any func(error) bool. An error matches when it, or an
	// error it wraps, does. A panic whose value is a matching error is not
	// reported either.
	//
	//	config.Ignore = []larabug.ErrorMatcher{
	//		larabug.ErrorIs(context.Canceled),
	//		larabug.ErrorAs[*NotFoundError](),
	//	}
	Ignore []ErrorMatcher

	// RepanicInMiddleware makes Middleware pass a panic on after reporting
	// it, for an application with a recoverer of its own outside it. By
	// default Middleware answers 500 itself.
	RepanicInMiddleware bool

	// Fingerprint, when set, is asked for the fingerprint of every error
	// that has none of its own. Errors with the same fingerprint are one
	// issue in LaraBug. An empty answer keeps LaraBug's own grouping.
	Fingerprint func(err error) string

	// HTTPClient sends every post to LaraBug, for a self hosted LaraBug
	// behind a certificate of your own authority. When it is nil, the SDK
	// uses a client of its own. Redirects are never followed either way.
	HTTPClient *http.Client

	// Telemetry is what the application does: requests, queries, outgoing
	// requests, jobs, commands, scheduled tasks and logs.
	Telemetry TelemetryConfig
}

// TelemetryConfig says which streams are sent and how much of each. Every
// stream is on by default, with the PHP SDK's defaults.
type TelemetryConfig struct {
	// Enabled turns all telemetry on or off. LB_TELEMETRY, else true.
	Enabled bool

	// Requests turns on requests, with their queries and outgoing requests.
	// LB_TRACK_REQUESTS, else true.
	Requests bool
	// RequestSampleRate is the share of requests sent, from 0 to 1.
	// LB_REQUEST_SAMPLE_RATE, else 0.1.
	RequestSampleRate float64
	// RequestExceptionSampleRate is the share of the other requests sent
	// anyway when they end in a 5xx. LB_REQUEST_EXCEPTION_SAMPLE_RATE, else 1.
	RequestExceptionSampleRate float64
	// RequestMaxQueries is how many queries a request keeps. The count goes
	// on past it. LB_REQUEST_MAX_QUERIES, else 100.
	RequestMaxQueries int
	// RequestMaxOutgoing is how many outgoing requests a request keeps.
	// LB_REQUEST_MAX_OUTGOING, else 50.
	RequestMaxOutgoing int
	// RequestMaxCacheEvents is how many cache calls (RecordCache) a request
	// keeps. Its hits and misses are counted past it.
	// LB_REQUEST_MAX_CACHE_EVENTS, else 100.
	RequestMaxCacheEvents int
	// RequestMaxMail is how many mails (RecordMail) a request, job or command
	// keeps. LB_REQUEST_MAX_MAIL, else 50.
	RequestMaxMail int
	// RequestBatchSize is how many requests go in one batch, from 1 to 500.
	// LB_REQUEST_BATCH_SIZE, else 100.
	RequestBatchSize int

	// Jobs turns on queue job attempts. LB_TRACK_JOBS, else true.
	Jobs bool
	// JobSampleRate is the share of completed first attempts sent. Every
	// other attempt is sent. LB_SAMPLE_RATE, else 1.
	JobSampleRate float64
	// JobBatchSize is how many job attempts go in one batch, from 1 to 1000.
	// LB_BATCH_SIZE, else 50.
	JobBatchSize int

	// Commands turns on commands. LB_TRACK_COMMANDS, else true.
	Commands bool
	// CommandBatchSize is how many commands go in one batch, from 1 to 500.
	// LB_COMMAND_BATCH_SIZE, else 20.
	CommandBatchSize int

	// ScheduledTasks turns on scheduled task runs and skips.
	// LB_TRACK_SCHEDULED_TASKS, else true.
	ScheduledTasks bool
	// ScheduledTaskBatchSize is how many task runs go in one batch, from 1 to
	// 500. LB_SCHEDULED_TASK_BATCH_SIZE, else 20.
	ScheduledTaskBatchSize int

	// Logs turns on log lines from the slog handler. LB_LOGS_ENABLED, else
	// true.
	Logs bool
	// LogsLevel is the lowest level sent. LB_LOGS_LEVEL, else info.
	LogsLevel slog.Level
	// LogBatchSize is how many log lines go in one batch, from 1 to 1000.
	// LB_LOGS_BATCH_SIZE, else 50.
	LogBatchSize int

	// FlushInterval is the longest a record waits for its batch to fill,
	// from one second to an hour. LB_FLUSH_INTERVAL in seconds, else 10.
	FlushInterval time.Duration

	// QueueSize is how many records may wait for the SDK's goroutine. More
	// are dropped. 10,000.
	QueueSize int
}

// CVEScan says when the modules built into the binary are sent.
type CVEScan int

const (
	// CVEScanAuto sends them outside the local environment, and not from a
	// test binary or a program started with go run. The default.
	CVEScanAuto CVEScan = iota
	// CVEScanAlways sends them from any build, in any environment.
	CVEScanAlways
	// CVEScanOff never sends them.
	CVEScanOff
)

func (scan CVEScan) String() string {
	switch scan {
	case CVEScanAlways:
		return "always"
	case CVEScanOff:
		return "off"
	default:
		return "auto"
	}
}

// defaultConfig is the configuration before the environment is read.
func defaultConfig() Config {
	return Config{
		Environment:   "production",
		Environments:  []string{"production"},
		CapturePanics: true,
		QueueSize:     100,
		Timeout:       5 * time.Second,
		CVEScan:       CVEScanAuto,
		Telemetry: TelemetryConfig{
			Enabled:                    true,
			Requests:                   true,
			RequestSampleRate:          0.1,
			RequestExceptionSampleRate: 1,
			RequestMaxQueries:          100,
			RequestMaxOutgoing:         50,
			RequestMaxCacheEvents:      100,
			RequestMaxMail:             50,
			RequestBatchSize:           100,
			Jobs:                       true,
			JobSampleRate:              1,
			JobBatchSize:               50,
			Commands:                   true,
			CommandBatchSize:           20,
			ScheduledTasks:             true,
			ScheduledTaskBatchSize:     20,
			Logs:                       true,
			LogsLevel:                  slog.LevelInfo,
			LogBatchSize:               50,
			FlushInterval:              10 * time.Second,
			QueueSize:                  10_000,
		},
	}
}

// configFromEnv is the default configuration with what the environment says
// over it. A value that cannot be read keeps its default, so a typo never
// stops the application from starting.
func configFromEnv(lookup func(string) (string, bool)) Config {
	config := defaultConfig()

	text := func(name string) (string, bool) {
		value, ok := lookup(name)
		if !ok {
			return "", false
		}
		value = strings.TrimSpace(value)
		// Quotes around a value, as an .env file writes them, are taken off.
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = strings.TrimSpace(value[1 : len(value)-1])
		}
		return value, value != ""
	}
	flag := func(name string, into *bool) {
		if value, ok := text(name); ok {
			if parsed, ok := parseFlag(value); ok {
				*into = parsed
			}
		}
	}
	rate := func(name string, into *float64) {
		if value, ok := text(name); ok {
			if parsed, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
				*into = min(max(parsed, 0), 1)
			}
		}
	}
	count := func(name string, into *int) {
		if value, ok := text(name); ok {
			if parsed, err := strconv.Atoi(value); err == nil && parsed >= 0 {
				*into = parsed
			}
		}
	}

	if value, ok := text("LB_DSN"); ok {
		config.DSN = value
	}
	if value, ok := text("APP_ENV"); ok {
		config.Environment = value
	}
	if value, ok := text("LB_ENVIRONMENTS"); ok {
		config.Environments = splitList(value)
	}
	if value, ok := text("LB_RELEASE"); ok {
		config.Release = value
	}
	flag("LB_CAPTURE_PANICS", &config.CapturePanics)
	if value, ok := text("LB_CVE_ENABLED"); ok {
		if enabled, ok := parseFlag(value); ok {
			config.CVEScan = map[bool]CVEScan{true: CVEScanAlways, false: CVEScanOff}[enabled]
		}
	}
	if value, ok := text("LB_TRACE_PROPAGATION_TARGETS"); ok {
		config.TracePropagationTargets = splitList(value)
	}

	telemetry := &config.Telemetry
	flag("LB_TELEMETRY", &telemetry.Enabled)
	flag("LB_TRACK_REQUESTS", &telemetry.Requests)
	rate("LB_REQUEST_SAMPLE_RATE", &telemetry.RequestSampleRate)
	rate("LB_REQUEST_EXCEPTION_SAMPLE_RATE", &telemetry.RequestExceptionSampleRate)
	count("LB_REQUEST_MAX_QUERIES", &telemetry.RequestMaxQueries)
	count("LB_REQUEST_MAX_OUTGOING", &telemetry.RequestMaxOutgoing)
	count("LB_REQUEST_MAX_CACHE_EVENTS", &telemetry.RequestMaxCacheEvents)
	count("LB_REQUEST_MAX_MAIL", &telemetry.RequestMaxMail)
	count("LB_REQUEST_BATCH_SIZE", &telemetry.RequestBatchSize)
	flag("LB_TRACK_JOBS", &telemetry.Jobs)
	rate("LB_SAMPLE_RATE", &telemetry.JobSampleRate)
	count("LB_BATCH_SIZE", &telemetry.JobBatchSize)
	flag("LB_TRACK_COMMANDS", &telemetry.Commands)
	count("LB_COMMAND_BATCH_SIZE", &telemetry.CommandBatchSize)
	flag("LB_TRACK_SCHEDULED_TASKS", &telemetry.ScheduledTasks)
	count("LB_SCHEDULED_TASK_BATCH_SIZE", &telemetry.ScheduledTaskBatchSize)
	flag("LB_LOGS_ENABLED", &telemetry.Logs)
	if value, ok := text("LB_LOGS_LEVEL"); ok {
		if level, ok := parseLevel(value); ok {
			telemetry.LogsLevel = level
		}
	}
	count("LB_LOGS_BATCH_SIZE", &telemetry.LogBatchSize)
	seconds := int(telemetry.FlushInterval / time.Second)
	count("LB_FLUSH_INTERVAL", &seconds)
	telemetry.FlushInterval = time.Duration(seconds) * time.Second

	return config
}

// normalised is the configuration with every value brought within its range.
// A value set in code is used as it is, apart from this.
func (config Config) normalised() Config {
	config.DSN = strings.TrimSpace(config.DSN)
	if config.Environment == "" {
		config.Environment = "production"
	}
	if config.QueueSize < 1 {
		config.QueueSize = 1
	}
	if config.Timeout <= 0 {
		config.Timeout = 5 * time.Second
	}

	telemetry := &config.Telemetry
	telemetry.RequestSampleRate = clampRate(telemetry.RequestSampleRate)
	telemetry.RequestExceptionSampleRate = clampRate(telemetry.RequestExceptionSampleRate)
	telemetry.JobSampleRate = clampRate(telemetry.JobSampleRate)
	telemetry.RequestMaxQueries = max(telemetry.RequestMaxQueries, 0)
	telemetry.RequestMaxOutgoing = max(telemetry.RequestMaxOutgoing, 0)
	telemetry.RequestMaxCacheEvents = max(telemetry.RequestMaxCacheEvents, 0)
	telemetry.RequestMaxMail = max(telemetry.RequestMaxMail, 0)
	telemetry.RequestBatchSize = min(max(telemetry.RequestBatchSize, 1), 500)
	telemetry.JobBatchSize = min(max(telemetry.JobBatchSize, 1), 1000)
	telemetry.CommandBatchSize = min(max(telemetry.CommandBatchSize, 1), 500)
	telemetry.ScheduledTaskBatchSize = min(max(telemetry.ScheduledTaskBatchSize, 1), 500)
	telemetry.LogBatchSize = min(max(telemetry.LogBatchSize, 1), 1000)
	telemetry.FlushInterval = min(max(telemetry.FlushInterval, time.Second), time.Hour)
	if telemetry.QueueSize < 1 {
		telemetry.QueueSize = 1
	}

	return config
}

// reportsIn reports whether the SDK runs in the configured environment. The
// match is exact: Production is not production.
func (config Config) reportsIn() bool {
	for _, environment := range config.Environments {
		if environment == config.Environment {
			return true
		}
	}
	return false
}

func clampRate(rate float64) float64 {
	if math.IsNaN(rate) {
		return 0
	}
	return min(max(rate, 0), 1)
}

// parseFlag reads a switch the way .env files write one.
func parseFlag(value string) (bool, bool) {
	switch strings.ToLower(strings.Trim(strings.TrimSpace(value), "()")) {
	case "true", "1", "on", "yes":
		return true, true
	case "false", "0", "off", "no":
		return false, true
	}
	return false, false
}

// parseLevel reads a log level by the PHP SDK's name or by slog's. The PHP
// names that slog has no level for are read as the nearest one.
func parseLevel(value string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "trace", "debug":
		return slog.LevelDebug, true
	case "info", "notice":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error", "critical", "alert", "emergency":
		return slog.LevelError, true
	}
	return 0, false
}

func splitList(value string) []string {
	var items []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// hostName is the machine's name, read once when the SDK starts.
func hostName() string {
	for _, name := range []string{"HOSTNAME", "COMPUTERNAME"} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	return "unknown"
}
