package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedDashboardRoutes(t *testing.T) {
	handler := (&Server{Name: "test"}).Routes()
	for _, test := range []struct {
		path        string
		contentType string
		contains    string
		status      int
	}{
		{path: "/", contentType: "text/html", contains: "LedgerPay", status: http.StatusOK},
		{path: "/assets/app.js", contentType: "text/javascript", contains: "ledgerpay.pendingTransfer", status: http.StatusOK},
		{path: "/assets/app.css", contentType: "text/css", contains: ".workspace-grid", status: http.StatusOK},
		{path: "/not-a-route", status: http.StatusNotFound},
	} {
		t.Run(test.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
			if test.contentType != "" && !strings.Contains(response.Header().Get("Content-Type"), test.contentType) {
				t.Fatalf("content type = %q, want substring %q", response.Header().Get("Content-Type"), test.contentType)
			}
			if test.contains != "" && !strings.Contains(response.Body.String(), test.contains) {
				t.Fatalf("body does not contain %q", test.contains)
			}
		})
	}
}

func TestQueryLimit(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		want    int
		wantErr bool
	}{
		{name: "default", query: "", want: 20},
		{name: "minimum", query: "?limit=1", want: 1},
		{name: "maximum", query: "?limit=50", want: 50},
		{name: "zero", query: "?limit=0", wantErr: true},
		{name: "too large", query: "?limit=51", wantErr: true},
		{name: "not a number", query: "?limit=lots", wantErr: true},
		{name: "duplicate", query: "?limit=2&limit=3", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/v1/transfers"+test.query, nil)
			got, err := queryLimit(request, 20)
			if (err != nil) != test.wantErr {
				t.Fatalf("queryLimit() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("queryLimit() = %d, want %d", got, test.want)
			}
		})
	}
}
