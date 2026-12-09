//go:build unix

package larabug

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What the SDK's own work costs a request, without a network to measure:
//
//	go test -run=NONE -bench=Request -count=5
//
// The route runs eleven queries on an in-memory driver and makes one
// outgoing request to an in-memory transport, and the SDK posts its batches
// to an in-memory LaraBug. cpu-µs/request is the process's CPU time per
// request, user and system, which includes the SDK's own goroutine; the posts
// are flushed before it is read. internal/bench measures a real server.
func BenchmarkRequest(b *testing.B) {
	for _, mode := range []string{"none", "off", "sampled", "every"} {
		b.Run(mode, func(b *testing.B) {
			Close()
			var db *sql.DB
			client := &http.Client{Transport: answering{}}
			if mode == "none" {
				db = sql.OpenDB(connectorFor{fakeDriver{db: &fakeDB{}}})
			} else {
				config := defaultConfig()
				config.DSN = "http://login:project@larabug.test/api/log"
				config.CVEScan = CVEScanOff
				config.HTTPClient = &http.Client{Transport: answering{}}
				config.Telemetry.Enabled = mode != "off"
				if mode == "every" {
					config.Telemetry.RequestSampleRate = 1
				}
				if err := start(config.normalised()); err != nil {
					b.Fatal(err)
				}
				defer Close()
				db = OpenDB(connectorFor{fakeDriver{db: &fakeDB{}}}, "mysql")
				client.Transport = Transport(answering{})
			}

			mux := http.NewServeMux()
			mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
				for range 11 {
					var quantity int
					_ = db.QueryRowContext(r.Context(), "select quantity from order_lines where order_id = ?", r.PathValue("id")).Scan(&quantity)
				}
				request, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://stock.test/items/7", nil)
				if response, err := client.Do(request); err == nil {
					response.Body.Close()
				}
				_, _ = io.WriteString(w, "ok")
			})
			var handler http.Handler = mux
			if mode != "none" {
				handler = Middleware(mux)
			}

			request := httptest.NewRequest(http.MethodGet, "/orders/7", nil)
			b.ReportAllocs()
			before := cpuTime()
			for b.Loop() {
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}
			Flush(10 * time.Second)
			b.ReportMetric(float64((cpuTime()-before).Microseconds())/float64(b.N), "cpu-µs/request")
		})
	}
}

// answering is an HTTP transport that answers every request with 200 at
// once, and reads what was sent, as a server would.
type answering struct{}

func (answering) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil {
		_, _ = io.Copy(io.Discard, request.Body)
		request.Body.Close()
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: request}, nil
}

func cpuTime() time.Duration {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
