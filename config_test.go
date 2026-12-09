package larabug

import (
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

func lookupIn(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

// The defaults are the PHP SDK's, apart from the request batch size, which is
// the Rust SDK's 100 for a server that runs for days.
func TestTelemetryIsOnByDefaultWithThePHPSDKsDefaults(t *testing.T) {
	config := configFromEnv(lookupIn(nil))
	want := TelemetryConfig{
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
	}
	if !reflect.DeepEqual(config.Telemetry, want) {
		t.Errorf("got %+v", config.Telemetry)
	}
	if config.Environment != "production" || !reflect.DeepEqual(config.Environments, []string{"production"}) {
		t.Errorf("environment: %q %v", config.Environment, config.Environments)
	}
	if !config.CapturePanics || config.QueueSize != 100 || config.Timeout != 5*time.Second || config.CVEScan != CVEScanAuto {
		t.Errorf("errors: %+v", config)
	}
}

func TestReadsEverySettingFromTheEnvironment(t *testing.T) {
	config := configFromEnv(lookupIn(map[string]string{
		"LB_DSN":                           " https://a:b@larabug.test/api/log ",
		"APP_ENV":                          "staging",
		"LB_ENVIRONMENTS":                  "production, staging,,",
		"LB_RELEASE":                       `"1.4.2"`,
		"LB_CAPTURE_PANICS":                "no",
		"LB_CVE_ENABLED":                   "FALSE",
		"LB_TRACE_PROPAGATION_TARGETS":     "api.acme.test,*.acme.test",
		"LB_TELEMETRY":                     "(true)",
		"LB_TRACK_REQUESTS":                "off",
		"LB_REQUEST_SAMPLE_RATE":           "1.5",
		"LB_REQUEST_EXCEPTION_SAMPLE_RATE": "0.5",
		"LB_REQUEST_MAX_QUERIES":           "10",
		"LB_REQUEST_MAX_OUTGOING":          "5",
		"LB_REQUEST_MAX_CACHE_EVENTS":      "6",
		"LB_REQUEST_MAX_MAIL":              "4",
		"LB_REQUEST_BATCH_SIZE":            "9000",
		"LB_TRACK_JOBS":                    "0",
		"LB_SAMPLE_RATE":                   "0.25",
		"LB_BATCH_SIZE":                    "10",
		"LB_TRACK_COMMANDS":                "false",
		"LB_COMMAND_BATCH_SIZE":            "7",
		"LB_TRACK_SCHEDULED_TASKS":         "no",
		"LB_SCHEDULED_TASK_BATCH_SIZE":     "8",
		"LB_LOGS_ENABLED":                  "off",
		"LB_LOGS_LEVEL":                    "critical",
		"LB_LOGS_BATCH_SIZE":               "3",
		"LB_FLUSH_INTERVAL":                "0",
	})).normalised()

	if config.DSN != "https://a:b@larabug.test/api/log" || config.Environment != "staging" || config.Release != "1.4.2" {
		t.Errorf("DSN, environment, release: %q %q %q", config.DSN, config.Environment, config.Release)
	}
	if !reflect.DeepEqual(config.Environments, []string{"production", "staging"}) || !config.reportsIn() {
		t.Errorf("environments: %v", config.Environments)
	}
	if config.CapturePanics || config.CVEScan != CVEScanOff || len(config.TracePropagationTargets) != 2 {
		t.Errorf("panics, scan, targets: %v %v %v", config.CapturePanics, config.CVEScan, config.TracePropagationTargets)
	}
	telemetry := config.Telemetry
	if !telemetry.Enabled || telemetry.Requests || telemetry.Jobs || telemetry.Commands || telemetry.ScheduledTasks || telemetry.Logs {
		t.Errorf("switches: %+v", telemetry)
	}
	if telemetry.RequestSampleRate != 1 || telemetry.RequestExceptionSampleRate != 0.5 || telemetry.JobSampleRate != 0.25 {
		t.Errorf("rates: %+v", telemetry)
	}
	if telemetry.RequestMaxQueries != 10 || telemetry.RequestMaxOutgoing != 5 || telemetry.RequestMaxCacheEvents != 6 || telemetry.RequestMaxMail != 4 || telemetry.RequestBatchSize != 500 || telemetry.JobBatchSize != 10 ||
		telemetry.CommandBatchSize != 7 || telemetry.ScheduledTaskBatchSize != 8 || telemetry.LogBatchSize != 3 {
		t.Errorf("sizes: %+v", telemetry)
	}
	if telemetry.LogsLevel != slog.LevelError || telemetry.FlushInterval != time.Second {
		t.Errorf("level and interval: %v %v", telemetry.LogsLevel, telemetry.FlushInterval)
	}
}

func TestKeepsTheDefaultOfAValueItCannotRead(t *testing.T) {
	config := configFromEnv(lookupIn(map[string]string{
		"LB_TELEMETRY":           "maybe",
		"LB_REQUEST_SAMPLE_RATE": "lots",
		"LB_BATCH_SIZE":          "-4",
		"LB_LOGS_LEVEL":          "loud",
		"LB_CVE_ENABLED":         "",
		"APP_ENV":                "",
	}))
	if !config.Telemetry.Enabled || config.Telemetry.RequestSampleRate != 0.1 || config.Telemetry.JobBatchSize != 50 ||
		config.Telemetry.LogsLevel != slog.LevelInfo || config.CVEScan != CVEScanAuto || config.Environment != "production" {
		t.Errorf("got %+v", config)
	}
}

func TestReadsLogLevelsByEitherName(t *testing.T) {
	cases := map[string]slog.Level{
		"trace": slog.LevelDebug, "debug": slog.LevelDebug, "info": slog.LevelInfo, "notice": slog.LevelInfo,
		"warn": slog.LevelWarn, "WARNING": slog.LevelWarn, "error": slog.LevelError, "critical": slog.LevelError,
		"alert": slog.LevelError, "emergency": slog.LevelError,
	}
	for name, want := range cases {
		if got, ok := parseLevel(name); !ok || got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestStartsNothingWithoutADSNOrOutsideItsEnvironments(t *testing.T) {
	Close()
	t.Cleanup(Close)
	t.Setenv("LB_DSN", "")
	t.Setenv("APP_ENV", "")
	t.Setenv("LB_ENVIRONMENTS", "")

	if err := Init(); err != nil || Enabled() {
		t.Errorf("without a DSN: %v %v", err, Enabled())
	}
	if result := SendTestReport(t.Context()); result.Reason != ReasonNoDSN || result.OK() {
		t.Errorf("test report: %+v", result)
	}

	err := Init(func(config *Config) { config.DSN = "https://secret-login:secret-project@/api/log" })
	if !errors.Is(err, ErrInvalidDSN) || !errors.Is(err, ErrDSNHost) || Enabled() {
		t.Errorf("an invalid DSN: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "secret") {
		t.Errorf("the error quotes the DSN: %v", err)
	}

	err = Init(func(config *Config) {
		config.DSN = "https://a:b@larabug.test/api/log"
		config.Environment = "Production"
	})
	if err != nil || Enabled() {
		t.Errorf("outside the environments: %v %v", err, Enabled())
	}
	result := SendTestReport(t.Context())
	if result.Reason != ReasonEnvironment || result.Environment != "Production" {
		t.Errorf("test report: %+v", result)
	}
	if got := result.String(); got != "LaraBug does not report in the \"Production\" environment.\nIt reports in: production. Add \"Production\" to LB_ENVIRONMENTS to report here too." {
		t.Errorf("explanation: %s", got)
	}
}

func TestStartsOnceUntilClosed(t *testing.T) {
	fake := newFakeLaraBug(t)
	Close()
	t.Cleanup(Close)
	t.Setenv("LB_DSN", fake.dsn())
	t.Setenv("LB_CVE_ENABLED", "false")

	if err := Init(); err != nil || !Enabled() {
		t.Fatalf("Init: %v", err)
	}
	first := current.Load()
	_ = Init(func(config *Config) { config.Release = "other" })
	if current.Load() != first {
		t.Error("a second Init replaced the first")
	}
	Close()
	if Enabled() {
		t.Error("Close did not stop it")
	}
	if err := Init(); err != nil || !Enabled() || current.Load() == first {
		t.Errorf("Init after Close: %v", err)
	}
}
