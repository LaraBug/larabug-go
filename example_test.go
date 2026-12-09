package larabug_test

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"

	larabug "github.com/LaraBug/larabug-go"
)

func Example() {
	if err := larabug.Init(); err != nil {
		log.Print(err)
	}
	defer larabug.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := ship(r.Context(), r.PathValue("id")); err != nil {
			larabug.Report(r.Context(), err)
			http.Error(w, "the order could not be shipped", http.StatusInternalServerError)
		}
	})

	server := &http.Server{Addr: ":8080", Handler: larabug.Middleware(mux)}
	_ = server // server.ListenAndServe()
}

func ExampleInit() {
	err := larabug.Init(func(config *larabug.Config) {
		config.Release = "1.4.2"
		config.Telemetry.RequestSampleRate = 0.25
		config.Telemetry.LogsLevel = slog.LevelWarn
	})
	if err != nil {
		log.Print(err)
	}
	defer larabug.Close()
}

func ExampleRecover() {
	go func() {
		defer larabug.Recover()
		work()
	}()
}

func ExampleWithFingerprint() {
	err := errors.New("the payment gateway timed out after 31s")
	larabug.Report(context.Background(), larabug.WithFingerprint(err, "payment-gateway-timeout"))
}

func ExampleWithUser() {
	identify := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if id := r.Header.Get("X-User-Id"); id != "" {
				r = r.WithContext(larabug.WithUser(r.Context(), larabug.User{"id": id}))
			}
			next.ServeHTTP(w, r)
		})
	}
	_ = larabug.Middleware(identify(http.NewServeMux()))
}

func ExampleOpen() {
	db, err := larabug.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Print(err)
		return
	}
	defer db.Close()
}

func ExampleNewLogHandler() {
	logger := slog.New(larabug.NewLogHandler(slog.NewJSONHandler(os.Stderr, nil)))
	slog.SetDefault(logger)
}

func ExampleRunJob() {
	ctx := context.Background()
	// Where the job is queued, inside a request:
	parent := larabug.JobQueued(ctx)

	// Where it runs:
	_ = larabug.RunJob(ctx, larabug.Job{
		Name:          "email:send",
		ID:            "01a2",
		Queue:         "mail",
		Attempt:       1,
		MaxTries:      5,
		ParentTraceID: parent,
	}, func(ctx context.Context) error {
		return send(ctx)
	})
}

func ExampleRunTask() {
	_ = larabug.RunTask(context.Background(), larabug.Task{Name: "prune-carts", Expression: "*/5 * * * *"}, func(ctx context.Context) error {
		return prune(ctx)
	})
}

func ExampleSendTestReport() {
	if err := larabug.Init(); err != nil {
		log.Print(err)
	}
	defer larabug.Close()

	result := larabug.SendTestReport(context.Background())
	if !result.OK() {
		log.Print(result)
	}
}

func ship(context.Context, string) error { return nil }
func work()                              {}
func send(context.Context) error         { return nil }
func prune(context.Context) error        { return nil }
