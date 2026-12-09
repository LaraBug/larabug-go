# Dependency scanning

Published at https://www.larabug.com/docs/go/dependencies.

LaraBug checks the modules your application is built from for known vulnerabilities, as it checks `composer.lock`, the npm lockfiles and `Cargo.lock`. A Go binary knows its own modules: the toolchain builds the list into every binary, and `runtime/debug.ReadBuildInfo` reads it back. So there is nothing to set up. The client sends the list of the binary that is running, which is exactly what was built, wherever the source and `go.sum` are.

## What is sent

One module per line, its path and its version, the main module first:

```text
example.com/shop v1.4.0
github.com/jackc/pgx/v5 v5.5.0
golang.org/x/net v0.31.0
```

A module replaced in `go.mod` by another module is sent as what replaced it, the fork's path and version, since that is the code in the binary. A module replaced by a directory on disk is sent by its own path with the version `(devel)`, never by the directory, which would name a place on the machine that built it. The main module is `(devel)` too when the binary was built without a version control tag. The Go version the binary was built with goes along, so LaraBug checks the standard library too.

LaraBug calls this list `go.modules`. It is the modules the binary was linked with, so a module used only by your tests or your tools is not in it.

## When it is sent

1. From the client's own goroutine, never from a request.
2. Once when the application starts, and once a day while it runs. A small file in the temporary directory remembers when LaraBug last answered for this list, so a command that cron starts every minute sends it once a day too. When LaraBug does not answer at all, nothing is remembered, and the next start sends it again.
3. Not in the `local` environment, not from a test binary, and not from a program started with `go run`, whose binary lives in Go's build cache.
4. Only where errors are reported: with a DSN, and in an environment in `LB_ENVIRONMENTS`.

`LB_CVE_ENABLED` changes the third rule:

| `LB_CVE_ENABLED` | `Config.CVEScan` | Sent |
| --- | --- | --- |
| not set | `larabug.CVEScanAuto` | Outside `local`, not from a test or `go run`. |
| `true` | `larabug.CVEScanAlways` | From any build, in any environment. |
| `false` | `larabug.CVEScanOff` | Never. |

## What LaraBug answers

When LaraBug answers that the list has not changed, that your plan has no CVE scanning, or refuses it because CVE scanning is off for the application, the client does not ask again for a day. When it answers that a limit is reached (402) or that there are too many requests (429), the client pauses as it does for error reports, and the list waits a day too. A server error is tried again at the next start.

Scanning comes with every paid plan, and is on for a new application. [Dependencies](https://www.larabug.com/docs/issues/dependencies) has how findings work for every ecosystem.

## Sending it now

To send a binary's modules right away and see what LaraBug says, for example from a deploy script, after the build:

```bash
go run github.com/LaraBug/larabug-go/cmd/larabug@latest scan ./bin/server
```

It reads the module list out of the binary you name, without running it, and sends it whatever the environment, since running the command is asking for it. It reads `LB_DSN`, `APP_ENV` and `LB_ENVIRONMENTS` as the client does, and waits up to 30 seconds for LaraBug's answer:

* **Checking.** LaraBug took the list, and vulnerabilities appear in your application's issues.
* **Unchanged.** LaraBug had the same list less than a day ago and skipped this one.
* **Skipped.** LaraBug says why, such as a plan without CVE scanning.
* **Refused.** The status, and what it means: a 403 is CVE scanning switched off for the application, a 402 the plan's limit, a 422 a LaraBug that does not know `go.modules` yet.

It exits with 0 when LaraBug took the list or already had it, and 1 when it was not sent or was refused, and does nothing with `LB_CVE_ENABLED=false`. Inside the application, `larabug.ScanNow(ctx)` sends the running binary's list the same way and returns what LaraBug answered.

## What leaves your application

The path and version of every module in the binary, the Go version it was built with, the environment it was sent from, and a SHA-256 hash of the list, which is how LaraBug tells it has not changed. Nothing else: no checksums, no dependency graph, no build settings, no code.

## In the panel

The findings are one issue per application, titled with the ecosystem, beside the Composer, npm and Cargo ones. A module is matched whether or not your code calls the vulnerable function: unlike `govulncheck`, LaraBug sees the list of modules, not your call graph.
