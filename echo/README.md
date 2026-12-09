# LaraBug for Echo

Records the requests of an [Echo](https://echo.labstack.com) v5 server for [LaraBug](https://www.larabug.com), with the route Echo matched, and reports the errors handlers return when they end in a 5xx.

```
go get github.com/LaraBug/larabug-go/echo
```

```go
import (
	larabug "github.com/LaraBug/larabug-go"
	larabugecho "github.com/LaraBug/larabug-go/echo"
)

func main() {
	if err := larabug.Init(); err != nil {
		log.Print(err)
	}
	defer larabug.Close()

	e := echo.New()
	e.Use(middleware.Recover())
	e.Use(larabugecho.Middleware())
	e.GET("/orders/:id", showOrder)

	e.Start(":8080")
}
```

Add it after Echo's `Recover`, so it reports a panic with the stack of where it happened before `Recover` turns it into an error. A route such as `/orders/:id` is recorded as `/orders/{id}`.

An error a handler returns goes to Echo's error handler, as Echo's own request logger hands it on, and is reported when the status it leads to is a 5xx. An `echo.HTTPError` below 500, such as a 404 or a 422, is an answer and is not reported. To report an error yourself, use the request's context: `larabug.Report(c.Request().Context(), err)`.

This module is for Echo v5, the current release line. Echo v4 is in maintenance, with bug fixes until the end of 2026. On v4, wrap the SDK's `net/http` middleware with `echo.WrapMiddleware(larabug.Middleware)`; the route is then not recorded.

Everything else (configuration, errors, telemetry) is in the [SDK's README](../README.md).
