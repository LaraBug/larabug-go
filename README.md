# LaraBug for Go

The LaraBug SDK for Go applications. It reports to [LaraBug](https://www.larabug.com).

This repository is being built. So far it holds the DSN, the one value an application is configured with:

```go
dsn, err := larabug.ParseDSN(os.Getenv("LB_DSN"))
```

It is the same DSN the other LaraBug SDKs use: `https://login-key:project-key@www.larabug.com/api/log`. A DSN never prints its keys, so one that ends up in a log line gives nothing away.

## Tests

```
go test -race ./...
```

Tests run on every push, on LaraBug's own runner.

## License

MIT. See [LICENSE](LICENSE).
