//go:build unix

// Command bench measures what the SDK costs an application, as the Rust
// SDK's README measures it: the CPU time of the application's process, user
// and system, which includes the SDK's own goroutines, for the same load with
// and without telemetry.
//
// Three processes, so only the application's work is counted: a stand in for
// LaraBug and for the service the application calls (it answers and throws
// away what it gets), the application, and this one, which sends the load and
// reads the application's CPU time before and after.
//
//	go run ./internal/bench
//
// Each round runs every mode in turn, and the table has each mode's median,
// since a laptop's CPU time for the same work varies from run to run.
//
// The application serves GET /orders/{id}: eleven queries (an N+1 of ten on
// an in-memory database driver), one outgoing request, and a JSON answer.
package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	larabug "github.com/LaraBug/larabug-go"
)

func main() {
	role := flag.String("role", "run", "run, server or app")
	mode := flag.String("mode", "", "the app's mode")
	server := flag.String("server", "", "the server's address")
	requests := flag.Int("requests", 20_000, "requests per round")
	concurrency := flag.Int("concurrency", 8, "requests at once")
	rounds := flag.Int("rounds", 5, "rounds per mode")
	flag.Parse()

	switch *role {
	case "server":
		serve()
	case "app":
		app(*mode, *server)
	default:
		measure(*requests, *concurrency, *rounds)
	}
}

// serve is LaraBug and the called service: it answers everything at once.
func serve() {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	fmt.Println(listener.Addr().String())
	_ = http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
}

var modes = []string{"none", "off", "sampled", "every"}

var modeNames = map[string]string{
	"none":    "Without the SDK",
	"off":     "The SDK, telemetry off (LB_TELEMETRY=false)",
	"sampled": "Telemetry on, one request in ten (the default)",
	"every":   "Telemetry on, every request sent",
}

// app is the application under measure.
func app(mode, server string) {
	db := openDB(mode)
	// Enough idle connections for the load, so every mode reuses them and
	// none measures the cost of opening connections.
	upstream := &http.Transport{MaxIdleConns: 100, MaxIdleConnsPerHost: 100}
	client := &http.Client{Transport: upstream}

	if mode != "none" {
		err := larabug.Init(func(config *larabug.Config) {
			config.DSN = "http://login:project@" + server + "/api/log"
			config.Environment = "production"
			config.Environments = []string{"production"}
			config.CVEScan = larabug.CVEScanOff
			config.Telemetry.Enabled = mode != "off"
			if mode == "every" {
				config.Telemetry.RequestSampleRate = 1
			}
		})
		if err != nil {
			panic(err)
		}
		client.Transport = larabug.Transport(upstream)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var customer int
		_ = db.QueryRowContext(ctx, "select customer_id from orders where id = ?", r.PathValue("id")).Scan(&customer)
		lines := make([]int, 0, 10)
		for line := range 10 {
			var quantity int
			_ = db.QueryRowContext(ctx, "select quantity from order_lines where order_id = ? and line = ?", r.PathValue("id"), line).Scan(&quantity)
			lines = append(lines, quantity)
		}
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+server+"/stock", nil)
		if response, err := client.Do(request); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": r.PathValue("id"), "customer": customer, "lines": lines})
	})
	profiling := false
	mux.HandleFunc("GET /_usage", func(w http.ResponseWriter, _ *http.Request) {
		// BENCH_PROFILE=file profiles the application between the two reads.
		if path := os.Getenv("BENCH_PROFILE"); path != "" {
			if !profiling {
				file, _ := os.Create(path + "." + mode)
				_ = pprof.StartCPUProfile(file)
				profiling = true
			} else {
				pprof.StopCPUProfile()
			}
		}
		larabug.Flush(5 * time.Second)
		runtime.GC()
		var usage syscall.Rusage
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		_ = json.NewEncoder(w).Encode(map[string]int64{
			"cpu_us":  usage.Utime.Nano()/1000 + usage.Stime.Nano()/1000,
			"heap_kb": int64(memory.HeapInuse / 1024),
			"sys_kb":  int64(memory.Sys / 1024),
		})
	})

	var handler http.Handler = mux
	if mode != "none" {
		handler = larabug.Middleware(mux)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	fmt.Println(listener.Addr().String())
	_ = http.Serve(listener, handler)
}

type usage struct {
	CPU  int64 `json:"cpu_us"`
	Heap int64 `json:"heap_kb"`
	Sys  int64 `json:"sys_kb"`
}

type result struct {
	cpuPerRequest float64 // microseconds
	heapKB        int64
}

func measure(requests, concurrency, rounds int) {
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	server, stopServer := spawn(self, "-role=server")
	defer stopServer()

	results := map[string][]result{}
	for round := range rounds {
		for _, mode := range modes {
			address, stop := spawn(self, "-role=app", "-mode="+mode, "-server="+server)
			load(address, 500, concurrency) // warm up
			before := readUsage(address)
			load(address, requests, concurrency)
			after := readUsage(address)
			stop()

			results[mode] = append(results[mode], result{
				cpuPerRequest: float64(after.CPU-before.CPU) / float64(requests),
				heapKB:        after.Heap,
			})
			fmt.Fprintf(os.Stderr, "round %d, %s: %.1f µs per request\n", round+1, mode, results[mode][len(results[mode])-1].cpuPerRequest)
		}
	}

	fmt.Printf("\n%d requests at a concurrency of %d, %d rounds, %s on %s/%s, %d CPUs\n\n",
		requests, concurrency, rounds, runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	fmt.Println("| | CPU per request, median | Rounds ranged from | Added by the SDK | Heap in use after the run |")
	fmt.Println("| --- | --- | --- | --- | --- |")
	baseline, _, _ := median(results["none"], func(r result) float64 { return r.cpuPerRequest })
	for _, mode := range modes {
		cpu, low, high := median(results[mode], func(r result) float64 { return r.cpuPerRequest })
		heap, _, _ := median(results[mode], func(r result) float64 { return float64(r.heapKB) })
		added := "the baseline"
		if mode != "none" {
			added = fmt.Sprintf("%+.0f µs", cpu-baseline)
		}
		fmt.Printf("| %s | %.0f µs | %.0f to %.0f µs | %s | %.1f MB |\n", modeNames[mode], cpu, low, high, added, heap/1024)
	}
}

// median is the middle of the rounds, and the lowest and highest.
func median(results []result, value func(result) float64) (float64, float64, float64) {
	values := make([]float64, len(results))
	for index, r := range results {
		values[index] = value(r)
	}
	sort.Float64s(values)
	middle := values[len(values)/2]
	if len(values)%2 == 0 {
		middle = (values[len(values)/2-1] + values[len(values)/2]) / 2
	}
	return middle, values[0], values[len(values)-1]
}

// spawn starts this binary in another role and reads the address it prints.
func spawn(self string, args ...string) (string, func()) {
	command := exec.Command(self, args...)
	command.Stderr = os.Stderr
	output, err := command.StdoutPipe()
	if err != nil {
		panic(err)
	}
	if err := command.Start(); err != nil {
		panic(err)
	}
	line := make([]byte, 64)
	n, err := output.Read(line)
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(line[:n])), func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	}
}

var loadClient = &http.Client{Transport: &http.Transport{MaxIdleConns: 100, MaxIdleConnsPerHost: 100}}

func readUsage(address string) usage {
	response, err := loadClient.Get("http://" + address + "/_usage")
	if err != nil {
		panic(err)
	}
	defer response.Body.Close()
	var u usage
	_ = json.NewDecoder(response.Body).Decode(&u)
	return u
}

func load(address string, requests, concurrency int) {
	client := loadClient
	var next atomic.Int64
	var wait sync.WaitGroup
	for range concurrency {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for {
				n := next.Add(1)
				if n > int64(requests) {
					return
				}
				response, err := client.Get(fmt.Sprintf("http://%s/orders/%d", address, n%500))
				if err != nil {
					panic(err)
				}
				_, _ = io.Copy(io.Discard, response.Body)
				response.Body.Close()
			}
		}()
	}
	wait.Wait()
}

// An in-memory database driver that answers every query with one row, so
// the measure is the SDK and not a database.

func openDB(mode string) *sql.DB {
	if mode == "none" {
		return sql.OpenDB(connector{})
	}
	return larabug.OpenDB(connector{}, "mysql")
}

type connector struct{}

func (connector) Connect(context.Context) (driver.Conn, error) { return conn{}, nil }
func (connector) Driver() driver.Driver                        { return memoryDriver{} }

type memoryDriver struct{}

func (memoryDriver) Open(string) (driver.Conn, error) { return conn{}, nil }

type conn struct{}

func (conn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (conn) Close() error                        { return nil }
func (conn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (conn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &rows{}, nil
}

type rows struct{ done bool }

func (*rows) Columns() []string { return []string{"value"} }
func (*rows) Close() error      { return nil }
func (r *rows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = int64(3)
	return nil
}
