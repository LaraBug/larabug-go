# Changelog

## 0.1.0 (unreleased)

The first version: errors and panics, telemetry, and the modules built into the binary for CVE scanning, as the Rust SDK 0.2 has them.

1. `larabug.Init()` reads the same `LB_` variables as the other SDKs (`LB_DSN`, `APP_ENV`, `LB_ENVIRONMENTS`, `LB_RELEASE`, `LB_TELEMETRY`, the stream switches, the sample rates, `LB_LOGS_LEVEL`, `LB_FLUSH_INTERVAL`, `LB_CVE_ENABLED`), and each function passed to it may change the configuration before anything starts. Without a DSN, or outside `LB_ENVIRONMENTS`, it starts nothing. `larabug.Close()` waits up to five seconds for the error reports and the telemetry still queued, posted at the same time.
2. `larabug.Report(ctx, err)` sends an error with the errors it wraps, placed where the error was made when it carries a stack (`larabug.Errorf`, `larabug.WithStack`, pkg/errors, go-errors), else where it was reported. `Config.Ignore` keeps errors out by value (`ErrorIs`), by type (`ErrorAs`) or by a function. Its class is its type as `%T` prints it, looking past the standard wrappers (`fmt.Errorf` with `%w`, `errors.Join`). The context carries the request, job, command or task it happened in, the user (`larabug.WithUser`) and values (`larabug.WithValue`).
3. Panics: `defer larabug.Recover()` reports a panic and stops it, `defer larabug.Repanic()` reports it, waits up to two seconds, and panics again. The middleware reports a handler's panic and answers 500 (or passes it on, with `Config.RepanicInMiddleware`); the adapters and the wrappers report the panics they pass on. A report has the stack of where the panic happened.
4. Grouping as the PHP SDK 4.2 sends it: an error's SQLSTATE (`SQLState()`, as pgx and lib/pq have it) or `LaraBugCode()` as its `code`, and a `fingerprint` from `larabug.WithFingerprint`, a `LaraBugFingerprint()` method, or `Config.Fingerprint`.
5. Reports are queued (100) and sent by a goroutine of the SDK's own with a five second timeout, dropped when the queue is full. The same error is sent at most once a minute. A 402 or a 429 stops error reports for as long as `Retry-After` says.
6. Telemetry, on by default as in the PHP SDK, in the batches it sends: requests through `larabug.Middleware` (or `StartRequest` for other routers), with their queries through a `database/sql` wrapper and their outgoing requests through `larabug.Transport`; log lines through a `log/slog` handler; cache calls and mail through `RecordCache` and `RecordMail`; jobs, commands and scheduled tasks through `RunJob`, `RunCommand`, `RunTask` and `SkipTask`, and a job that puts itself back with `larabug.Release`. Each stream has its own switch. Requests are sampled at 0.1 and every `5xx` is kept; completed first attempts of jobs at 1.0.
7. Telemetry batches are sized and timed by the settings, from a bounded queue (10,000) on a goroutine of their own. 402 holds everything, 429 and server errors wait and send again with a growing back off, 403 stops the refused stream for an hour.
8. Errors, log lines, queries and outgoing requests carry the trace id of the request, job, command or task they belong to, written as the PHP SDK writes it. A job carries the id of what queued it (`larabug.JobQueued`), and a request the trace of an incoming `traceparent`. `LB_TRACE_PROPAGATION_TARGETS` names the hosts an outgoing request sends one to.
9. Secrets are masked as the Rust SDK masks them, in error reports and every telemetry stream. Query arguments are never read, and literals in a statement are replaced with `?`.
10. The modules built into the binary, read with `runtime/debug.ReadBuildInfo`, are sent as `go.modules` in a `cve_scan`, once at start and once a day, outside the `local` environment and not from a test binary or `go run`. `larabug.ScanNow` and `larabug.ScanBinary` send them on demand.
11. The `larabug` command: `larabug test` sends a test report and says whether LaraBug accepted it and why not, `larabug scan <binary>` sends a binary's modules. `larabug.SendTestReport` does the first from inside an application.
12. Adapters, each a module of its own so the core needs only the standard library: chi, gin, echo v5, asynq, river, robfig/cron, cobra and go-redis.

Known limits:

1. Go has no hook for a panic nobody recovers. A goroutine without `Recover` or `Repanic` (or the middleware, an adapter or a wrapper) ends the program without a report.
2. A Go error made with the standard library alone has no stack of where it was made, so its report has the stack of where it was reported, unless it was made with `larabug.Errorf` or an error library that keeps one.
3. Go has no standard cache or mail library, so only what the application records, or the go-redis adapter, is sent. A request has no phase timings and no memory, and queue depth is not sent.
4. A report that could not be delivered is not sent again.
5. The river adapter needs Go 1.26, as river does. Echo v4 has no adapter.
6. Sending the modules needs a LaraBug that takes `go_modules` in a `cve_scan`. An older one answers 422, which the SDK takes as its answer for the day.
