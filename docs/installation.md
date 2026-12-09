# Installing the Go client

Published at https://www.larabug.com/docs/go/installation.

`github.com/LaraBug/larabug-go` is the LaraBug module for Go. It reports errors and panics as issues, sends telemetry (requests with their queries and outgoing requests, queue jobs, commands, scheduled tasks and logs), and sends the modules built into your binary to be checked for known vulnerabilities. It needs Go 1.25 or newer, and nothing but the standard library: the adapters for routers, queues and command line libraries are modules of their own.

## Add the module

```bash
go get github.com/LaraBug/larabug-go
```

## Start it in main

```go
package main

import (
	"log"
	"net/http"

	"github.com/LaraBug/larabug-go"
)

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

`Init` reads its settings from the environment. `Close` waits up to five seconds for what is still queued, so a program that ends gets its reports out. `Middleware` records each request, and gives errors reported inside it the request they came from. With chi, gin or echo, use their adapter instead: [Telemetry](telemetry.md#requests) lists them.

## Add your DSN

```ini
LB_DSN=https://login-key:project-key@www.larabug.com/api/log
```

It is the same DSN a Laravel application uses, on the application's page in the panel. See [applications and keys](https://www.larabug.com/docs/general/projects-and-keys). Without it, `Init` starts nothing and your application runs as it did.

## Check it works

```bash
go run github.com/LaraBug/larabug-go/cmd/larabug@latest test
```

Run it where the application runs, with the same environment. It sends a test report and says whether LaraBug accepted it. When it was not accepted, the second line says why: the keys were refused, the application does not accept error reports, the plan's limit is reached, or LaraBug could not be reached. The report arrives in the application's issues as `larabug.TestReport`. An application can offer the same check itself with `larabug.SendTestReport(ctx)`, whose result prints the same two lines.

Errors are only reported from the environments in `LB_ENVIRONMENTS`, which is `production` until you change it. The environment is `APP_ENV`, and `production` when that is not set. To try it from your own machine:

```ini
APP_ENV=local
LB_ENVIRONMENTS=production,local
```

## Reporting errors

Go has no exceptions for an SDK to catch, so an error is reported when you hand it over:

```go
if err := orders.Ship(ctx, id); err != nil {
	larabug.Report(ctx, err)
	http.Error(w, "the order could not be shipped", http.StatusInternalServerError)
	return
}
```

`Report` returns at once. The context says what the error happened in: the request, job, command or task, the user, and the values added with `larabug.WithValue`. Pass the request's context, `r.Context()`, so the report carries the request's method, URL, route and headers, and LaraBug links it to the request.

Besides what you report, these arrive by themselves:

* A panic in a handler, through the middleware or an adapter. It is reported with the stack of where it happened, and the request is answered with a 500 ([Panics](#panics) has the details).
* With gin and echo, an error a handler returns or adds that ends in a `5xx`. A `4xx` is an answer, not a failure, and is not sent.
* An error returned by a job, a command or a scheduled task run with `RunJob`, `RunCommand` or `RunTask`, or through the asynq, river, robfig/cron and cobra adapters.

## Where an error happened

A Go error does not remember where it was made, so by default a report has the stack of where `Report` was called. That is fine when you report an error where it happens. But an application that returns its errors up to one place that reports them (a handler, a job's worker, an adapter) would have every report placed there, and LaraBug groups errors by where they happen.

So the client reads the stack an error carries when it carries one, and places the report where the error was made. It looks through the whole chain of wrapped errors and takes the innermost stack, the one closest to where the error began. It reads:

* An error made with `larabug.Errorf`, which is `fmt.Errorf` that notes where it was called, or marked with `larabug.WithStack(err)`, with the standard library alone:

```go
func (s *Service) Ship(ctx context.Context, id int) error {
	order, err := s.orders.Find(ctx, id)
	if err != nil {
		return larabug.Errorf("order %d can't be shipped: %w", id, err)
	}
	...
}
```

* An error of [github.com/pkg/errors](https://github.com/pkg/errors) (`errors.New`, `errors.Wrap`, `errors.WithStack`), and of the libraries built on it, such as cockroachdb/errors: anything with a `StackTrace()` of program counters.
* An error with a `Callers() []uintptr` method, as [github.com/go-errors/errors](https://github.com/go-errors/errors) has.

Only when no error in the chain carries a stack is the stack of the call to `Report` used. Making your errors with one of these changes the file and line their reports show, and so how they group into issues.

## Keeping an error out

Some errors are not worth an issue: a client that went away, a record that is not there. List them in the configuration, as the Laravel client's `dont_report` does, by value, by type, or with a function of your own:

```go
larabug.Init(func(config *larabug.Config) {
	config.Ignore = []larabug.ErrorMatcher{
		larabug.ErrorIs(context.Canceled),
		larabug.ErrorIs(sql.ErrNoRows),
		larabug.ErrorAs[*NotFoundError](),
		func(err error) bool { return strings.HasPrefix(err.Error(), "validation:") },
	}
})
```

An error matches when it, or an error it wraps, does, as `errors.Is` and `errors.As` say. A matching error is never reported, by `Report` or by anything else, and neither is a panic whose value is a matching error. A job whose error is ignored is still recorded, with how it ended.

## How errors become issues

An error's class in LaraBug is its type, as `%T` prints it: `*pgconn.PgError`, `*os.PathError`, `*errors.errorString`. Nearly every Go error is wrapped with `fmt.Errorf("...: %w", err)`, which says nothing about the error itself, so for a wrapper the class is the type of the first error it wraps that is not one. The message is the whole message, as `err.Error()` prints it. A panic's class is `panic`.

The errors an error wraps, its `Unwrap` chain, are sent with it, twenty at most and outermost first. The same error is sent at most once a minute from one process: the same means the same class, message, file, line and fingerprint.

Errors are grouped as PHP exceptions are, by their class, where in your own code they happen and their wording: [how exceptions are grouped](https://www.larabug.com/docs/issues/exceptions#how-exceptions-are-grouped). Two things change that:

1. **A code.** An error with a `SQLState() string` method, as pgx's and lib/pq's errors have, sends its SQLSTATE as the error's code, so a deadlock and a missing table thrown from one line are two issues. Your own error type can give a code with a `LaraBugCode() string` method.
2. **A fingerprint.** Every error with the same fingerprint is one issue, wherever it happened and whatever it says. Give one to an error, or give your error type a `LaraBugFingerprint() string` method:

```go
larabug.Report(ctx, larabug.WithFingerprint(err, "payment-gateway-timeout"))
```

For errors you do not own, a function in the configuration decides, and an empty answer keeps LaraBug's own grouping:

```go
larabug.Init(func(config *larabug.Config) {
	config.Fingerprint = func(err error) string {
		if errors.Is(err, context.DeadlineExceeded) {
			return "upstream-timeout"
		}
		return ""
	}
})
```

An error's own fingerprint wins over the function's. A fingerprint is cut to 190 characters, and one that panics is left out rather than the report.

## The user

Add the user to the request's context in a middleware of your own, after the SDK's, and the SDK sends it with each error report and the request:

```go
func identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, ok := auth.UserFrom(r); ok {
			r = r.WithContext(larabug.WithUser(r.Context(), larabug.User{"id": user.ID}))
		}
		next.ServeHTTP(w, r)
	})
}
```

The user is sent as you give it, so send what you would want stored: an id is enough to find somebody. Its `id` is the request's user in telemetry. Other values you add with `larabug.WithValue(ctx, "tenant", tenant)` arrive under the report's context, with anything that looks like a secret masked ([Privacy](privacy.md)).

## Panics

Go has no hook for a panic that nobody recovers: it ends the program before any code of the SDK's can run. So the SDK reports the panics it is in the way of (in the middleware, the adapters and the wrappers for jobs, commands and tasks), and gives you two functions to defer where nothing else is.

`larabug.Middleware` reports a panic in a handler and answers the request with 500 Internal Server Error itself: net/http would otherwise close the connection without an answer. When the handler had already begun its answer, the connection is closed instead, since the status was sent. An application that recovers panics itself, to answer with a page of its own, sets `RepanicInMiddleware`, and the middleware passes the panic on once it is reported:

```go
larabug.Init(func(config *larabug.Config) {
	config.RepanicInMiddleware = true
})

handler := recoverer(larabug.Middleware(mux))

func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if value := recover(); value != nil && value != http.ErrAbortHandler {
				http.Error(w, "Something went wrong on our side.", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
```

The gin and echo adapters pass a panic on to the router's own recovery (`gin.Recovery()`, echo's `middleware.Recover()`), which answers the 500, so they go after it. Elsewhere, defer one of these:

```go
func main() {
	larabug.Init()
	defer larabug.Close()
	defer larabug.Repanic() // reports a panic in main, then panics again

	go func() {
		defer larabug.Recover() // reports a panic in this goroutine, and stops it
		work()
	}()
}
```

`Repanic` waits up to two seconds for the report before it panics again. `RecoverContext(ctx)` and `RepanicContext(ctx)` take a context, so the report says what the panic happened in. A deferred function runs before the stack unwinds, so the report has the stack of where the panic happened, not of where it was recovered.

`LB_CAPTURE_PANICS=false` stops the middleware, the adapters and the wrappers from reporting panics; the middleware still answers 500, and the others still pass them on. `Recover` and `Repanic` always report, since deferring them is asking for it.

## Release builds

A Go binary always knows the file and line of each function, so a report has its stack in any build. `-ldflags="-s -w"` removes the symbol table and the debug information, not that. With `-trimpath`, files are named by their module (`example.com/shop/orders/service.go`) rather than where they were on the machine that built them, and the SDK shows your own files relative to your module either way: `orders/service.go`.

The issue page quotes the source around each frame only when the source is on the machine that reported it, which in production it usually is not.

## What it does to your application

1. **Reporting never waits.** A report goes into a queue of 100 in memory, and a goroutine of the SDK's own sends it with a five second timeout. When the queue is full, the report is dropped. When LaraBug is down, your application does not notice.
2. **It never fails your application.** After `Init`, nothing in it returns an error to you or panics. A bug in the SDK loses one report, not its goroutine.
3. **It listens when LaraBug says stop.** Over the plan's limit (402), or with too many requests (429), it sends no error reports for as long as LaraBug asks: five minutes and one minute when it does not say, an hour at most. Reports in that time are dropped, and a report that could not be delivered is not sent again.
4. **It waits a little on the way out.** `Close` waits up to five seconds for the reports and the telemetry still queued. `Flush(timeout)` does the same without stopping, for a program about to end some other way, such as `os.Exit`.
5. **It costs little.** [Telemetry](telemetry.md#what-it-costs) has the numbers.
