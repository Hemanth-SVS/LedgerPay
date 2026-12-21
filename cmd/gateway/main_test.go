package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/heman/ledgerpay/internal/cache"
	"github.com/heman/ledgerpay/internal/obs"
)

func TestMayFailOver(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		key    string
		want   bool
	}{
		{name: "read", method: http.MethodGet, path: "/v1/summary", want: true},
		{name: "keyed transfer", method: http.MethodPost, path: "/transfers", key: "request-1", want: true},
		{name: "transfer without key", method: http.MethodPost, path: "/transfers", want: false},
		{name: "principal creation", method: http.MethodPost, path: "/v1/principals", key: "request-2", want: false},
		{name: "delete", method: http.MethodDelete, path: "/v1/mandates/1", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := &http.Request{
				Method: test.method,
				URL:    &url.URL{Path: test.path},
				Header: make(http.Header),
			}
			if test.key != "" {
				request.Header.Set("Idempotency-Key", test.key)
			}
			if got := mayFailOver(request); got != test.want {
				t.Fatalf("mayFailOver() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestRateLimitMiddleware(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	var count int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				for {
					line, err := r.ReadString('\n')
					if err != nil || !strings.HasPrefix(line, "*") {
						return
					}
					argc, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
					args := make([]string, argc)
					for i := 0; i < argc; i++ {
						hdr, _ := r.ReadString('\n')
						n, _ := strconv.Atoi(strings.TrimSpace(hdr[1:]))
						buf := make([]byte, n+2)
						_, _ = io.ReadFull(r, buf)
						args[i] = string(buf[:n])
					}
					switch strings.ToUpper(args[0]) {
					case "INCR":
						count++
						_, _ = fmt.Fprintf(conn, ":%d\r\n", count)
					case "EXPIRE":
						_, _ = fmt.Fprint(conn, ":1\r\n")
					}
				}
			}(c)
		}
	}()

	redis := cache.NewRedis("redis://" + ln.Addr().String())
	metrics := obs.NewMetrics("gateway-test")
	h := rateLimitMiddleware(redis, metrics, 2, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/summary", nil)
		req.RemoteAddr = "10.0.0.1:1234"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("req %d status = %d, want 200", i+1, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/summary", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd req status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "60" {
		t.Fatalf("expected Retry-After=60, got %q", rec.Header().Get("Retry-After"))
	}
}
