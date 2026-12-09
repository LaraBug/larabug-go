# The exported API

The package is `github.com/LaraBug/larabug-go`, imported as `larabug`. This page lists everything it exports, so an application (and the suite that tests the SDK) can be written against it before the documentation is finished. Once a name is here it stays, with the same meaning. The adapters are separate modules in this repository, listed at the end.

## Starting and stopping

```go
func Init(configure ...func(*Config)) error
func Close()
func Flush(timeout time.Duration) bool
func Enabled() bool
const Version = "0.1.0"
var ErrInvalidDSN error
```

`Init` reads the configuration from the environment (`LB_DSN`, `APP_ENV`, `LB_ENVIRONMENTS`, `LB_RELEASE`, `LB_TELEMETRY` and the rest), lets each function change it, and starts the SDK. Without a DSN, or outside `LB_ENVIRONMENTS`, it starts nothing and returns nil. An invalid DSN returns an error wrapping `ErrInvalidDSN`. `Close` waits up to five seconds for what is queued and stops the SDK; `Init` may start it again. `Flush` waits for the queues without stopping anything.

```go
type Config struct {
	DSN                     string
	Environment             string
	Environments            []string
	Release                 string
	Host                    string
	CapturePanics           bool
	QueueSize               int
	Timeout                 time.Duration
	CVEScan                 CVEScan
	TracePropagationTargets []string
	Fingerprint             func(err error) string
	HTTPClient              *http.Client
	Telemetry               TelemetryConfig
}

type TelemetryConfig struct {
	Enabled                    bool
	Requests                   bool
	RequestSampleRate          float64
	RequestExceptionSampleRate float64
	RequestMaxQueries          int
	RequestMaxOutgoing         int
	RequestBatchSize           int
	Jobs                       bool
	JobSampleRate              float64
	JobBatchSize               int
	Commands                   bool
	CommandBatchSize           int
	ScheduledTasks             bool
	ScheduledTaskBatchSize     int
	Logs                       bool
	LogsLevel                  slog.Level
	LogBatchSize               int
	FlushInterval              time.Duration
	QueueSize                  int
}

type CVEScan int
const (
	CVEScanAuto CVEScan = iota
	CVEScanAlways
	CVEScanOff
)
```

## Errors and panics

```go
func Report(ctx context.Context, err error)
func Recover()
func RecoverContext(ctx context.Context)
func Repanic()
func RepanicContext(ctx context.Context)
func WithFingerprint(err error, fingerprint string) error
```

`Report` queues an error with its wrapped causes and the stack of its caller. `Recover` and `RecoverContext` are deferred; they report a panic and stop it. `Repanic` and `RepanicContext` report it, wait up to two seconds for the report, and panic again with the same value.

An error can also carry these methods, anywhere down its chain:

```go
LaraBugFingerprint() string // its fingerprint
LaraBugCode() string        // its code
SQLState() string           // its code, as pgx and lib/pq errors have it
```

## Context

```go
type User map[string]any
func WithUser(ctx context.Context, user User) context.Context
func WithValue(ctx context.Context, key string, value any) context.Context
func TraceID(ctx context.Context) string
```

`WithUser` sets who an error happened to; its `"id"` is also the request's user. `WithValue` adds a value to the error reports made with the context, masked when its name looks like a secret. `TraceID` is the id of the request, job, command or task the context belongs to, to hand to a job it queues.

## Telemetry

```go
func Middleware(next http.Handler) http.Handler
func SetRoute(ctx context.Context, pattern string)

func StartRequest(r *http.Request) (*http.Request, *RequestRecording)
func (*RequestRecording) SetRoute(pattern string)
func (*RequestRecording) SetRouteAction(name string)
func (*RequestRecording) Finish(status int, responseSize int64)
func (*RequestRecording) Panicked(value any)

func Transport(base http.RoundTripper) http.RoundTripper

func Open(driverName, dataSourceName string) (*sql.DB, error)
func OpenDB(connector driver.Connector, connection string) *sql.DB
func WrapConnector(connector driver.Connector, connection string) driver.Connector
func WrapDriver(d driver.Driver, connection string) driver.Driver

func NewLogHandler(next slog.Handler) slog.Handler

type Job struct {
	Name          string
	ID            string
	Connection    string
	Queue         string
	Attempt       int
	MaxTries      int
	Timeout       time.Duration
	ParentTraceID string
	Retries       func(err error) bool
	Report        func(err error) bool
}
func RunJob(ctx context.Context, job Job, run func(ctx context.Context) error) error

type Command struct {
	Name      string
	Arguments string
}
func RunCommand(ctx context.Context, command Command, run func(ctx context.Context) error) error

func JobQueued(ctx context.Context) string

type Task struct {
	Name               string
	Expression         string
	WithoutOverlapping bool
}
func RunTask(ctx context.Context, task Task, run func(ctx context.Context) error) error
func SkipTask(ctx context.Context, task Task)

type JobStatus string  // JobCompleted, JobReleased, JobFailed
type TaskStatus string // TaskRan, TaskFailed, TaskSkipped
```

`Middleware` records requests on any `net/http` router, and takes the route from `Request.Pattern` (Go 1.22's mux) or from `SetRoute`. `StartRequest` is the same recording for a router that is not `net/http`, which the adapters use. `Transport` records outgoing requests. `Open`, `OpenDB`, `WrapConnector` and `WrapDriver` record queries. `NewLogHandler` sends log lines and passes them on to `next`. `JobQueued` counts a job queued from a request and returns the id to give the job as its `ParentTraceID`. `RunJob`, `RunCommand` and `RunTask` run a function as a job attempt, a command or a scheduled task run, and record how it ended.

## Dependencies

```go
func ScanNow(ctx context.Context) ScanResult
func ScanBinary(ctx context.Context, path string) (ScanResult, error)

type ScanResult struct {
	Outcome ScanOutcome
	Status  int
	Reason  string
	Message string
	Modules int
}
func (ScanResult) OK() bool
func (ScanResult) String() string

type ScanOutcome int // ScanNotRunning, ScanNothingToSend, ScanNotSent, ScanQueued, ScanUnchanged, ScanSkipped, ScanAccepted, ScanRefused, ScanNoAnswer
```

## Checking the setup

```go
func SendTestReport(ctx context.Context) TestResult

type TestResult struct {
	Outcome      TestOutcome
	Status       int
	Reason       NotRunningReason
	Environment  string
	Environments []string
}
func (TestResult) OK() bool
func (TestResult) String() string

type TestOutcome int      // TestNotRunning, TestAccepted, TestRefused, TestNoAnswer, TestNotSent
type NotRunningReason int // ReasonRunning, ReasonNotStarted, ReasonNoDSN, ReasonInvalidDSN, ReasonEnvironment
```

## The DSN

```go
type DSN struct {
	LoginKey   string
	ProjectKey string
	Endpoint   string
}
func ParseDSN(value string) (DSN, error)
var ErrDSNEmpty, ErrDSNInvalid, ErrDSNScheme, ErrDSNHost, ErrDSNLoginKey, ErrDSNProjectKey error
```

## Adapters

Each is a module of its own, so the core needs nothing but the standard library.

```go
// github.com/LaraBug/larabug-go/chi
func Middleware(next http.Handler) http.Handler

// github.com/LaraBug/larabug-go/gin
func Middleware() gin.HandlerFunc

// github.com/LaraBug/larabug-go/echo (echo v5)
func Middleware() echo.MiddlewareFunc

// github.com/LaraBug/larabug-go/asynq
const ParentHeader = "larabug_parent_trace_id"
func Middleware() asynq.MiddlewareFunc
func NewTask(ctx context.Context, typename string, payload []byte, opts ...asynq.Option) *asynq.Task
func NewTaskWithHeaders(ctx context.Context, typename string, payload []byte, headers map[string]string, opts ...asynq.Option) *asynq.Task

// github.com/LaraBug/larabug-go/river (Go 1.26, as river needs)
const MetadataKey = "larabug_parent_trace_id"
type Middleware struct{ river.MiddlewareDefaults }
func New() *Middleware
func (*Middleware) InsertMany(ctx context.Context, params []*rivertype.JobInsertParams, doInner func(context.Context) ([]*rivertype.JobInsertResult, error)) ([]*rivertype.JobInsertResult, error)
func (*Middleware) Work(ctx context.Context, job *rivertype.JobRow, doInner func(context.Context) error) error

// github.com/LaraBug/larabug-go/cron (robfig/cron v3)
type Option func(*options)
func WithoutOverlapping() Option
func Add(c *cron.Cron, spec, name string, run func(ctx context.Context) error, opts ...Option) (cron.EntryID, error)
func Job(spec, name string, run func(ctx context.Context) error, opts ...Option) cron.Job

// github.com/LaraBug/larabug-go/cobra
func Wrap(root *cobra.Command)
```

The command, in the core module:

```bash
go run github.com/LaraBug/larabug-go/cmd/larabug@latest test
go run github.com/LaraBug/larabug-go/cmd/larabug@latest scan ./bin/server
```

Everything on this page is built and tested. A name here may gain a field or an option; it will not lose one.
