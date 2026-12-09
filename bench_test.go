package larabug

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// What one request costs the goroutine that serves it: go test -bench . -benchmem
// The SDK's own goroutine is not in these numbers; internal/bench measures
// the whole process.
func BenchmarkRequest(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()

	for _, mode := range []string{"none", "off", "sampled", "every"} {
		b.Run(mode, func(b *testing.B) {
			fake := newFakeLaraBug(b)
			Close()
			var db *sql.DB
			client := &http.Client{}
			if mode == "none" {
				db = sql.OpenDB(connectorFor{fakeDriver{db: &fakeDB{}}})
			} else {
				config := defaultConfig()
				config.DSN = fake.dsn()
				config.CVEScan = CVEScanOff
				config.Telemetry.Enabled = mode != "off"
				if mode == "every" {
					config.Telemetry.RequestSampleRate = 1
				}
				if err := start(config.normalised()); err != nil {
					b.Fatal(err)
				}
				defer Close()
				db = OpenDB(connectorFor{fakeDriver{db: &fakeDB{}}}, "mysql")
				client.Transport = Transport(nil)
			}

			mux := http.NewServeMux()
			mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
				for range 11 {
					var id int
					_ = db.QueryRowContext(r.Context(), "select quantity from order_lines where order_id = ?", 1).Scan(&id)
				}
				request, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream.URL, nil)
				if response, err := client.Do(request); err == nil {
					_, _ = io.Copy(io.Discard, response.Body)
					response.Body.Close()
				}
				_, _ = io.WriteString(w, "ok")
			})
			var handler http.Handler = mux
			if mode != "none" {
				handler = Middleware(mux)
			}

			request := httptest.NewRequest(http.MethodGet, "/orders/7", nil).WithContext(context.Background())
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}
			b.StopTimer()
			Flush(5 * time.Second)
		})
	}
}
