// Package larabugchi records the requests of a chi router for LaraBug, with
// the route pattern chi matched.
//
// Add it to the router with Use, so it runs inside chi's routing:
//
//	r := chi.NewRouter()
//	r.Use(larabugchi.Middleware)
//	r.Get("/orders/{id}", showOrder)
//
// It is larabug.Middleware with the route taken from chi's route context,
// which keeps the whole pattern of nested routers and mounted subrouters,
// and survives middleware that copies the request. Wrapped around the router
// from outside, it cannot see the route, since chi's route context only
// lives inside the router.
package larabugchi

import (
	"net/http"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/go-chi/chi/v5"
)

// Middleware records each request the router serves, as larabug.Middleware
// does, with chi's route pattern as its route. A parameter written with a
// regular expression ({id:[0-9]+}) is recorded by its name ({id}).
func Middleware(next http.Handler) http.Handler {
	return larabug.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Deferred, so a request that panics has its route too.
		defer setRoute(r)
		next.ServeHTTP(w, r)
	}))
}

func setRoute(r *http.Request) {
	if routeContext := chi.RouteContext(r.Context()); routeContext != nil {
		if pattern := routeContext.RoutePattern(); pattern != "" {
			larabug.SetRoute(r.Context(), pattern)
		}
	}
}
