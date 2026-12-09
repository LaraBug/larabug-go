// Package larabugecho records the requests of an Echo v5 server for LaraBug,
// with the route Echo matched, and reports the errors its handlers return
// with a 5xx.
//
// Add it after Echo's Recover middleware, so it sees a panic, with the stack
// of where it happened, before Recover turns it into an error:
//
//	e := echo.New()
//	e.Use(middleware.Recover())
//	e.Use(larabugecho.Middleware())
//	e.GET("/orders/:id", showOrder)
//
// Errors reported from a handler use the request's context:
// larabug.Report(c.Request().Context(), err).
package larabugecho

import (
	"net/http"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/labstack/echo/v5"
)

// Middleware records each request the server serves: its method, route
// (/orders/:id is recorded as /orders/{id}), status, size and duration, with
// the queries and outgoing requests made with its context.
//
// An error a handler returns is handed to Echo's HTTPErrorHandler, so the
// status it leads to is known, and reported when that status is a 5xx. It is
// then returned, as Echo's own request logger does, for the middleware
// outside; Echo's default error handler does not write a response twice. A
// panic is reported and passed on.
func Middleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			request, recording := larabug.StartRequest(c.Request())
			if recording == nil {
				return next(c)
			}
			c.SetRequest(request)

			defer func() {
				if value := recover(); value != nil {
					recording.SetRoute(c.Path())
					recording.Panicked(value)
					response, _ := echo.UnwrapResponse(c.Response())
					recording.Finish(http.StatusInternalServerError, written(response))
					panic(value)
				}
			}()

			err := next(c)
			if err != nil {
				c.Echo().HTTPErrorHandler(c, err)
			}

			response, status := echo.ResolveResponseStatus(c.Response(), err)
			if err != nil && status >= http.StatusInternalServerError {
				larabug.Report(request.Context(), err)
			}

			recording.SetRoute(c.Path())
			recording.Finish(status, written(response))

			return err
		}
	}
}

func written(response *echo.Response) int64 {
	if response == nil {
		return 0
	}
	return max(response.Size, 0)
}
