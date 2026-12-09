# LaraBug for asynq

Records [asynq](https://github.com/hibiken/asynq) tasks as LaraBug job attempts, and links each task to the request or job that queued it. See the [main README](../README.md) for setting up the SDK.

```
go get github.com/LaraBug/larabug-go/asynq
```

On the worker, add the middleware to the ServeMux:

```go
mux := asynq.NewServeMux()
mux.Use(larabugasynq.Middleware())
mux.HandleFunc("email:send", sendEmail)
```

Each task is an attempt of a job named by its type. It is `completed` when the handler returns nil, `released` when asynq will retry it, and `failed` when it will not (its last retry, `asynq.SkipRetry` or `asynq.RevokeTask`). A handler's error is reported, linked to the attempt. A panic is reported and passed on to asynq, which recovers it.

Where tasks are queued, make them with `NewTask` and the context of the request or job that queues them:

```go
task := larabugasynq.NewTask(r.Context(), "email:send", payload, asynq.Queue("mail"))
client.EnqueueContext(r.Context(), task)
```

The request's trace id travels in the task's `larabug_parent_trace_id` header, so LaraBug shows the job with the request, and the request counts it as a job it queued. `NewTaskWithHeaders` does the same for a task with headers of its own. A task made with `asynq.NewTask` is recorded too, without its parent: asynq gives no way to add a header to it afterwards without losing its options.
