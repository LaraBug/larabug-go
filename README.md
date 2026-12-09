<a href="https://www.larabug.com" target="_blank"><img width="150" src="https://raw.githubusercontent.com/LaraBug/larabug-go/main/.github/assets/logo.png" alt="LaraBug"></a>

# LaraBug Go SDK

Official Go SDK for [larabug.com](https://www.larabug.com).

[![Software License](https://img.shields.io/github/license/LaraBug/larabug-go)](https://github.com/LaraBug/larabug-go/blob/main/LICENSE)
[![Go Reference](https://pkg.go.dev/badge/github.com/LaraBug/larabug-go.svg)](https://pkg.go.dev/github.com/LaraBug/larabug-go)
[![Tests](https://img.shields.io/github/checks-status/LaraBug/larabug-go/main?label=tests)](https://github.com/LaraBug/larabug-go/commits/main)

It reports to LaraBug:

- **Errors and panics**, as issues, with the request, job, scheduled task or command they came from, and the errors they wrap.
- **Telemetry**: requests with their queries, outgoing requests, cache calls and mail, queue jobs, commands, scheduled tasks and logs. On by default, as in the PHP SDK.
- **Your dependencies**, from the module list built into every Go binary, so LaraBug can check them for known vulnerabilities. Nothing to set up.

The core needs nothing but the standard library and Go 1.25.

## Quick start

```bash
go get github.com/LaraBug/larabug-go
```

Set the DSN of your LaraBug application in the environment. It is the same DSN the PHP SDK uses:

```ini
LB_DSN=https://login-key:project-key@www.larabug.com/api/log
```

Start it in `main`, and put the middleware around your handler:

```go
func main() {
	if err := larabug.Init(); err != nil {
		log.Print(err)
	}
	defer larabug.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", showOrder)

	log.Fatal(http.ListenAndServe(":8080", larabug.Middleware(mux)))
}
```

Report an error with the request's context, so LaraBug knows the request it came from. Make it with `larabug.Errorf` (or pkg/errors), and the report shows where the error was made rather than where it was reported:

```go
return larabug.Errorf("order %d can't be shipped: %w", id, err)

larabug.Report(r.Context(), err)
```

Then send a test report from where the application runs. The command says whether LaraBug accepted it, or why not:

```bash
go run github.com/LaraBug/larabug-go/cmd/larabug@latest test
```

It reports in `production` only (`APP_ENV`, which is `production` when not set), until you list other environments in `LB_ENVIRONMENTS`.

## Instrumentation

Go has no framework that tells a library what a request, a query or a job is, so each stream is recorded where you hand it over. The core has:

| What | With |
| --- | --- |
| Requests on `net/http` | `larabug.Middleware(handler)` |
| Queries on `database/sql` | `larabug.Open(driver, dsn)` or `larabug.OpenDB(connector, name)` |
| Outgoing requests | `&http.Client{Transport: larabug.Transport(nil)}` |
| Logs from `log/slog` | `slog.New(larabug.NewLogHandler(handler))` |
| Cache calls and mail | `larabug.RecordCache(ctx, call)`, `larabug.RecordMail(ctx, mail)` |
| Jobs, commands, scheduled tasks | `larabug.RunJob`, `larabug.RunCommand`, `larabug.RunTask` |
| Panics in your own goroutines | `defer larabug.Recover()` or `defer larabug.Repanic()` |

And the adapters, each a module of its own so the core stays free of dependencies:

| Library | Module |
| --- | --- |
| [chi](https://github.com/go-chi/chi) | [`github.com/LaraBug/larabug-go/chi`](chi) |
| [gin](https://github.com/gin-gonic/gin) | [`github.com/LaraBug/larabug-go/gin`](gin) |
| [echo](https://github.com/labstack/echo) v5 | [`github.com/LaraBug/larabug-go/echo`](echo) |
| [asynq](https://github.com/hibiken/asynq) | [`github.com/LaraBug/larabug-go/asynq`](asynq) |
| [river](https://github.com/riverqueue/river) | [`github.com/LaraBug/larabug-go/river`](river) |
| [robfig/cron](https://github.com/robfig/cron) | [`github.com/LaraBug/larabug-go/cron`](cron) |
| [cobra](https://github.com/spf13/cobra) | [`github.com/LaraBug/larabug-go/cobra`](cobra) |
| [go-redis](https://github.com/redis/go-redis) | [`github.com/LaraBug/larabug-go/redis`](redis) |

Go has no standard cache or mail library, so beyond go-redis, cache calls and mail are recorded where your application records them. There is no OpenTelemetry span processor; the [telemetry documentation](https://www.larabug.com/docs/go/telemetry#opentelemetry) says why.

## What it costs

Measured on an Apple M1 Max with Go 1.27: a route that runs eleven queries (an N+1 of ten) and makes one outgoing request. The figure is the process's CPU time per request, user and system, which includes the SDK's own goroutines and the posts to LaraBug. Medians of five runs of 20,000 requests, with the database, the called service and LaraBug in memory so only the code is measured:

```bash
go test -run=NONE -bench=Request -count=5
```


| | CPU per request | Added by the SDK | Allocations per request |
| --- | --- | --- | --- |
| Without the SDK | 12.3 µs | the baseline | 132 |
| The SDK, telemetry off (`LB_TELEMETRY=false`) | 14.7 µs | 2.4 µs | 140 |
| Telemetry on, one request in ten (the default) | 15.9 µs | 3.6 µs | 145 |
| Telemetry on, every request sent | 35.0 µs | 22.7 µs | 187 |

At the default sampling the SDK adds about 3.6 µs of CPU to a request. A request that is sent costs about 20 µs more, almost all of it on the SDK's goroutine, turning the record into JSON. On a real server, through the network, the differences measured larger: the [telemetry documentation](https://www.larabug.com/docs/go/telemetry#what-it-costs) has those numbers and why.

## Documentation

Everything else is in the documentation on larabug.com:

- [Installation](https://www.larabug.com/docs/go/installation): reporting errors, the user, panics, fingerprints and what the SDK does to your application.
- [Configuration](https://www.larabug.com/docs/go/configuration): every setting with its default.
- [Telemetry](https://www.larabug.com/docs/go/telemetry): each stream and its adapters, sampling, linking errors to requests and jobs, and what it costs.
- [Dependencies](https://www.larabug.com/docs/go/dependencies): what is sent, when, and sending it from a deploy script.
- [Privacy](https://www.larabug.com/docs/go/privacy): what is masked before anything leaves your application.

The API is documented on [pkg.go.dev](https://pkg.go.dev/github.com/LaraBug/larabug-go), and [`CHANGELOG.md`](CHANGELOG.md) lists what each version does.

## Related

- [LaraBug Laravel SDK](https://github.com/LaraBug/LaraBug). The SDK for PHP and Laravel.
- [LaraBug Rust SDK](https://github.com/LaraBug/larabug-rust). The SDK for Rust and Laravel Rust.
- [LaraBug JavaScript SDK](https://github.com/LaraBug/larabug-js). Frontend error tracking for vanilla JavaScript, React, Vue 3, and Inertia.js.

## Contributing

Please see [CONTRIBUTING](.github/CONTRIBUTING.md) for details.

Tests run on the Forgejo mirror at git.intil.li, not on GitHub Actions. Every push to GitHub syncs the mirror, the workflow in `.forgejo/workflows` runs there, and the result is reported back to the commit on GitHub as a status. To run them locally, in the repository and in each adapter's directory:

```bash
gofmt -l .
go vet ./...
go test -race ./...
```

## Security

If you discover a security problem, please do not open a public issue. Report it to the contact in LaraBug's [security.txt](https://www.larabug.com/.well-known/security.txt) instead.

## License

The LaraBug Go SDK is open source software licensed under the [MIT license](https://opensource.org/licenses/MIT).
