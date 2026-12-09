# Privacy

Published at https://www.larabug.com/docs/go/privacy.

The client masks what looks like a secret before anything leaves your application, and some things never leave it at all. The list is fixed: unlike the Laravel client's `blacklist`, there is no setting to add to it, so keep anything else out of messages and context. [Filtering sensitive data](https://www.larabug.com/docs/guides/filtering-sensitive-data) covers the same ground for every client.

## Names that are masked

A value whose name matches one of these becomes `***`. The match ignores case, and a `*` stands for anything:

`*authorization*`, `*password*`, `*token*`, `*auth*`, `*verification*`, `*credit_card*`, `cardtoken`, `*cvv*`, `*iban*`, `*name*`, `*email*`, `cookie`, `set-cookie`, `x-api-key`, `*api_key*`, `*api-key*`, `*apikey*`, `*secret*` and `*card*`.

They are the Laravel client's names, plus the cookies and the API keys, the same list as the Rust client's. `*name*` and `*email*` mean a field such as `username` is masked too.

## In error reports

1. The values of headers, context values (`larabug.WithValue`), query parameters and route parameters whose name is on the list. A query parameter called `signature` is masked as well.
2. In the error's message, the messages of the errors it wraps and every text value in the context and the headers: the password in a URL (`postgres://app:***@db/app`), a bearer token (`Bearer ***`), and the value of a secret written as `key=value` (`password=***`).

The user is the exception. What you give `larabug.WithUser` is sent as you give it, because it is how the issue says who hit it. Send an id rather than an email address. The copy of it inside the report's context is masked like any other value.

A report also quotes the source around each frame when the source is on the machine: 12 lines either side of the line that failed, five around each of the first 20 frames. In production it usually is not. Anything written in that source is sent as it is.

## In telemetry

1. Header values, route parameters and log attributes are masked by the same names, at any depth of a `slog` group, and every text value by the same three patterns, log messages and command arguments included.
2. A request's query string goes as the names of its parameters, never their values.
3. A query goes with its placeholders. Its arguments are never read, and a value written into the statement itself, a quoted string or a number, is replaced with `?` before it is sent: `where email = 'ada@example.com'` goes as `where email = ?`.
4. An outgoing request's address keeps the names of its query parameters but not their values, loses any credentials, and has the ids, hashes, UUIDs, email addresses and dates in its path replaced: `/users/{int}`. A cache key is templated the same way: `user:{int}:profile`.
5. A mail goes with how many recipients it had and their domains, never their addresses, and its subject masked by the same patterns as a log message.
6. Headers, the user agent and the address are only sent for a request that was sampled.

## What never leaves your application

* **Query arguments**, and the values written into a statement.
* **Request and response bodies**, which the client never reads.
* **Mail addresses and bodies**, and cached values.
* **Your source code**, beyond the lines quoted around a frame when the source is on the machine.
* **From your binary's build information**, everything but each module's path and version and the Go version: see [Dependencies](dependencies.md#what-leaves-your-application).

## What is not masked

A few things are sent as they are, so keep secrets out of them:

* The value given to `larabug.WithUser`.
* Job, command and task names, routes, and the names of log attributes.
* The handler's name on a request, which gin gives.
* A mail's mailable, and its subject beyond the patterns below.

And the patterns have edges. `Bearer` is matched as written, so `bearer abc` is not masked. Only `key=value` is, not `key: value`. A URL with a user and no password (`https://token@host`) keeps it. A route parameter is masked only when the path has as many segments as the route. A statement is cleaned by reading it, not by parsing SQL: a value in a dialect's own quoting, such as PostgreSQL's dollar quoting (`$$...$$`), is not recognised.
