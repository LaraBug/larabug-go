// Package larabuggin records the requests of a gin engine for LaraBug, with
// the route gin matched and the handler that served it.
//
// Add it after gin's own Recovery middleware, so it sees a panic before
// Recovery turns it into a 500:
//
//	engine := gin.Default() // Logger and Recovery
//	engine.Use(larabuggin.Middleware())
//	engine.GET("/orders/:id", showOrder)
//
// Errors reported from a handler should use the request's context,
// larabug.Report(c.Request.Context(), err). A *gin.Context only carries it
// when the engine's ContextWithFallback is on.
package larabuggin

import (
	"net/http"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/gin-gonic/gin"
)

// Middleware records each request the engine serves: its method, route
// (/orders/:id is recorded as /orders/{id}), status, size and duration, and
// the handler that served it, with the queries and outgoing requests made
// with its context. When the response is a 5xx and the handlers added errors
// with c.Error, the last one is reported. A panic is reported and passed on.
func Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		request, recording := larabug.StartRequest(c.Request)
		if recording == nil {
			c.Next()
			return
		}
		c.Request = request

		defer func() {
			if value := recover(); value != nil {
				recording.SetRoute(c.FullPath())
				recording.SetRouteAction(c.HandlerName())
				recording.Panicked(value)
				recording.Finish(http.StatusInternalServerError, size(c))
				panic(value)
			}
		}()

		c.Next()

		status := c.Writer.Status()
		if status >= http.StatusInternalServerError {
			if last := c.Errors.Last(); last != nil && last.Err != nil {
				larabug.Report(c.Request.Context(), last.Err)
			}
		}

		recording.SetRoute(c.FullPath())
		recording.SetRouteAction(c.HandlerName())
		recording.Finish(status, size(c))
	}
}

// size is the bytes written, which gin says is -1 before anything is.
func size(c *gin.Context) int64 {
	return int64(max(c.Writer.Size(), 0))
}
