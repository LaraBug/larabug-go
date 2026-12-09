# LaraBug for gin

Records the requests of a [gin](https://github.com/gin-gonic/gin) engine for [LaraBug](https://www.larabug.com), with the route gin matched and the handler that served it, and reports the error of a request that ends in a 5xx.

```
go get github.com/LaraBug/larabug-go/gin
```

```go
import (
	larabug "github.com/LaraBug/larabug-go"
	larabuggin "github.com/LaraBug/larabug-go/gin"
)

func main() {
	if err := larabug.Init(); err != nil {
		log.Print(err)
	}
	defer larabug.Close()

	engine := gin.Default()
	engine.Use(larabuggin.Middleware())
	engine.GET("/orders/:id", showOrder)

	engine.Run(":8080")
}
```

Add it after gin's `Recovery` (which `gin.Default` adds), so it reports a panic with the stack of where it happened before `Recovery` answers with a 500. A route such as `/orders/:id` is recorded as `/orders/{id}`.

When a request ends in a 5xx, the last error a handler added with `c.Error` is reported, linked to the request. To report an error yourself, use the request's context: `larabug.Report(c.Request.Context(), err)`. A `*gin.Context` only carries LaraBug's context when the engine's `ContextWithFallback` is on.

Everything else (configuration, errors, telemetry) is in the [SDK's README](../README.md).
