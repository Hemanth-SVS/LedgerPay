package obs

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMiddlewareAndMetrics(t *testing.T) {
	m := NewMetrics("testsvc")
	h := Middleware("testsvc", m, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/transfers", nil)
	h.ServeHTTP(rec, req)

	if rec.Header().Get("X-Request-ID") == "" {
		t.Fatal("expected X-Request-ID header")
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("expected X-Content-Type-Options=nosniff")
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("expected X-Frame-Options=DENY")
	}

	mRec := httptest.NewRecorder()
	m.Handler().ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := mRec.Body.String()
	if !strings.Contains(body, `ledgerpay_http_requests_total{service="testsvc",method="POST",path="/transfers",status="201"} 1`) {
		t.Fatalf("unexpected metrics body:\n%s", body)
	}
}
