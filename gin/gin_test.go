package larabuggin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/gin-gonic/gin"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func showOrder(c *gin.Context) {
	c.String(http.StatusOK, "order "+c.Param("id"))
}

func engine() *gin.Engine {
	e := gin.New()
	e.Use(gin.Recovery())
	e.Use(Middleware())
	e.GET("/orders/:id", showOrder)
	e.GET("/invoices/:id", func(c *gin.Context) {
		larabug.Report(c.Request.Context(), errors.New("reported by the handler"))
		c.Status(http.StatusOK)
	})
	e.POST("/payments", func(c *gin.Context) {
		_ = c.Error(errors.New("the gateway refused the payment"))
		c.AbortWithStatus(http.StatusBadGateway)
	})
	e.POST("/orders", func(c *gin.Context) {
		_ = c.Error(errors.New("the order is not valid"))
		c.AbortWithStatus(http.StatusUnprocessableEntity)
	})
	e.GET("/panic/*rest", func(*gin.Context) {
		panic("the handler panicked")
	})
	return e
}

func serve(handler http.Handler, method, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(method, target, nil))
	return recorder
}

func TestRecordsTheRouteAndHandlerGinMatched(t *testing.T) {
	server := larabugtest.Start(t)

	if got := serve(engine(), http.MethodGet, "/orders/42").Body.String(); got != "order 42" {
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
	if request["route_action"] != "github.com/LaraBug/larabug-go/gin.showOrder" {
		t.Errorf("route action: %v", request["route_action"])
	}
}

func TestLinksAnErrorReportedByTheHandler(t *testing.T) {
	server := larabugtest.Start(t)

	serve(engine(), http.MethodGet, "/invoices/7")
	server.Flush(t)

	request := server.Requests()[0]
	report := server.Reports()[0]
	if report["trace_id"] != request["trace_id"] || request["exceptions"] != float64(1) || request["route_path"] != "/invoices/{id}" {
		t.Errorf("report %v, request %v %v %v", report["trace_id"], request["trace_id"], request["exceptions"], request["route_path"])
	}
}

func TestReportsTheErrorOfA5xxAndNotOfA4xx(t *testing.T) {
	server := larabugtest.Start(t)

	serve(engine(), http.MethodPost, "/payments")
	serve(engine(), http.MethodPost, "/orders")
	server.Flush(t)

	reports := server.Reports()
	if len(reports) != 1 || reports[0]["exception"] != "the gateway refused the payment" || reports[0]["class"] != "*errors.errorString" {
		t.Fatalf("reports: %v", reports)
	}
	if reports[0]["method"] != "POST" {
		t.Errorf("method: %v", reports[0]["method"])
	}

	statuses := map[any]any{}
	for _, request := range server.Requests() {
		statuses[request["route_path"]] = request["status_code"]
		if request["route_path"] == "/payments" && request["trace_id"] != reports[0]["trace_id"] {
			t.Errorf("the report is not linked to the request")
		}
	}
	if statuses["/payments"] != float64(502) || statuses["/orders"] != float64(422) {
		t.Errorf("statuses: %v", statuses)
	}
}

func TestReportsAPanicThatGinsRecoveryTurnsIntoA500(t *testing.T) {
	server := larabugtest.Start(t)

	if code := serve(engine(), http.MethodGet, "/panic/a/b").Code; code != http.StatusInternalServerError {
		t.Errorf("status: %d", code)
	}
	server.Flush(t)

	request := server.Requests()[0]
	report := server.Reports()[0]
	if request["status_code"] != float64(500) || request["route_path"] != "/panic/{rest}" {
		t.Errorf("request: %v %v", request["status_code"], request["route_path"])
	}
	if report["class"] != "panic" || report["exception"] != "the handler panicked" || report["trace_id"] != request["trace_id"] {
		t.Errorf("report: %v %v %v", report["class"], report["exception"], report["trace_id"])
	}
	frame := report["frames"].([]any)[0].(map[string]any)
	if !strings.HasPrefix(frame["function"].(string), "github.com/LaraBug/larabug-go/gin.engine.func") {
		t.Errorf("the stack starts at %v", frame["function"])
	}
}

func TestPassesAPanicOnWithoutRecovery(t *testing.T) {
	larabugtest.Start(t)

	e := gin.New()
	e.Use(Middleware())
	e.GET("/", func(*gin.Context) { panic("nobody recovers") })

	defer func() {
		if value := recover(); value != "nobody recovers" {
			t.Errorf("the panic was not passed on: %v", value)
		}
	}()
	serve(e, http.MethodGet, "/")
}

func TestPassesThroughWhenLaraBugIsNotRunning(t *testing.T) {
	larabug.Close()

	if got := serve(engine(), http.MethodGet, "/orders/1").Body.String(); got != "order 1" {
		t.Errorf("response: %q", got)
	}
}
