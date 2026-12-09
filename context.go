package larabug

import (
	"context"
	"encoding/hex"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"
)

// User is who an error happened to, sent with each error report as it is
// given, and its "id" with each request. An id is enough to find somebody:
//
//	ctx = larabug.WithUser(ctx, larabug.User{"id": user.ID})
type User map[string]any

type contextKey int

const (
	workKey contextKey = iota
	userKey
	valuesKey
)

// WithUser returns a context that carries the user. Errors reported with it
// carry the user, and so does the request, job or command it is part of,
// even when the user is set after the SDK's middleware ran:
//
//	func identify(next http.Handler) http.Handler {
//		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
//			if user, ok := auth.User(r); ok {
//				r = r.WithContext(larabug.WithUser(r.Context(), larabug.User{"id": user.ID}))
//			}
//			next.ServeHTTP(w, r)
//		})
//	}
func WithUser(ctx context.Context, user User) context.Context {
	if w := workFrom(ctx); w != nil {
		w.mu.Lock()
		w.user = user
		w.mu.Unlock()
	}
	return context.WithValue(ctx, userKey, user)
}

// WithValue returns a context that carries a value to send with each error
// reported with it, under the report's context, such as the tenant. Values
// whose name looks like a secret are masked.
func WithValue(ctx context.Context, key string, value any) context.Context {
	return context.WithValue(ctx, valuesKey, &valueNode{parent: valuesFrom(ctx), key: key, value: value})
}

type valueNode struct {
	parent *valueNode
	key    string
	value  any
}

func valuesFrom(ctx context.Context) *valueNode {
	if ctx == nil {
		return nil
	}
	node, _ := ctx.Value(valuesKey).(*valueNode)
	return node
}

// contextValues are the values added with WithValue, the latest winning.
func contextValues(ctx context.Context) map[string]any {
	node := valuesFrom(ctx)
	if node == nil {
		return nil
	}
	values := map[string]any{}
	for ; node != nil; node = node.parent {
		if _, set := values[node.key]; !set {
			values[node.key] = node.value
		}
	}
	return values
}

// userFrom is the user of the context, or of the work it is part of.
func userFrom(ctx context.Context) User {
	if ctx == nil {
		return nil
	}
	if user, ok := ctx.Value(userKey).(User); ok {
		return user
	}
	if w := workFrom(ctx); w != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.user
	}
	return nil
}

// TraceID is LaraBug's id of the request, job, command or task the context is
// part of, or "" outside one. Put it in what a request queues, and give it to
// the job as its parent (Job.ParentTraceID), so LaraBug links the two.
func TraceID(ctx context.Context) string {
	if w := workFrom(ctx); w != nil {
		return w.traceID
	}
	return ""
}

type workKind int

const (
	kindRequest workKind = iota + 1
	kindJob
	kindCommand
	kindTask
)

// work is a request, a job attempt, a command or a scheduled task run while
// it runs: its ids, what it found out about itself, and what happened inside
// it. Carried on the context.
type work struct {
	kind          workKind
	traceID       string
	parentTraceID string
	started       time.Time
	// roll is the work's sampling roll, between 0 and 1, from its id.
	roll float64
	// detail says whether queries and outgoing requests are kept one by one,
	// or only counted.
	detail bool

	mu     sync.Mutex
	user   User
	origin origin
	// request is the request a request's work serves, whose Pattern Go's
	// ServeMux sets before the handler runs.
	request *http.Request
	// What happened inside it.
	queries       []queryRecord
	queryCount    int
	outgoing      []outgoingRecord
	outgoingCount int
	cache         []CacheCall
	cacheHits     int
	cacheMisses   int
	mail          []mailRecord
	mailSent      int
	exceptions    int
	logs          int
	jobsQueued    int
}

// origin is what an error report says about the work it happened in.
type origin struct {
	kind workKind
	// A request.
	method, path, route, url, ip string
	headers                      http.Header
	// A job.
	jobID, name, connection, queue string
	attempt                        int
}

func workFrom(ctx context.Context) *work {
	if ctx == nil {
		return nil
	}
	w, _ := ctx.Value(workKey).(*work)
	return w
}

func withWork(ctx context.Context, w *work) context.Context {
	return context.WithValue(ctx, workKey, w)
}

// newWork starts a piece of work with an id of its own and, when it was
// started by other work, that work's id as its parent.
func newWork(kind workKind, parentTraceID string) *work {
	now := time.Now()
	id, bytes := newTraceID(now)
	return &work{
		kind:          kind,
		traceID:       id,
		parentTraceID: parentTraceID,
		started:       now,
		roll:          rollOf(bytes),
	}
}

func (w *work) snapshotOrigin() origin {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.origin
	o.kind = w.kind
	// A request's details are read when an error needs them, not for every
	// request.
	if r := w.request; r != nil {
		o.method = r.Method
		o.path = r.URL.Path
		o.url = fullURL(r)
		o.ip = remoteIP(r)
		o.headers = r.Header.Clone()
		if o.route == "" && r.Pattern != "" {
			o.route = routePattern(r.Pattern)
		}
	}
	return o
}

// newTraceID is an id as the PHP SDK makes one: the time in milliseconds in
// the first twelve hex characters, so ids sort by time, and twenty random
// ones, written 8-4-4-4-12.
func newTraceID(now time.Time) (string, [16]byte) {
	var bytes [16]byte
	milliseconds := uint64(now.UnixMilli())
	for index := 0; index < 6; index++ {
		bytes[index] = byte(milliseconds >> (8 * (5 - index)))
	}
	random := rand.Uint64()
	for index := 0; index < 8; index++ {
		bytes[6+index] = byte(random >> (8 * index))
	}
	random = rand.Uint64()
	bytes[14], bytes[15] = byte(random), byte(random>>8)

	return dashed(bytes), bytes
}

// dashed writes 16 bytes as xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx.
func dashed(bytes [16]byte) string {
	var text [36]byte
	hex.Encode(text[0:8], bytes[0:4])
	text[8] = '-'
	hex.Encode(text[9:13], bytes[4:6])
	text[13] = '-'
	hex.Encode(text[14:18], bytes[6:8])
	text[18] = '-'
	hex.Encode(text[19:23], bytes[8:10])
	text[23] = '-'
	hex.Encode(text[24:36], bytes[10:16])
	return string(text[:])
}

// rollOf is a number between 0 and 1 for sampling, from an id's random half.
func rollOf(bytes [16]byte) float64 {
	var low uint64
	for _, b := range bytes[8:] {
		low = low<<8 | uint64(b)
	}
	// The top 53 bits, which a float64 holds exactly.
	return float64(low>>11) / float64(uint64(1)<<53)
}

// parseTraceparent is the trace id of a W3C traceparent header, dashed as
// LaraBug writes ids, or "" when the header is not a valid one.
func parseTraceparent(header string) string {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) != 4 || parts[0] != "00" || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return ""
	}
	if parts[1] == strings.Repeat("0", 32) || parts[2] == strings.Repeat("0", 16) {
		return ""
	}
	var bytes [16]byte
	if _, err := hex.Decode(bytes[:], []byte(parts[1])); err != nil || strings.ToLower(parts[1]) != parts[1] {
		return ""
	}
	if _, err := hex.DecodeString(parts[2]); err != nil {
		return ""
	}
	return dashed(bytes)
}

// traceparent is the header that carries a trace id to another service.
func traceparent(traceID string) string {
	span := make([]byte, 8)
	random := rand.Uint64()
	for index := range span {
		span[index] = byte(random >> (8 * index))
	}
	return "00-" + strings.ReplaceAll(traceID, "-", "") + "-" + hex.EncodeToString(span) + "-01"
}
