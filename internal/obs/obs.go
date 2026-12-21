package obs

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// InitLogger configures a structured JSON logger for the given service.
func InitLogger(service string) *slog.Logger {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})).With("service", service)
	slog.SetDefault(logger)
	return logger
}

// Metrics collects lightweight Prometheus-compatible counters and latency totals.
type Metrics struct {
	service     string
	mu          sync.Mutex
	httpReqs    map[string]uint64
	httpDurNs   map[string]uint64
	rateLimited atomic.Uint64
	cacheHits   atomic.Uint64
	cacheMisses atomic.Uint64
}

func NewMetrics(service string) *Metrics {
	return &Metrics{
		service:   service,
		httpReqs:  make(map[string]uint64),
		httpDurNs: make(map[string]uint64),
	}
}

func (m *Metrics) RecordHTTP(method, path string, status int, dur time.Duration) {
	if m == nil {
		return
	}
	key := fmt.Sprintf("%s|%s|%d", method, normalizePath(path), status)
	m.mu.Lock()
	m.httpReqs[key]++
	m.httpDurNs[key] += uint64(dur.Nanoseconds())
	m.mu.Unlock()
}

func (m *Metrics) IncRateLimited() {
	if m != nil {
		m.rateLimited.Add(1)
	}
}

func (m *Metrics) IncCacheHit() {
	if m != nil {
		m.cacheHits.Add(1)
	}
}

func (m *Metrics) IncCacheMiss() {
	if m != nil {
		m.cacheMisses.Add(1)
	}
}

func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

		m.mu.Lock()
		keys := make([]string, 0, len(m.httpReqs))
		for k := range m.httpReqs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		reqs := make(map[string]uint64, len(keys))
		durs := make(map[string]uint64, len(keys))
		for _, k := range keys {
			reqs[k] = m.httpReqs[k]
			durs[k] = m.httpDurNs[k]
		}
		m.mu.Unlock()

		var b strings.Builder
		b.WriteString("# HELP ledgerpay_http_requests_total Total HTTP requests handled.\n")
		b.WriteString("# TYPE ledgerpay_http_requests_total counter\n")
		for _, k := range keys {
			parts := strings.SplitN(k, "|", 3)
			fmt.Fprintf(&b, "ledgerpay_http_requests_total{service=%q,method=%q,path=%q,status=%q} %d\n",
				m.service, parts[0], parts[1], parts[2], reqs[k])
		}
		b.WriteString("# HELP ledgerpay_http_request_duration_seconds_sum Cumulative HTTP request duration in seconds.\n")
		b.WriteString("# TYPE ledgerpay_http_request_duration_seconds_sum counter\n")
		for _, k := range keys {
			parts := strings.SplitN(k, "|", 3)
			fmt.Fprintf(&b, "ledgerpay_http_request_duration_seconds_sum{service=%q,method=%q,path=%q,status=%q} %.6f\n",
				m.service, parts[0], parts[1], parts[2], float64(durs[k])/1e9)
		}
		fmt.Fprintf(&b, "# HELP ledgerpay_rate_limited_total Total requests rejected by rate limiter.\n")
		fmt.Fprintf(&b, "# TYPE ledgerpay_rate_limited_total counter\n")
		fmt.Fprintf(&b, "ledgerpay_rate_limited_total{service=%q} %d\n", m.service, m.rateLimited.Load())
		fmt.Fprintf(&b, "# HELP ledgerpay_cache_hits_total Total Redis cache hits.\n")
		fmt.Fprintf(&b, "# TYPE ledgerpay_cache_hits_total counter\n")
		fmt.Fprintf(&b, "ledgerpay_cache_hits_total{service=%q} %d\n", m.service, m.cacheHits.Load())
		fmt.Fprintf(&b, "# HELP ledgerpay_cache_misses_total Total Redis cache misses.\n")
		fmt.Fprintf(&b, "# TYPE ledgerpay_cache_misses_total counter\n")
		fmt.Fprintf(&b, "ledgerpay_cache_misses_total{service=%q} %d\n", m.service, m.cacheMisses.Load())

		_, _ = w.Write([]byte(b.String()))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Middleware adds security headers, X-Request-ID propagation, structured JSON logging, and metrics.
func Middleware(service string, metrics *Metrics, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		reqID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if reqID == "" {
			reqID = newRequestID()
		}
		w.Header().Set("X-Request-ID", reqID)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		dur := time.Since(start)
		metrics.RecordHTTP(r.Method, r.URL.Path, rec.status, dur)
		slog.Info("http_request",
			"service", service,
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", dur.Milliseconds(),
		)
	})
}

func normalizePath(p string) string {
	switch {
	case strings.HasPrefix(p, "/v1/transfers/") && strings.HasSuffix(p, "/lines"):
		return "/v1/transfers/{id}/lines"
	case strings.HasPrefix(p, "/v1/transfers/"):
		return "/v1/transfers/{id}"
	case strings.HasPrefix(p, "/v1/accounts/"):
		return "/v1/accounts/{id}"
	case strings.HasPrefix(p, "/v1/mandates/") && strings.HasSuffix(p, "/confirm"):
		return "/v1/mandates/{id}/confirm"
	case strings.HasPrefix(p, "/v1/mandates/") && strings.HasSuffix(p, "/revoke"):
		return "/v1/mandates/{id}/revoke"
	case strings.HasPrefix(p, "/v1/mandates/"):
		return "/v1/mandates/{id}"
	case strings.HasPrefix(p, "/assets/"):
		return "/assets/*"
	default:
		return p
	}
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
