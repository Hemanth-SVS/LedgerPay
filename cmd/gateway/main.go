package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heman/ledgerpay/internal/cache"
	"github.com/heman/ledgerpay/internal/obs"
)

const maxRequestBody = 1 << 20
const upstreamFailureCooldown = 2 * time.Second

type ledgerUpstream struct {
	url              *url.URL
	unavailableUntil atomic.Int64
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	obs.InitLogger("gateway")
	metrics := obs.NewMetrics("gateway")
	redis := cache.NewRedis(os.Getenv("REDIS_URL"))
	rateLimitPerMin := int64(300)
	if v, err := strconv.ParseInt(os.Getenv("RATE_LIMIT_PER_MIN"), 10, 64); err == nil && v > 0 {
		rateLimitPerMin = v
	}

	raw := getenv("LEDGER_UPSTREAMS", "http://ledger-1:8080,http://ledger-2:8080,http://ledger-3:8080")
	var upstreams []*ledgerUpstream
	for _, address := range strings.Split(raw, ",") {
		address = strings.TrimSpace(address)
		target, err := url.Parse(address)
		if err != nil || target.Scheme == "" || target.Host == "" {
			slog.Error("bad_upstream", "address", address, "error", err)
			os.Exit(1)
		}
		upstreams = append(upstreams, &ledgerUpstream{url: target})
	}
	if len(upstreams) == 0 {
		slog.Error("LEDGER_UPSTREAMS must contain at least one URL")
		os.Exit(1)
	}

	var next atomic.Uint64
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 750 * time.Millisecond, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 100,
		IdleConnTimeout:     90 * time.Second,
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.Handle("GET /metrics", metrics.Handler())
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
		if err != nil {
			http.Error(w, "could not read request body", http.StatusBadRequest)
			return
		}
		if len(body) > maxRequestBody {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}

		start := int(next.Add(1)-1) % len(upstreams)
		allowFailover := mayFailOver(r)
		var failures []string
		now := time.Now().UnixNano()
		var candidates []*ledgerUpstream
		var recentlyFailed []*ledgerUpstream
		for offset := 0; offset < len(upstreams); offset++ {
			candidate := upstreams[(start+offset)%len(upstreams)]
			if candidate.unavailableUntil.Load() > now {
				recentlyFailed = append(recentlyFailed, candidate)
			} else {
				candidates = append(candidates, candidate)
			}
		}
		candidates = append(candidates, recentlyFailed...)
		for _, candidate := range candidates {
			target := *candidate.url
			target.Path = strings.TrimRight(target.Path, "/") + "/" + strings.TrimLeft(r.URL.Path, "/")
			target.RawQuery = r.URL.RawQuery
			out, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
			if err != nil {
				http.Error(w, "could not create upstream request", http.StatusBadGateway)
				return
			}
			out.Header = r.Header.Clone()
			for key := range out.Header {
				if isHopByHopHeader(key) {
					out.Header.Del(key)
				}
			}
			out.Host = target.Host
			resp, err := client.Do(out)
			if err != nil {
				candidate.unavailableUntil.Store(time.Now().Add(upstreamFailureCooldown).UnixNano())
				failures = append(failures, candidate.url.Host+": "+err.Error())
				if !allowFailover {
					break
				}
				continue
			}
			candidate.unavailableUntil.Store(0)
			copyResponse(w, resp)
			return
		}

		slog.Error("all_ledger_replicas_unavailable", "failures", strings.Join(failures, "; "))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "all ledger replicas unavailable"})
	})

	handler := obs.Middleware("gateway", metrics, rateLimitMiddleware(redis, metrics, rateLimitPerMin, mux))
	addr := getenv("LISTEN_ADDR", ":8080")
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		slog.Info("gateway_listening", "addr", addr, "replicas", len(upstreams))
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("gateway_failed", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdown)
}

func mayFailOver(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	case http.MethodPost:
		return r.URL.Path == "/transfers" && strings.TrimSpace(r.Header.Get("Idempotency-Key")) != ""
	default:
		return false
	}
}

func copyResponse(w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close()
	for key, values := range resp.Header {
		if isHopByHopHeader(key) {
			continue
		}
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func isHopByHopHeader(key string) bool {
	switch strings.ToLower(key) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func rateLimitMiddleware(redis *cache.Redis, metrics *obs.Metrics, limitPerMin int64, next http.Handler) http.Handler {
	if redis == nil || limitPerMin <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" || strings.HasPrefix(r.URL.Path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}
		clientIP := r.RemoteAddr
		if fwd := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); fwd != "" {
			clientIP = strings.TrimSpace(strings.Split(fwd, ",")[0])
		} else if host, _, err := net.SplitHostPort(clientIP); err == nil {
			clientIP = host
		}
		bucket := time.Now().UTC().Unix() / 60
		key := fmt.Sprintf("ledgerpay:rl:%s:%d", clientIP, bucket)
		allowed, remaining, err := redis.AllowRateLimit(r.Context(), key, limitPerMin, time.Minute)
		if err == nil {
			w.Header().Set("X-RateLimit-Limit", strconv.FormatInt(limitPerMin, 10))
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(remaining, 10))
		}
		if !allowed {
			metrics.IncRateLimited()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}
