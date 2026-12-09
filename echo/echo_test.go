package larabugecho

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
)

func server() *echo.Echo {
	e := echo.New()
	e.Use(middleware.Recover())
	e.Use(Middleware())
	e.GET("/orders/:id", func(c *echo.Context) error {
		return c.String(http.StatusOK, "order "+c.Param("id"))
	})
	e.GET("/invoices/:id", func(c *echo.Context) error {
		larabug.Report(c.Request().Context(), errors.New("reported by the handler"))
		return c.NoContent(http.StatusOK)
	})
	e.POST("/payments", func(*echo.Context) error {
		return errors.New("the gateway refused the payment")
	})
	e.POST("/orders", func(*echo.Context) error {
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "the order is not valid")
	})
	e.GET("/panic/*", func(*echo.Context) error {
		panic("the handler panicked")
	})
	return e
}

func serve(handler http.Handler, method, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(method, target, nil))
	return recorder
}

func TestRecordsTheRouteEchoMatched(t *testing.T) {
	lb := larabugtest.Start(t)

	if got := serve(server(), http.MethodGet, "/orders/42").Body.String(); got != "order 42" {
		t.Fatalf("response: %q", got)
	}
	lb.Flush(t)

	requests := lb.Requests()
	if len(requests) != 1 {
		t.Fatalf("expected one request, got %d", len(requests))
	}
	request := requests[0]
	if request["route_path"] != "/orders/{id}" || request["path"] != "/orders/42" || request["method"] != "GET" ||
		request["status_code"] != float64(200) || request["response_size"] != float64(8) {
		t.Errorf("request: %v %v %v %v %v", request["route_path"], request["path"], request["method"], request["status_code"], request["response_size"])
	}
}

func TestLinksAnErrorReportedByTheHandler(t *testing.T) {
	lb := larabugtest.Start(t)

	serve(server(), http.MethodGet, "/invoices/7")
	lb.Flush(t)

	request := lb.Requests()[0]
	report := lb.Reports()[0]
	if report["trace_id"] != request["trace_id"] || request["exceptions"] != float64(1) || request["route_path"] != "/invoices/{id}" {
		t.Errorf("report %v, request %v %v %v", report["trace_id"], request["trace_id"], request["exceptions"], request["route_path"])
	}
}

func TestReportsAReturnedErrorThatEndsInA5xxAndNotA4xx(t *testing.T) {
	lb := larabugtest.Start(t)

	payment := serve(server(), http.MethodPost, "/payments")
	order := serve(server(), http.MethodPost, "/orders")
	lb.Flush(t)

	// Echo's error handler wrote each response once.
	if payment.Code != http.StatusInternalServerError || strings.Count(payment.Body.String(), "message") != 1 {
		t.Errorf("payment response: %d %q", payment.Code, payment.Body.String())
	}
	if order.Code != http.StatusUnprocessableEntity {
		t.Errorf("order response: %d", order.Code)
	}

	reports := lb.Reports()
	if len(reports) != 1 || reports[0]["exception"] != "the gateway refused the payment" {
		t.Fatalf("reports: %v", reports)
	}

	statuses := map[any]any{}
	for _, request := range lb.Requests() {
		statuses[request["route_path"]] = request["status_code"]
		if request["route_path"] == "/payments" && request["trace_id"] != reports[0]["trace_id"] {
			t.Error("the report is not linked to the request")
		}
	}
	if statuses["/payments"] != float64(500) || statuses["/orders"] != float64(422) {
		t.Errorf("statuses: %v", statuses)
	}
}

func TestReportsAPanicThatEchosRecoverTurnsIntoA500(t *testing.T) {
	lb := larabugtest.Start(t)

	if code := serve(server(), http.MethodGet, "/panic/a/b").Code; code != http.StatusInternalServerError {
		t.Errorf("status: %d", code)
	}
	lb.Flush(t)

	request := lb.Requests()[0]
	reports := lb.Reports()
	if len(reports) != 1 {
		t.Fatalf("expected the panic once, got %d reports", len(reports))
	}
	report := reports[0]
	if request["status_code"] != float64(500) || request["route_path"] != "/panic/*" {
		t.Errorf("request: %v %v", request["status_code"], request["route_path"])
	}
	if report["class"] != "panic" || report["exception"] != "the handler panicked" || report["trace_id"] != request["trace_id"] {
		t.Errorf("report: %v %v %v", report["class"], report["exception"], report["trace_id"])
	}
	frame := report["frames"].([]any)[0].(map[string]any)
	if !strings.HasPrefix(frame["function"].(string), "github.com/LaraBug/larabug-go/echo.server.func") {
		t.Errorf("the stack starts at %v", frame["function"])
	}
}

func TestPassesAPanicOnWithoutRecover(t *testing.T) {
	larabugtest.Start(t)

	e := echo.New()
	e.Use(Middleware())
	e.GET("/", func(*echo.Context) error { panic("nobody recovers") })

	defer func() {
		if value := recover(); value != "nobody recovers" {
			t.Errorf("the panic was not passed on: %v", value)
		}
	}()
	serve(e, http.MethodGet, "/")
}

func TestPassesThroughWhenLaraBugIsNotRunning(t *testing.T) {
	larabug.Close()

	if got := serve(server(), http.MethodGet, "/orders/1").Body.String(); got != "order 1" {
		t.Errorf("response: %q", got)
	}
}
