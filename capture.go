package larabug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
)

// event is one error or panic, waiting in the queue to be sent. It holds only
// what cannot be collected later: resolving the stack, reading source and
// masking happen on the SDK's goroutine.
type event struct {
	class       string
	message     string
	causes      []string
	code        string
	fingerprint string
	pcs         []uintptr
	origin      origin
	values      map[string]any
	user        User
	occurredAt  time.Time
	traceID     string
	parentID    string
}

// The most causes a report carries, outermost first.
const maxCauses = 20

// The longest fingerprint LaraBug keeps, as the PHP SDK cuts it.
const maxFingerprintLength = 190

// Report sends an error to LaraBug, with the errors it wraps and the stack of
// where it was made, when an error in its chain carries one (Errorf,
// WithStack, github.com/pkg/errors, github.com/go-errors/errors), or else of
// the code that calls Report. It returns at once: the report is queued and
// sent by the SDK's own goroutine, and dropped when the queue is full. An
// error that Config.Ignore matches is not sent.
//
// The context says what the error happened in: the request, job, command or
// task, the user, and the values added with WithValue. A nil error, or a call
// before Init, does nothing.
func Report(ctx context.Context, err error) {
	c := current.Load()
	if c == nil || err == nil {
		return
	}

	c.capture(ctx, err, nil, callers(1))
}

// Recover reports a panic and stops it. Defer it at the top of a goroutine
// whose panics should not end the program:
//
//	go func() {
//		defer larabug.Recover()
//		work()
//	}()
//
// The panic's stack is where it happened, since a deferred function runs
// before the stack unwinds.
func Recover() {
	if value := recover(); value != nil {
		reportPanic(context.Background(), value)
	}
}

// RecoverContext is Recover for a goroutine with a context, which says what
// the panic happened in.
func RecoverContext(ctx context.Context) {
	if value := recover(); value != nil {
		reportPanic(ctx, value)
	}
}

// Repanic reports a panic and panics again with the same value, so the
// program ends as it would have. It waits up to two seconds for the report
// to go out first. Defer it at the top of main:
//
//	func main() {
//		larabug.Init()
//		defer larabug.Close()
//		defer larabug.Repanic()
//		...
//	}
//
// Go has no hook for a panic nobody recovers, so a goroutine needs one of
// its own to have its panics reported.
func Repanic() {
	if value := recover(); value != nil {
		reportPanic(context.Background(), value)
		Flush(2 * time.Second)
		panic(value)
	}
}

// RepanicContext is Repanic for a goroutine with a context.
func RepanicContext(ctx context.Context) {
	if value := recover(); value != nil {
		reportPanic(ctx, value)
		Flush(2 * time.Second)
		panic(value)
	}
}

// reportPanic reports a recovered panic. Its stack is taken here, while the
// panicking frames are still on it.
func reportPanic(ctx context.Context, value any) {
	c := current.Load()
	if c == nil {
		return
	}
	c.capture(ctx, nil, value, callers(1))
}

// capture turns an error or a panic's value into an event and queues it.
func (c *client) capture(ctx context.Context, err error, panicked any, pcs []uintptr) {
	if ctx == nil {
		ctx = context.Background()
	}

	e := event{
		pcs:        pcs,
		occurredAt: time.Now(),
		values:     contextValues(ctx),
		user:       userFrom(ctx),
	}

	if panicked != nil {
		if asError, ok := panicked.(error); ok && c.ignored(asError) {
			return
		}
		e.class = "panic"
		if asError, ok := panicked.(error); ok {
			err = asError
		} else {
			e.message = fmt.Sprint(panicked)
		}
	}

	if err != nil {
		if panicked == nil {
			if c.ignored(err) {
				return
			}
			// Where the error was made, when it says, rather than where it
			// is reported.
			if carried := stackOf(err); len(carried) > 0 {
				e.pcs = carried
			}
		}
		if e.class == "" {
			e.class = errorClass(err)
		}
		e.message = err.Error()
		e.causes = causesOf(err)
		e.code = errorCode(err)
		e.fingerprint = c.fingerprintOf(err)
	}

	if w := workFrom(ctx); w != nil {
		e.origin = w.snapshotOrigin()
		e.traceID = w.traceID
		e.parentID = w.parentTraceID
		w.mu.Lock()
		w.exceptions++
		w.mu.Unlock()
	}

	c.errors.enqueue(e)
}

// The standard wrappers, which say nothing of their own about an error.
var wrapperTypes = map[string]bool{
	"*fmt.wrapError":         true,
	"*fmt.wrapErrors":        true,
	"*errors.joinError":      true,
	"*larabug.fingerprinted": true,
	"*larabug.withStack":     true,
}

// errorClass is an error's type as %T prints it, or, for a standard wrapper,
// the type of the first error it wraps that is not one.
func errorClass(err error) string {
	outer := fmt.Sprintf("%T", err)
	for current := err; current != nil; current = firstWrapped(current) {
		class := fmt.Sprintf("%T", current)
		if !wrapperTypes[class] {
			return truncateRunes(class, 255)
		}
	}
	return truncateRunes(outer, 255)
}

// firstWrapped is the error an error wraps, or the first of the errors it
// wraps when it wraps several.
func firstWrapped(err error) error {
	switch wrapper := err.(type) {
	case interface{ Unwrap() error }:
		return wrapper.Unwrap()
	case interface{ Unwrap() []error }:
		for _, inner := range wrapper.Unwrap() {
			if inner != nil {
				return inner
			}
		}
	}
	return nil
}

// causesOf are the messages of the errors an error wraps, outermost first,
// each once. A wrapper whose message is its cause's with a prefix is kept
// whole: the chain shows how the message grew.
func causesOf(err error) []string {
	var causes []string
	seen := map[error]bool{err: true}

	for current := firstWrapped(err); current != nil && len(causes) < maxCauses; current = firstWrapped(current) {
		if comparable(current) {
			if seen[current] {
				break
			}
			seen[current] = true
		}
		message := current.Error()
		// A wrapper that only adds a fingerprint says the same thing again.
		if previous := err.Error(); len(causes) > 0 {
			previous = causes[len(causes)-1]
			if message == previous {
				continue
			}
		} else if message == previous {
			continue
		}
		causes = append(causes, message)
	}

	return causes
}

// comparable reports whether an error can be a map key without panicking.
func comparable(err error) bool {
	return reflect.TypeOf(err).Comparable()
}

// errorCode is the code of the first error down the chain that has one: a
// SQLSTATE (pgx, lib/pq) or a code the application gave its own error.
func errorCode(err error) string {
	var coded interface{ LaraBugCode() string }
	if errors.As(err, &coded) {
		if code := safeString(coded.LaraBugCode); code != "" && code != "0" {
			return truncateRunes(code, 255)
		}
	}

	var sqlState interface{ SQLState() string }
	if errors.As(err, &sqlState) {
		if code := safeString(sqlState.SQLState); code != "" && code != "0" {
			return truncateRunes(code, 255)
		}
	}

	return ""
}

// WithFingerprint returns err with a fingerprint: every error with the same
// fingerprint is one issue in LaraBug, wherever it happened and whatever it
// says. The error is otherwise unchanged, and errors.Is and errors.As see
// through it.
//
//	larabug.Report(ctx, larabug.WithFingerprint(err, "payment-gateway-timeout"))
func WithFingerprint(err error, fingerprint string) error {
	if err == nil {
		return nil
	}
	return &fingerprinted{error: err, fingerprint: fingerprint}
}

type fingerprinted struct {
	error
	fingerprint string
}

func (f *fingerprinted) Unwrap() error { return f.error }

func (f *fingerprinted) LaraBugFingerprint() string { return f.fingerprint }

// fingerprintOf is the fingerprint an error names for itself, anywhere down
// its chain, or else the one the configured function gives it.
func (c *client) fingerprintOf(err error) string {
	var own interface{ LaraBugFingerprint() string }
	if errors.As(err, &own) {
		if fingerprint := normaliseFingerprint(safeString(own.LaraBugFingerprint)); fingerprint != "" {
			return fingerprint
		}
	}

	if c.config.Fingerprint != nil {
		return normaliseFingerprint(safeString(func() string { return c.config.Fingerprint(err) }))
	}

	return ""
}

func normaliseFingerprint(fingerprint string) string {
	if strings.TrimSpace(fingerprint) == "" || !utf8.ValidString(fingerprint) {
		return ""
	}
	return truncateRunes(fingerprint, maxFingerprintLength)
}

// safeString calls a method of the application's that gives a string. One
// that panics gives nothing rather than losing the report.
func safeString(call func() string) (text string) {
	defer func() {
		if recover() != nil {
			text = ""
		}
	}()
	return call()
}

// truncateRunes cuts text to at most n characters.
func truncateRunes(text string, n int) string {
	if len(text) <= n {
		return text
	}
	count := 0
	for index := range text {
		if count == n {
			return text[:index]
		}
		count++
	}
	return text
}
