# Telemetry

Published at https://www.larabug.com/docs/go/telemetry.

The client sends what your application does, the way the Laravel client does for a Laravel application:

* Each request, with its queries, outgoing requests, cache calls and mail.
* Each queue job attempt, and how it ended.
* Each command.
* Each scheduled task run, failure and skip, with its cron expression.
* Your log lines.

They land on the same pages in the panel as a PHP or Rust application's, and the issues read from them open the same way: [What opens an issue](https://www.larabug.com/docs/issues/overview) has them all. [What LaraBug records](https://www.larabug.com/docs/telemetry/overview) describes each kind for every client.

## On by default

Telemetry is on with the Laravel client's defaults: every stream on, one request in ten, and logs from `info`. It runs where error reporting runs, so only in the environments in `LB_ENVIRONMENTS`. To send errors only:

```ini
LB_TELEMETRY=false
```

Go has no framework that tells a library what a request, a query or a job is, so each stream is recorded where you hand it to the client: a middleware, a database driver wrapper, an `http.RoundTripper`, a `log/slog` handler and wrappers for jobs, commands and tasks. What you do not wire in is not recorded.

## Each stream's switch

| Variable | What it turns off |
| --- | --- |
| `LB_TRACK_REQUESTS` | Requests, and the queries, outgoing requests and cache calls inside them. |
| `LB_TRACK_JOBS` | Queue job attempts. |
| `LB_TRACK_COMMANDS` | Commands. |
| `LB_TRACK_SCHEDULED_TASKS` | Scheduled task runs and skips. |
| `LB_LOGS_ENABLED` | Log lines. |

Each defaults to `true`. The sample rates, the caps and the batch sizes are on [Configuration](configuration.md#telemetry).

LaraBug has a switch of its own for each stream, in the application's settings in the panel. A new application accepts every stream. One that somebody switched off answers with a 403, and the client stops sending that stream for an hour.

## Requests

`larabug.Middleware` records each request on any `net/http` router: its method, route, status, duration and response size, and the user you set with `larabug.WithUser`. Put it outermost, so it sees every request:

```go
http.ListenAndServe(":8080", larabug.Middleware(mux))
```

The route is the pattern Go's `ServeMux` matched, without its method (`/orders/{id}`). For another router, an adapter takes the route from the router:

| Router | Module | Add it with |
| --- | --- | --- |
| `net/http` (Go 1.22 patterns) | the core | `larabug.Middleware(mux)` |
| [chi](https://github.com/go-chi/chi) | `github.com/LaraBug/larabug-go/chi` | `r.Use(larabugchi.Middleware)` |
| [gin](https://github.com/gin-gonic/gin) | `github.com/LaraBug/larabug-go/gin` | `engine.Use(larabuggin.Middleware())`, after `gin.Recovery()` |
| [echo](https://github.com/labstack/echo) v5 | `github.com/LaraBug/larabug-go/echo` | `e.Use(larabugecho.Middleware())`, after `middleware.Recover()` |

Each adapter writes the router's parameters as LaraBug stores them: chi's `{id:[0-9]+}`, gin's and echo's `:id` and `*path`, and Go's `{path...}` are all `{id}` and `{path}`. With gin, the request also carries the handler's name. With gin and echo, an error a handler adds or returns that ends in a `5xx` is reported. Any other router works with `larabug.Middleware` and `larabug.SetRoute(r.Context(), pattern)`, or with `larabug.StartRequest`, which the adapters are built on. Echo v4 is in maintenance and has no adapter: `echo.WrapMiddleware(larabug.Middleware)` records its requests without their route.

Requests to `/up`, `/livez`, `/readyz`, `/metrics` and any path that starts with `/health` are never sent.

A panic in a handler is reported and the request answered with a 500; [Panics](installation.md#panics) has how to pass it on to a recoverer of your own instead.

## Queries

Open your database through the client, and every statement run with a request's context is recorded with its duration and its place in the request:

```go
db, err := larabug.Open("pgx", os.Getenv("DATABASE_URL"))

rows, err := db.QueryContext(r.Context(), "select * from orders where customer_id = $1", id)
```

`larabug.Open` takes the driver's name and opens the database as `sql.Open` does, with the driver's name as the query's connection. `larabug.OpenDB(connector, "primary")` does the same for a connector and a name of your own, and `larabug.WrapConnector` and `larabug.WrapDriver` wrap one without opening it. A statement goes with its placeholders. Its arguments are never read, and a value written into the statement itself is replaced with `?`. A list after `IN` and the rows of a multi row `VALUES` collapse, as the Laravel client sends them, so LaraBug's N+1 detector reads Go's queries as it reads PHP's.

A query run without the request's context, such as `db.Query` rather than `db.QueryContext`, belongs to no request and is not recorded. A request keeps its first 100 queries (`LB_REQUEST_MAX_QUERIES`) and counts the rest.

## Outgoing requests

Give your HTTP client the client's transport, and every request made with a request's, job's or command's context is recorded with its host, its templated URL, its status and its duration, or why it got no answer (`timeout`, `dns`, `tls`, `connection_refused`):

```go
client := &http.Client{Transport: larabug.Transport(nil)}
```

`larabug.Transport(base)` wraps a transport of your own; `nil` is `http.DefaultTransport`. To hosts in `LB_TRACE_PROPAGATION_TARGETS` it also sends a `traceparent` header, so a LaraBug application there links its request to this one.

## Logs

`larabug.NewLogHandler` is a `log/slog` handler that sends log lines from `LB_LOGS_LEVEL` up and passes every record on to the handler you give it:

```go
logger := slog.New(larabug.NewLogHandler(slog.NewJSONHandler(os.Stderr, nil)))
slog.SetDefault(logger)

logger.InfoContext(ctx, "order shipped", "order", order.ID)
```

A line logged with a request's, job's or command's context carries its trace id, and LaraBug shows it with that work. Its attributes go along as the line's context, groups as nested objects, with secrets masked. Its channel is the Go package it was logged from, `github.com/acme/shop/orders`. A line logged with `log` rather than `log/slog` is not sent, unless `slog.SetDefault` routes it through the handler, which it does for the standard `log` package.

## Cache and mail

Go has no standard cache or mail library for the client to hook into, so your application, or an adapter, records them. A cache call goes into the request its context belongs to; a mail into the request, the job or the command:

```go
larabug.RecordCache(ctx, larabug.CacheCall{Operation: larabug.CacheHit, Key: "user:8213:profile", Store: "redis"})

larabug.RecordMail(ctx, larabug.Mail{
	Mailable: "OrderShipped",
	Subject:  "Your order has shipped",
	To:       []string{customer.Email},
	Duration: time.Since(started),
	Failed:   err != nil,
})
```

The operations are the Laravel client's: `CacheHit`, `CacheMiss`, `CacheWrite` (with the lifetime in `TTL`) and `CacheForget`. A cache key goes to LaraBug as a template, with its ids, hashes, UUIDs, email addresses and dates replaced: `user:8213:profile` is `user:{int}:profile`. A mail goes with its mailable, its subject (masked as a log message is), how many recipients it had in to, cc and bcc, and their domains, never their addresses.

A request counts its hits, misses and mail, and keeps the cache calls themselves, up to 100 (`LB_REQUEST_MAX_CACHE_EVENTS`), when it is sampled. Up to 50 mails (`LB_REQUEST_MAX_MAIL`) are kept per request, job or command.

For [go-redis](https://github.com/redis/go-redis), the adapter records the commands a cache uses (reads as hits and misses, writes, deletes) for you:

```go
rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
rdb.AddHook(larabugredis.NewHook()) // github.com/LaraBug/larabug-go/redis
```

## Jobs

`larabug.RunJob` runs one attempt of a job and records it, `completed`, `released` (it will run again) or `failed`:

```go
err := larabug.RunJob(ctx, larabug.Job{
	Name:          "email:send",
	ID:            id,
	Queue:         "mail",
	Attempt:       attempt,
	MaxTries:      5,
	ParentTraceID: parentTraceID,
}, func(ctx context.Context) error {
	return sendEmail(ctx, payload)
})
```

An error the attempt returns is reported, linked to the attempt. A job that puts itself back on purpose returns `larabug.Release(delay)`: the attempt is recorded as `released` (or `failed` on its last attempt) and nothing is reported.

```go
if !stock.Available(ctx, item) {
	return larabug.Release(time.Minute)
}
```

Where the job is queued, `larabug.JobQueued(ctx)` gives the id to put in the job as its `ParentTraceID`, and counts the job on the request that queued it. The adapters do both ends for you:

| Queue | Module | What it does |
| --- | --- | --- |
| [asynq](https://github.com/hibiken/asynq) | `github.com/LaraBug/larabug-go/asynq` | `mux.Use(larabugasynq.Middleware())` records each task; `larabugasynq.NewTask(ctx, ...)` carries the parent in the task's headers. |
| [river](https://github.com/riverqueue/river) | `github.com/LaraBug/larabug-go/river` | `larabugriver.New()` in `river.Config.Middleware` records each job and carries the parent in its metadata. A snooze is `released` and not an issue, and `larabug.Release(delay)` snoozes the job for the delay. Needs Go 1.26, as river does. |

asynq has no way to put a task back without using an attempt up, so there a released task is retried as asynq retries any error.

A completed first attempt is sampled at `LB_SAMPLE_RATE`; a retry, a release and a failure are always sent.

## Commands

`larabug.RunCommand` runs a command and records its name, arguments, duration and exit code: 0 when it returns nil, the error's `ExitCode()` when it has one, and 1 otherwise. The [cobra](https://github.com/spf13/cobra) adapter wraps every command of a tree:

```go
root := &cobra.Command{Use: "shop"}
root.AddCommand(pruneCommand)
larabugcobra.Wrap(root)
```

A command is named by its path without the program's name (`orders prune`), and sends the arguments and the flags that were set, with secret values masked. `help`, `completion` and the client's own `larabug:` commands are never sent.

## Scheduled tasks

`larabug.RunTask` runs a scheduled task and records the run, `ran` or `failed`, with its cron expression, which LaraBug reads to notice a run that did not happen. `larabug.SkipTask` records a run that was due and did not happen. The [robfig/cron](https://github.com/robfig/cron) adapter registers a task and records it:

```go
c := cron.New()
larabugcron.Add(c, "*/5 * * * *", "prune-carts", pruneCarts)
larabugcron.Add(c, "@hourly", "send-digests", sendDigests, larabugcron.WithoutOverlapping())
c.Start()
```

`WithoutOverlapping` skips a run while the last one still runs, and records the skip. A panic in a task is reported, and does not end the scheduler.

## Sampling

A request is sampled when it starts, so one that is not sampled keeps only its counts. A request that ends in a `5xx` is sent anyway at `LB_REQUEST_EXCEPTION_SAMPLE_RATE`, which is every one by default, with its route, status, duration and counts, but without the queries and outgoing requests it did not keep, and without its headers, address, user agent, query parameter names and user. Each record says the rate it was sampled at, so the counts in the panel stay right.

A job attempt is only sampled when it is a first attempt that completed, by its id, so every process makes the same decision for one job. Commands, scheduled tasks and logs are not sampled.

## Linking requests, jobs and errors

Every request, job attempt, command and scheduled task run has a trace id of its own, written as the Laravel client writes it: 32 hex characters, grouped 8, 4, 4, 4 and 12. An error reported with its context carries that id, so LaraBug links the error to the request or job it happened in, and so does a log line.

A job carries the id of the request or job that queued it as its parent, through `JobQueued` and the adapters. A command or a task run from inside other work has that work as its parent. A request that arrives with a W3C `traceparent` header, from another LaraBug application or any traced service, has that trace as its parent, and the outgoing transport sends one to the hosts you list, so the two applications' requests link up in LaraBug.

## OpenTelemetry

The Rust client reads its framework's OpenTelemetry spans, because Laravel Rust describes its work as spans and offers no other hook. Go is the other way round: `net/http`, `database/sql` and `log/slog` are hooks every Go library shares, and the client uses them directly. It has no OpenTelemetry span processor, for three reasons:

1. **Sampling.** A span processor only sees the spans the application's own sampler keeps. An application that keeps one trace in a hundred for its tracing tool would send LaraBug one `5xx` in a hundred, where LaraBug keeps every one.
2. **Conventions.** Go's OpenTelemetry instrumentations name the same fields differently from one version to the next (`http.method` became `http.request.method`, `db.statement` became `db.query.text`), and some send a statement with its values in it. Each would need its own mapping, kept up with every release.
3. **It is not needed.** An application already instrumented with OpenTelemetry adds the client's middleware, transport and driver wrapper beside its own, and both see the same requests. A `traceparent` from a traced service is the request's parent in LaraBug.

If your application sends traces to a tool of its own, it keeps doing so; the client does not touch OpenTelemetry's global state.

## What Go does not tell the client

What the Laravel client sends and the Go client cannot know, so sends empty:

1. **Requests.** No route name or domain, and no handler name except with gin. No phase timings (bootstrap, middleware, render) and no memory: Go has no per request memory to measure. The request size comes from `Content-Length`; the response size is what the handler wrote.
2. **Cache and mail.** Go has no standard cache or mail library for a client to hook into, so only what your application records with `RecordCache` and `RecordMail`, or the go-redis adapter records, is sent. LaraBug's cache and mail pages show that and nothing else.
3. **Jobs.** No payload, tags or memory, and not the time the job was queued, so its `created_at` is when the attempt ended. The maximum tries and the timeout are sent when the queue says them: asynq says both, river only the tries. A job's failure goes to LaraBug as an error report, linked by trace id, rather than inside the job's record.
4. **Commands.** No memory.
5. **Queues.** Their depth is not sent, so the queue backlog detector stays quiet for a Go application.

So three kinds of issue never open for a Go application: high memory, missing indexes (the client sends no query plans) and queue backlogs.

## When LaraBug says no

The client listens to LaraBug's answers the way the Laravel client does.

1. **Over the plan's allowance (402).** Nothing is sent or kept for as long as LaraBug says, five minutes when it does not say, an hour at most.
2. **Too many requests (429).** The batch waits and goes again once the time LaraBug asks for is over, 30 seconds when it does not say, a minute at most. Records keep being collected.
3. **A stream switched off for the application (403).** That stream, with what was waiting in it, is dropped for an hour. The others carry on.
4. **No answer, or a server error.** The batch waits and goes again, after 5 seconds, then twice as long after each failure in a row, up to five minutes. A server error that says how long to wait is believed up to ten minutes. An accepted post that took two seconds or more makes the next one wait 30 seconds.
5. **Any other refusal.** The batch is dropped.

Records wait in one queue of 10,000 on their way to the client's goroutine, and are dropped when it is full. While posts wait, each stream keeps ten batches at most and drops its oldest records beyond that. Error reports have a goroutine and a queue of their own, so a refusal of telemetry never holds them up.

## What it costs

On LaraBug, every request, job attempt, command, task run and log line counts towards your monthly telemetry allowance, which is apart from the issues allowance: an account over its telemetry allowance has telemetry paused while its errors keep arriving. [How LaraBug works](https://www.larabug.com/docs/general/how-larabug-works#events) has the two allowances, and sampling is the lever.

In your application, it was measured on an Apple M1 Max with Go 1.27, twice, with a route that runs eleven queries (an N+1 of ten) and makes one outgoing request. Each figure is the process's CPU time per request, user and system, which includes the client's own goroutines and its posts to LaraBug.

First the client's own work, with this in the client's repository, where the database driver, the called service and LaraBug are in memory, so only code is measured. Medians of five runs of 20,000 requests:

```bash
go test -run=NONE -bench=Request -count=5
```


| | CPU per request | Added by the SDK | Allocations per request |
| --- | --- | --- | --- |
| Without the SDK | 12.3 µs | the baseline | 132 |
| The SDK, telemetry off (`LB_TELEMETRY=false`) | 14.7 µs | 2.4 µs | 140 |
| Telemetry on, one request in ten (the default) | 15.9 µs | 3.6 µs | 145 |
| Telemetry on, every request sent | 35.0 µs | 22.7 µs | 187 |

The serving goroutine itself spends 1.6 µs more on a request with telemetry off, 2.6 µs at the default sampling, and 5 µs when every request is sent. The rest of a sent request's cost is on the client's goroutine, which turns the record into JSON and posts the batch.

Then a real server, with `go run ./internal/bench` in the client's repository: the application in a process of its own, serving over the network 20,000 times at a concurrency of 8, with LaraBug and the called service in a second process and the load coming from a third. Medians of five rounds:

| | CPU per request | Rounds ranged from | Added | Heap in use after the run |
| --- | --- | --- | --- | --- |
| Without the SDK | 152 µs | 146 to 162 µs | the baseline | 2.7 MB |
| The SDK, telemetry off (`LB_TELEMETRY=false`) | 158 µs | 149 to 161 µs | 6 µs | 2.8 MB |
| Telemetry on, one request in ten (the default) | 209 µs | 206 to 218 µs | 57 µs | 3.3 MB |
| Telemetry on, every request sent | 320 µs | 293 to 326 µs | 167 µs | 3.5 MB |

These differences are larger than the client's own work. A CPU profile of the run at the default sampling puts the client's goroutine at under one percent of the process's time, and the extra time in the server reading its connections: through the loopback network, a request that takes a few microseconds longer changes how often the server's reads find nothing waiting and have to wait again. On another machine or operating system it will differ, so take the second table as the upper end, and measure your own application with telemetry on and off.

At rest, telemetry adds about 0.6 MB of memory, and a request that is not sampled keeps only its counts, so memory does not grow with traffic: records wait in a queue of at most 10,000.
