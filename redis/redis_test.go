package larabugredis

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func client(t *testing.T, options ...Option) *redis.Client {
	t.Helper()
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	rdb.AddHook(NewHook(options...))
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

// inRequest runs work with the context of a request the SDK records.
func inRequest(work func(ctx context.Context)) {
	larabug.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		work(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/profile", nil))
}

func TestRecordsHitsMissesWritesAndForgets(t *testing.T) {
	lb := larabugtest.Start(t)
	rdb := client(t)

	inRequest(func(ctx context.Context) {
		if _, err := rdb.Get(ctx, "user:8213:profile").Result(); !errors.Is(err, redis.Nil) {
			t.Errorf("get: %v", err)
		}
		rdb.Set(ctx, "user:8213:profile", "ada", time.Hour)
		rdb.Get(ctx, "user:8213:profile")
		rdb.SetEx(ctx, "session:abc", "x", 90*time.Second)
		rdb.Incr(ctx, "visits:2026-12-09")
		rdb.MGet(ctx, "user:8213:profile", "user:1:profile")
		rdb.Del(ctx, "user:8213:profile", "session:abc")
		rdb.LPush(ctx, "queue", "not a cache call")
	})
	// Outside a request: not recorded.
	rdb.Get(context.Background(), "user:8213:profile")
	lb.Flush(t)

	request := lb.Requests()[0]
	if request["cache_hits"] != float64(2) || request["cache_misses"] != float64(2) {
		t.Errorf("hits %v, misses %v", request["cache_hits"], request["cache_misses"])
	}
	var calls []string
	for _, call := range request["cache"].([]any) {
		c := call.(map[string]any)
		if c["store"] != "redis" {
			t.Errorf("store: %v", c["store"])
		}
		calls = append(calls, c["op"].(string)+" "+c["key_prefix"].(string))
	}
	want := []string{
		"miss user:{int}:profile",
		"write user:{int}:profile",
		"hit user:{int}:profile",
		"write session:abc",
		"write visits:{datetime}",
		"hit user:{int}:profile",
		"miss user:{int}:profile",
		"forget user:{int}:profile",
		"forget session:abc",
	}
	if len(calls) != len(want) {
		t.Fatalf("calls: %q", calls)
	}
	for index := range want {
		if calls[index] != want[index] {
			t.Errorf("call %d: %q, want %q", index, calls[index], want[index])
		}
	}
	write := request["cache"].([]any)[1].(map[string]any)
	if write["ttl"] != float64(3600) {
		t.Errorf("SET's ttl: %v", write["ttl"])
	}
	if setex := request["cache"].([]any)[3].(map[string]any); setex["ttl"] != float64(90) {
		t.Errorf("SETEX's ttl: %v", setex["ttl"])
	}
}

func TestRecordsAPipelineAndNamesTheStore(t *testing.T) {
	lb := larabugtest.Start(t)
	rdb := client(t, WithStore("sessions"))

	inRequest(func(ctx context.Context) {
		_, _ = rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.Set(ctx, "a", 1, 0)
			pipe.Get(ctx, "a")
			pipe.Get(ctx, "b")
			return nil
		})
	})
	lb.Flush(t)

	request := lb.Requests()[0]
	cache := request["cache"].([]any)
	if len(cache) != 3 || request["cache_hits"] != float64(1) || request["cache_misses"] != float64(1) {
		t.Errorf("cache: %v", cache)
	}
	if cache[0].(map[string]any)["store"] != "sessions" {
		t.Errorf("store: %v", cache[0])
	}
}
