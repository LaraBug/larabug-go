package larabug

import (
	"context"
	"log/slog"
	"runtime"
	"time"
)

// The most fields a log line carries.
const maxLogFields = 50

// NewLogHandler returns a slog handler that sends log lines to LaraBug, from
// LB_LOGS_LEVEL up (info by default), and passes every record on to next as
// next would have handled it. A nil next only sends.
//
//	logger := slog.New(larabug.NewLogHandler(slog.NewJSONHandler(os.Stderr, nil)))
//	slog.SetDefault(logger)
//
// A line logged with a request's, job's or command's context carries its
// trace id, so LaraBug shows it with that work. Its attributes go along as
// the line's context, with secrets masked; its channel is the Go package it
// was logged from.
func NewLogHandler(next slog.Handler) slog.Handler {
	return &logHandler{next: next}
}

type logHandler struct {
	next   slog.Handler
	groups []string
	// attrs are the attributes added with WithAttrs, each under the groups
	// open when it was added.
	attrs []groupedAttrs
}

type groupedAttrs struct {
	groups []string
	attrs  []slog.Attr
}

// sends reports whether a record at this level goes to LaraBug.
func (h *logHandler) sends(level slog.Level) (*telemetrySender, bool) {
	c := current.Load()
	if c == nil || c.telemetry == nil || !c.telemetry.config.Logs || level < c.telemetry.config.LogsLevel {
		return nil, false
	}
	return c.telemetry, true
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if _, ok := h.sends(level); ok {
		return true
	}
	return h.next != nil && h.next.Enabled(ctx, level)
}

func (h *logHandler) Handle(ctx context.Context, record slog.Record) error {
	if t, ok := h.sends(record.Level); ok {
		h.send(ctx, t, record)
	}
	if h.next != nil && h.next.Enabled(ctx, record.Level) {
		return h.next.Handle(ctx, record)
	}
	return nil
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	copied := *h
	copied.attrs = append(append([]groupedAttrs{}, h.attrs...), groupedAttrs{groups: h.groups, attrs: attrs})
	if h.next != nil {
		copied.next = h.next.WithAttrs(attrs)
	}
	return &copied
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	copied := *h
	copied.groups = append(append([]string{}, h.groups...), name)
	if h.next != nil {
		copied.next = h.next.WithGroup(name)
	}
	return &copied
}

func (h *logHandler) send(ctx context.Context, t *telemetrySender, record slog.Record) {
	fields := map[string]any{}
	count := 0
	for _, grouped := range h.attrs {
		for _, attr := range grouped.attrs {
			addAttr(fields, grouped.groups, attr, &count)
		}
	}
	record.Attrs(func(attr slog.Attr) bool {
		addAttr(fields, h.groups, attr, &count)
		return count < maxLogFields
	})

	line := &logRecord{
		level:    record.Level,
		channel:  channelOf(record.PC),
		message:  truncateRunes(record.Message, maxMessageLength),
		context:  fields,
		occurred: record.Time,
	}
	if line.occurred.IsZero() {
		line.occurred = time.Now()
	}
	if w := workFrom(ctx); w != nil {
		line.traceID = w.traceID
		line.parentTraceID = w.parentTraceID
		w.mu.Lock()
		w.logs++
		w.mu.Unlock()
	}

	t.send(line)
}

// addAttr puts an attribute in the fields, under its groups.
func addAttr(fields map[string]any, groups []string, attr slog.Attr, count *int) {
	attr.Value = attr.Value.Resolve()
	if attr.Equal(slog.Attr{}) || *count >= maxLogFields {
		return
	}

	target := fields
	for _, group := range groups {
		inner, ok := target[group].(map[string]any)
		if !ok {
			inner = map[string]any{}
			target[group] = inner
		}
		target = inner
	}

	if attr.Value.Kind() == slog.KindGroup {
		members := attr.Value.Group()
		if attr.Key == "" {
			for _, member := range members {
				addAttr(target, nil, member, count)
			}
			return
		}
		for _, member := range members {
			addAttr(target, []string{attr.Key}, member, count)
		}
		return
	}

	target[attr.Key] = attrValue(attr.Value)
	*count++
}

func attrValue(value slog.Value) any {
	switch value.Kind() {
	case slog.KindString:
		return truncateRunes(value.String(), maxMessageLength)
	case slog.KindInt64:
		return value.Int64()
	case slog.KindUint64:
		return value.Uint64()
	case slog.KindFloat64:
		return value.Float64()
	case slog.KindBool:
		return value.Bool()
	case slog.KindDuration:
		return value.Duration().String()
	case slog.KindTime:
		return value.Time().UTC().Format(time.RFC3339Nano)
	}
	// Turned into plain values here, on the application's goroutine, so the
	// application may change the value once it is logged.
	switch inner := value.Any().(type) {
	case error:
		return truncateRunes(inner.Error(), maxMessageLength)
	default:
		return normaliseValue(inner)
	}
}

// channelOf is the package a record was logged from.
func channelOf(pc uintptr) string {
	if pc == 0 {
		return "slog"
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	f, _ := frames.Next()
	if f.Function == "" {
		return "slog"
	}
	return packageOf(loadModules(), f.Function)
}
