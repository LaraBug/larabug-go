# LaraBug for river

Records [river](https://github.com/riverqueue/river) jobs as LaraBug job attempts, and links each job to the request or job that inserted it. See the [main README](../README.md) for setting up the SDK.

```
go get github.com/LaraBug/larabug-go/river
```

Add the middleware to the client's configuration:

```go
client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
	Middleware: []rivertype.Middleware{larabugriver.New()},
	Queues:     map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 100}},
	Workers:    workers,
})
```

It works on both sides. Where jobs are inserted with a request's or a job's context (`client.Insert(r.Context(), args, nil)`), it puts that work's trace id in the job's metadata under `larabug_parent_trace_id`, so LaraBug shows the job with the request, and the request counts it as a job it queued. Your own metadata is kept.

Where jobs are worked, each attempt is a job named by its kind. It is `completed` when the worker returns nil, `released` when river will work it again (a retry, or `river.JobSnooze`), and `failed` when it will not (its last attempt, or `river.JobCancel`). A worker's error is reported, linked to the attempt. A panic is reported and passed on to river, which recovers it.
