package larabugchi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func router() http.Handler {
	r := chi.NewRouter()
	// RequestID copies the request, so r.Pattern never reaches the SDK's
	// request: the route has to come from chi's route context.
	r.Use(middleware.RequestID)
	r.Use(Middleware)
	r.Get("/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "order "+chi.URLParam(r, "id"))
	})
	r.Route("/invoices", func(r chi.Router) {
		r.Get("/{id:[0-9]+}", func(w http.ResponseWriter, r *http.Request) {
			larabug.Report(r.Context(), errors.New("the invoice can't be read"))
			w.WriteHeader(http.StatusInternalServerError)
		})
	})
	r.Get("/panic/{id}", func(http.ResponseWriter, *http.Request) {
		panic("the handler panicked")
	})
	return r
}

func serve(handler http.Handler, method, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(method, target, nil))
	return recorder
}

func TestRecordsTheRouteChiMatched(t *testing.T) {
	server := larabugtest.Start(t)

	if got := serve(router(), http.MethodGet, "/orders/42").Body.String(); got != "order 42" {
		t.Fatalf("response: %q", got)
	}
	server.Flush(t)

	requests := server.Requests()
	if len(requests) != 1 {
		t.Fatalf("expected one request, got %d", len(requests))
	}
	request := requests[0]
	if request["route_path"] != "/orders/{id}" || request["path"] != "/orders/42" || request["method"] != "GET" ||
		request["status_code"] != float64(200) || request["response_size"] != float64(8) {
		t.Errorf("request: %v %v %v %v %v", request["route_path"], request["path"], request["method"], request["status_code"], request["response_size"])
	}
}

func TestRecordsANestedRouteAndLinksItsError(t *testing.T) {
	server := larabugtest.Start(t)

	serve(router(), http.MethodGet, "/invoices/7")
	server.Flush(t)

	request := server.Requests()[0]
	if request["route_path"] != "/invoices/{id}" || request["status_code"] != float64(500) || request["exceptions"] != float64(1) {
		t.Errorf("request: %v %v %v", request["route_path"], request["status_code"], request["exceptions"])
	}
	report := server.Reports()[0]
	if report["trace_id"] != request["trace_id"] || report["method"] != "GET" {
		t.Errorf("report: %v %v, request %v", report["trace_id"], report["method"], request["trace_id"])
	}
}

func TestReportsAPanicWithItsRouteAndPassesItOn(t *testing.T) {
	server := larabugtest.Start(t)

	func() {
		defer func() {
			if value := recover(); value != "the handler panicked" {
				t.Errorf("the panic was not passed on: %v", value)
			}
		}()
		serve(router(), http.MethodGet, "/panic/1")
	}()
	server.Flush(t)

	request := server.Requests()[0]
	report := server.Reports()[0]
	if request["status_code"] != float64(500) || request["route_path"] != "/panic/{id}" {
		t.Errorf("request: %v %v", request["status_code"], request["route_path"])
	}
	if report["class"] != "panic" || report["trace_id"] != request["trace_id"] {
		t.Errorf("report: %v %v", report["class"], report["trace_id"])
	}
}

func TestChiRecovererOutsideTurnsThePanicIntoA500(t *testing.T) {
	server := larabugtest.Start(t)

	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(Middleware)
	r.Get("/panic", func(http.ResponseWriter, *http.Request) { panic("caught by chi") })

	if code := serve(r, http.MethodGet, "/panic").Code; code != http.StatusInternalServerError {
		t.Errorf("status: %d", code)
	}
	server.Flush(t)

	if reports := server.Reports(); len(reports) != 1 || reports[0]["exception"] != "caught by chi" {
		t.Errorf("reports: %v", reports)
	}
}
