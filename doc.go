// Package larabug reports a Go application's errors and panics to LaraBug,
// sends its telemetry (requests with their queries and outgoing requests,
// queue jobs, commands, scheduled tasks and logs), and sends the modules
// built into its binary to be checked for known vulnerabilities.
//
// Start it once in main, and close it on the way out:
//
//	if err := larabug.Init(); err != nil {
//		log.Print(err)
//	}
//	defer larabug.Close()
//
// Init reads LB_DSN and the other LB_ variables the LaraBug SDKs share.
// Without a DSN, or in an environment outside LB_ENVIRONMENTS, it starts
// nothing, and every function of the package does nothing.
//
// Report an error with the context of the work it happened in, so LaraBug
// knows the request or job and links the two:
//
//	larabug.Report(r.Context(), err)
//
// Nothing in the package ever waits on LaraBug: reports and records go into
// bounded queues, and goroutines of the SDK's own send them. When a queue is
// full, what does not fit is dropped.
//
// Telemetry is recorded where the application hands it over: Middleware for
// net/http requests, Open and OpenDB for database/sql queries, Transport for
// outgoing requests, NewLogHandler for log/slog, RecordCache and RecordMail
// for cache calls and mail, and RunJob, RunCommand and RunTask for jobs,
// commands and scheduled tasks. The adapters for chi, gin, echo, asynq,
// river, robfig/cron, cobra and go-redis are modules of their own, under
// github.com/LaraBug/larabug-go.
//
// The documentation is at https://www.larabug.com/docs/go/installation.
package larabug
