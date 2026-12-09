package larabug

import (
	"errors"
	"fmt"
	"reflect"
	"time"
)

// Errorf is fmt.Errorf that also notes where it was called, so a report of
// the error, or of an error that wraps it, has the stack of where the error
// was made rather than of where it was reported:
//
//	return larabug.Errorf("order %d can't be shipped: %w", id, err)
//
// It is the same error otherwise: errors.Is and errors.As see through it,
// and its message is fmt.Errorf's.
func Errorf(format string, args ...any) error {
	return &withStack{error: fmt.Errorf(format, args...), pcs: callers(1)}
}

// WithStack returns err with the stack of where WithStack was called, unless
// err or an error it wraps carries a stack already. A nil error stays nil.
//
//	if err != nil {
//		return larabug.WithStack(err)
//	}
func WithStack(err error) error {
	if err == nil || stackOf(err) != nil {
		return err
	}
	return &withStack{error: err, pcs: callers(1)}
}

type withStack struct {
	error
	pcs []uintptr
}

func (e *withStack) Unwrap() error { return e.error }

// Callers is where the error was made, as runtime.Callers gives it.
func (e *withStack) Callers() []uintptr { return e.pcs }

// stackOf is the stack the innermost error of the chain carries, if any
// does: one made by Errorf or WithStack, one with a Callers() []uintptr
// method (github.com/go-errors/errors), or one with a StackTrace() method
// that returns program counters (github.com/pkg/errors and the libraries
// built on it, such as cockroachdb/errors). The innermost one is closest to
// where the error was made.
func stackOf(err error) []uintptr {
	var found []uintptr
	seen := 0
	for current := err; current != nil && seen < 100; current = firstWrapped(current) {
		seen++
		if pcs := carriedStack(current); len(pcs) > 0 {
			found = pcs
		}
	}
	return found
}

func carriedStack(err error) (pcs []uintptr) {
	defer func() {
		if recover() != nil {
			pcs = nil
		}
	}()

	if carrier, ok := err.(interface{ Callers() []uintptr }); ok {
		return carrier.Callers()
	}

	// StackTrace() of github.com/pkg/errors returns errors.StackTrace, a
	// slice of Frame, which is a uintptr holding what runtime.Callers gave.
	// Its type cannot be named without importing the library, so it is read
	// by reflection.
	method := reflect.ValueOf(err).MethodByName("StackTrace")
	if !method.IsValid() || method.Type().NumIn() != 0 || method.Type().NumOut() != 1 {
		return nil
	}
	result := method.Type().Out(0)
	if result.Kind() != reflect.Slice || result.Elem().Kind() != reflect.Uintptr {
		return nil
	}
	frames := method.Call(nil)[0]
	pcs = make([]uintptr, frames.Len())
	for index := range pcs {
		pcs[index] = uintptr(frames.Index(index).Uint())
	}
	return pcs
}

// ErrorMatcher says whether an error is one of a kind, for Config.Ignore.
// Any func(error) bool is one.
type ErrorMatcher func(err error) bool

// ErrorIs matches an error that is target, or wraps it, as errors.Is says.
//
//	config.Ignore = append(config.Ignore, larabug.ErrorIs(context.Canceled))
func ErrorIs(target error) ErrorMatcher {
	return func(err error) bool { return errors.Is(err, target) }
}

// ErrorAs matches an error of type T, or one that wraps one, as errors.As
// says.
//
//	config.Ignore = append(config.Ignore, larabug.ErrorAs[*NotFoundError]())
func ErrorAs[T error]() ErrorMatcher {
	return func(err error) bool {
		var target T
		return errors.As(err, &target)
	}
}

// ignored reports whether the configuration says not to report an error.
// A matcher that panics matches nothing.
func (c *client) ignored(err error) bool {
	for _, matcher := range c.config.Ignore {
		if matcher != nil && safeMatch(matcher, err) {
			return true
		}
	}
	return false
}

func safeMatch(matcher ErrorMatcher, err error) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	return matcher(err)
}

// Release returns an error that tells RunJob, and the queue adapters, to put
// the job back to run again after delay, on purpose: the attempt is recorded
// as released and nothing is reported.
//
//	if !stock.Available(ctx, item) {
//		return larabug.Release(time.Minute)
//	}
//
// A queue that is not told of the delay (asynq) retries as it retries any
// error; the river adapter snoozes the job for the delay.
func Release(delay time.Duration) error {
	return &ReleaseError{Delay: max(delay, 0)}
}

// ReleaseError is what Release returns. A queue adapter reads Delay with
// errors.As.
type ReleaseError struct {
	Delay time.Duration
}

func (e *ReleaseError) Error() string {
	if e.Delay > 0 {
		return fmt.Sprintf("larabug: the job is released, to run again in %s", e.Delay)
	}
	return "larabug: the job is released, to run again"
}
