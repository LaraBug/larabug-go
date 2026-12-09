# LaraBug for robfig/cron

Records [robfig/cron](https://github.com/robfig/cron) jobs as LaraBug scheduled task runs, with their name and cron expression, so LaraBug notices a run that failed or did not happen. See the [main README](../README.md) for setting up the SDK.

```
go get github.com/LaraBug/larabug-go/cron
```

Schedule with `Add` instead of `AddFunc`, and give each task a name:

```go
c := cron.New()
larabugcron.Add(c, "*/5 * * * *", "prune-carts", func(ctx context.Context) error {
	return carts.Prune(ctx)
})
larabugcron.Add(c, "@hourly", "import-feed", importFeed, larabugcron.WithoutOverlapping())
c.Start()
```

Each run is `ran` when the function returns nil and `failed` when it returns an error, which is reported, linked to the run. A panic is reported and recorded as a failure, and never ends the scheduler. With `WithoutOverlapping`, a run that is due while the last one still runs is skipped and recorded as `skipped`, as cron's `SkipIfStillRunning` would skip it.

The spec is sent as LaraBug's expression as you wrote it, so a spec with seconds (`cron.WithSeconds()`) or a descriptor such as `@every 1h` arrives that way. `Job` returns the same job for `c.Schedule` or a chain of your own.
