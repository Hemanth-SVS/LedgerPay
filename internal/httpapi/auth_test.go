package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAuthMiddleware(t *testing.T) {
	cfg := &AuthConfig{Keys: map[string]string{"secret-token": "agent"}}
	protected := withAuth(cfg, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Public paths bypass auth.
	for _, p := range []string{"/", "/healthz", "/metrics", "/assets/app.js"} {
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("public path %s status = %d, want 200", p, rec.Code)
		}
	}

	// Missing token -> 401.
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/summary", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing key status = %d, want 401", rec.Code)
	}

	// Valid Bearer token -> 200.
	req := httptest.NewRequest(http.MethodGet, "/v1/summary", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid bearer status = %d, want 200", rec.Code)
	}

	// Valid X-API-Key -> 200.
	req2 := httptest.NewRequest(http.MethodPost, "/transfers", nil)
	req2.Header.Set("X-API-Key", "secret-token")
	rec2 := httptest.NewRecorder()
	protected.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("valid x-api-key status = %d, want 200", rec2.Code)
	}
}
