# Configuration

Published at https://www.larabug.com/docs/go/configuration.

There is no config file. `Init` reads everything from the process environment, with the variable names the other LaraBug clients use, and the defaults are what most applications want. Nothing loads `.env` for you: load it before `Init` if you keep one. Each setting is also a field of `larabug.Config`, to change in code.

## Error reporting

| Variable | `Config` field | Default | What it does |
| --- | --- | --- | --- |
| `LB_DSN` | `DSN` | none | Where to report. Nothing is reported, and nothing is sent, without it. |
| `APP_ENV` | `Environment` | `production` | The environment the application runs in, sent with every report and record. |
| `LB_ENVIRONMENTS` | `Environments` | `production` | The environments the client runs in, comma separated. Outside them it starts nothing: no reports, no telemetry, no dependencies. |
| `LB_RELEASE` | `Release` | none | Your application's version, such as a tag or a commit hash, sent with each report and each telemetry record. |
| `LB_CAPTURE_PANICS` | `CapturePanics` | `true` | Whether the middleware, the adapters and the wrappers report the panics they pass on. See [panics](installation.md#panics). |
| `LB_CVE_ENABLED` | `CVEScan` | outside `local` | Whether your modules are sent: `true` from any build, `false` never. See [Dependencies](dependencies.md). |
| `LB_TRACE_PROPAGATION_TARGETS` | `TracePropagationTargets` | none | The hosts the outgoing request transport sends a `traceparent` header to, comma separated. `*.example.com` matches every host under `example.com`. |
| none | `Host` | the machine's host name | Sent with each report and record. |
| none | `QueueSize` | `100` | How many error reports may wait to be sent. One more is dropped. |
| none | `Timeout` | five seconds | How long one post to LaraBug may take. |
| none | `Ignore` | none | The errors that are never reported: `larabug.ErrorIs(err)`, `larabug.ErrorAs[T]()` or any `func(error) bool`. See [keeping an error out](installation.md#keeping-an-error-out). |
| none | `RepanicInMiddleware` | `false` | Whether `Middleware` passes a panic on to a recoverer of your own once it is reported, rather than answer 500 itself. See [panics](installation.md#panics). |
| none | `Fingerprint` | none | A function that gives an error a fingerprint. See [how errors become issues](installation.md#how-errors-become-issues). |
| none | `HTTPClient` | the client's own | The `http.Client` every post goes through, for a self hosted LaraBug behind a certificate of your own authority. Redirects are never followed. |

`LB_ENVIRONMENTS` is matched exactly against `APP_ENV`. `Production` is not `production`.

## Telemetry

Every stream is on by default and has a switch of its own. The names are the Laravel client's where it has one. [Telemetry](telemetry.md) says what each stream carries.

| Variable | `Config.Telemetry` field | Default | What it does |
| --- | --- | --- | --- |
| `LB_TELEMETRY` | `Enabled` | `true` | Whether telemetry is sent at all. `false` sends errors only. |
| `LB_TRACK_REQUESTS` | `Requests` | `true` | Requests, with their queries and outgoing requests. |
| `LB_REQUEST_SAMPLE_RATE` | `RequestSampleRate` | `0.1` | The share of requests sent, from 0 to 1. |
| `LB_REQUEST_EXCEPTION_SAMPLE_RATE` | `RequestExceptionSampleRate` | `1.0` | The share of the other requests that are sent anyway when they end in a `5xx`. |
| `LB_REQUEST_MAX_QUERIES` | `RequestMaxQueries` | `100` | How many queries a request keeps. The count goes on past it. |
| `LB_REQUEST_MAX_OUTGOING` | `RequestMaxOutgoing` | `50` | How many outgoing requests a request keeps. |
| `LB_REQUEST_MAX_CACHE_EVENTS` | `RequestMaxCacheEvents` | `100` | How many cache calls a request keeps. Its hits and misses are counted past it. |
| `LB_REQUEST_MAX_MAIL` | `RequestMaxMail` | `50` | How many mails a request, a job or a command keeps. |
| `LB_REQUEST_BATCH_SIZE` | `RequestBatchSize` | `100` | Requests per batch, from 1 to 500. |
| `LB_TRACK_JOBS` | `Jobs` | `true` | Queue job attempts. |
| `LB_SAMPLE_RATE` | `JobSampleRate` | `1.0` | The share of completed first attempts sent. Every other attempt is sent. |
| `LB_BATCH_SIZE` | `JobBatchSize` | `50` | Job attempts per batch, from 1 to 1,000. |
| `LB_TRACK_COMMANDS` | `Commands` | `true` | Commands. |
| `LB_COMMAND_BATCH_SIZE` | `CommandBatchSize` | `20` | Commands per batch, from 1 to 500. |
| `LB_TRACK_SCHEDULED_TASKS` | `ScheduledTasks` | `true` | Scheduled task runs and skips. |
| `LB_SCHEDULED_TASK_BATCH_SIZE` | `ScheduledTaskBatchSize` | `20` | Task runs per batch, from 1 to 500. |
| `LB_LOGS_ENABLED` | `Logs` | `true` | Log lines. |
| `LB_LOGS_LEVEL` | `LogsLevel` | `info` | The lowest level sent. |
| `LB_LOGS_BATCH_SIZE` | `LogBatchSize` | `50` | Log lines per batch, from 1 to 1,000. |
| `LB_FLUSH_INTERVAL` | `FlushInterval` | `10` | The longest a record waits for its batch to fill, in whole seconds, from 1 to 3,600. |
| none | `QueueSize` | `10000` | How many records may wait for the client's goroutine. More are dropped. |

`LB_LOGS_LEVEL` takes `debug`, `info`, `warning` and `error`, the levels of `log/slog`, and `warn` and `trace` too. The Laravel client's other names are read as the nearest of those: `notice` as `info`, and `critical`, `alert` and `emergency` as `error`.

Two defaults differ from the Laravel client on purpose, as they do in the Rust client: requests go in batches of 100 rather than 20, and a batch waits at most 10 seconds rather than 30, because a Go server runs for days and every post costs LaraBug the same.

Go has no standard cache or mail library, so cache calls and mail are only recorded when your application or an adapter records them. [Telemetry](telemetry.md#cache-and-mail) has how.

## How values are read

Quotes around a value are taken off, and an empty value counts as not set. A switch takes `true`, `1`, `on` or `yes`, and `false`, `0`, `off` or `no`, in any case. A value the client cannot read keeps its default, so a typo never stops your application from starting. A rate outside 0 to 1 is brought back to the nearest end, and a batch size or an interval outside its range to the nearest end of the range.

An invalid `LB_DSN` is the one setting `Init` complains about: it returns an error that wraps `larabug.ErrInvalidDSN`, which never quotes the DSN and its keys, and starts nothing.

## Changing settings in code

Each function passed to `Init` gets the configuration as the environment made it, and can change it before anything starts:

```go
err := larabug.Init(func(config *larabug.Config) {
	config.Release = version
	config.Telemetry.RequestSampleRate = 0.25
	config.Telemetry.LogsLevel = slog.LevelWarn
})
```

A value set here is used as it is, except that a rate, a batch size and the interval are still kept within their range.

`Init` starts the client once. A second call changes nothing until `Close`, after which `Init` may start it again.
