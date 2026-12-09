# LaraBug for go-redis

Records [go-redis](https://github.com/redis/go-redis) commands that use Redis as a cache as LaraBug cache calls, inside the request whose context ran them. See the [main README](../README.md) for setting up the SDK.

```bash
go get github.com/LaraBug/larabug-go/redis
```

```go
rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
rdb.AddHook(larabugredis.NewHook())

value, err := rdb.Get(r.Context(), "user:8213:profile").Result()
```

A read (`GET`, `MGET`, `GETEX`, `GETDEL`, `HGET`) is a hit, or a miss when the key is not there. A write (`SET` and its forms, `MSET`, `HSET`, `INCR`, `DECR`, `APPEND`) is a write, with the lifetime `SET` and `SETEX` give it. A delete (`DEL`, `UNLINK`, `HDEL`, `FLUSHDB`, `FLUSHALL`) is a forget. Lists, sets, streams and other commands are not cache calls and are left out, and so is a command that failed for another reason than a missing key. Commands in a pipeline are recorded one by one.

The key goes to LaraBug as a template, with its ids, hashes, UUIDs, email addresses and dates replaced: `user:8213:profile` is `user:{int}:profile`. A request counts every hit and miss, and keeps the calls themselves, up to `LB_REQUEST_MAX_CACHE_EVENTS`, when it is sampled.

`WithStore("sessions")` names the cache in LaraBug, `redis` by default, for an application with more than one client.

The module requires go-redis v9.22 or newer, the last that builds on Go 1.24, so an application keeps whichever newer go-redis it uses.
