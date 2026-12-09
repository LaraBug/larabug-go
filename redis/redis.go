// Package larabugredis records go-redis commands that use Redis as a cache
// as LaraBug cache calls: reads as hits and misses, writes, and deletes, each
// in the request whose context ran it.
//
//	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	rdb.AddHook(larabugredis.NewHook())
//
// Only the commands a cache uses are recorded: GET, MGET, GETEX, GETDEL and
// HGET read; SET and its forms, MSET, HSET, INCR, DECR and APPEND write; DEL,
// UNLINK, HDEL and the FLUSH commands forget. Lists, sets, streams and the
// rest are not cache calls and are left out. A command run without a
// request's context belongs to no request and is not recorded either.
package larabugredis

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/redis/go-redis/v9"
)

// Option changes what the hook records.
type Option func(*hook)

// WithStore names the cache in LaraBug, "redis" by default. Give each client
// its own name when an application has several.
func WithStore(name string) Option {
	return func(h *hook) {
		if name != "" {
			h.store = name
		}
	}
}

// NewHook returns the hook to add to a go-redis client, ring or cluster
// client with AddHook.
func NewHook(options ...Option) redis.Hook {
	h := &hook{store: "redis"}
	for _, option := range options {
		option(h)
	}
	return h
}

type hook struct {
	store string
}

func (h *hook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *hook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		started := time.Now()
		err := next(ctx, cmd)
		h.record(ctx, cmd, err, started)
		return err
	}
}

func (h *hook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		started := time.Now()
		err := next(ctx, cmds)
		for _, cmd := range cmds {
			h.record(ctx, cmd, cmd.Err(), started)
		}
		return err
	}
}

// record records one command as the cache calls it makes.
func (h *hook) record(ctx context.Context, cmd redis.Cmder, err error, started time.Time) {
	args := cmd.Args()
	call := func(operation larabug.CacheOperation, key string, ttl time.Duration) {
		larabug.RecordCache(ctx, larabug.CacheCall{Operation: operation, Key: key, Store: h.store, TTL: ttl, Started: started})
	}
	// A command that failed for another reason than a missing key did not
	// reach the cache.
	if err != nil && !errors.Is(err, redis.Nil) {
		return
	}
	missed := errors.Is(err, redis.Nil)

	switch strings.ToLower(cmd.Name()) {
	case "get", "getex", "hget":
		if len(args) > 1 {
			operation := larabug.CacheHit
			if missed {
				operation = larabug.CacheMiss
			}
			call(operation, key(args, 1), 0)
		}
	case "getdel":
		if len(args) > 1 {
			operation := larabug.CacheHit
			if missed {
				operation = larabug.CacheMiss
			}
			call(operation, key(args, 1), 0)
			call(larabug.CacheForget, key(args, 1), 0)
		}
	case "mget":
		values, _ := cmd.(*redis.SliceCmd)
		for index := 1; index < len(args); index++ {
			operation := larabug.CacheMiss
			if values != nil && index-1 < len(values.Val()) && values.Val()[index-1] != nil {
				operation = larabug.CacheHit
			}
			call(operation, key(args, index), 0)
		}
	case "set":
		if len(args) > 1 {
			call(larabug.CacheWrite, key(args, 1), setTTL(args))
		}
	case "setex":
		if len(args) > 2 {
			call(larabug.CacheWrite, key(args, 1), seconds(args[2], time.Second))
		}
	case "psetex":
		if len(args) > 2 {
			call(larabug.CacheWrite, key(args, 1), seconds(args[2], time.Millisecond))
		}
	case "setnx", "getset", "hset", "hsetnx", "hmset", "incr", "incrby", "incrbyfloat", "decr", "decrby", "append":
		if len(args) > 1 {
			call(larabug.CacheWrite, key(args, 1), 0)
		}
	case "mset", "msetnx":
		for index := 1; index < len(args); index += 2 {
			call(larabug.CacheWrite, key(args, index), 0)
		}
	case "del", "unlink":
		for index := 1; index < len(args); index++ {
			call(larabug.CacheForget, key(args, index), 0)
		}
	case "hdel":
		if len(args) > 1 {
			call(larabug.CacheForget, key(args, 1), 0)
		}
	case "flushdb", "flushall":
		call(larabug.CacheForget, "*", 0)
	}
}

func key(args []any, index int) string {
	if index >= len(args) {
		return ""
	}
	switch value := args[index].(type) {
	case string:
		return value
	case []byte:
		return string(value)
	default:
		return strings.TrimSpace(strings.Trim(strings.ReplaceAll(fmtAny(value), "\n", " "), "\""))
	}
}

// setTTL is the lifetime a SET gives its value: EX seconds, PX milliseconds,
// or EXAT and PXAT as a time.
func setTTL(args []any) time.Duration {
	for index := 3; index+1 < len(args); index++ {
		switch strings.ToLower(key(args, index)) {
		case "ex":
			return seconds(args[index+1], time.Second)
		case "px":
			return seconds(args[index+1], time.Millisecond)
		case "exat":
			return time.Until(time.Unix(int64(seconds(args[index+1], time.Second)/time.Second), 0))
		case "pxat":
			return time.Until(time.UnixMilli(int64(seconds(args[index+1], time.Millisecond) / time.Millisecond)))
		}
	}
	return 0
}

func seconds(value any, unit time.Duration) time.Duration {
	switch number := value.(type) {
	case int:
		return time.Duration(number) * unit
	case int64:
		return time.Duration(number) * unit
	case time.Duration:
		return number
	}
	parsed, err := strconv.ParseInt(key([]any{value}, 0), 10, 64)
	if err != nil {
		return 0
	}
	return time.Duration(parsed) * unit
}

func fmtAny(value any) string {
	switch v := value.(type) {
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}
