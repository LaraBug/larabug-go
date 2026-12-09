# LaraBug for chi

Records the requests of a [chi](https://github.com/go-chi/chi) router for [LaraBug](https://www.larabug.com), with the route chi matched. It is the SDK's `net/http` middleware, with the route taken from chi's route context.

```
go get github.com/LaraBug/larabug-go/chi
```

```go
import (
	larabug "github.com/LaraBug/larabug-go"
	larabugchi "github.com/LaraBug/larabug-go/chi"
)

func main() {
	if err := larabug.Init(); err != nil {
		log.Print(err)
	}
	defer larabug.Close()

	r := chi.NewRouter()
	r.Use(larabugchi.Middleware)
	r.Get("/orders/{id}", showOrder)

	http.ListenAndServe(":8080", r)
}
```

Add it with `Use`, so it runs inside the router: chi only knows the route there. A route such as `/orders/{id:[0-9]+}` is recorded as `/orders/{id}`, and a mounted router's route is recorded whole. A panic is reported, and the request answered with a 500. With `Config.RepanicInMiddleware` set, the panic is passed on instead, to chi's `Recoverer` added before it.

Everything else (configuration, errors, telemetry) is in the [SDK's README](../README.md).
