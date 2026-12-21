package main

import (
	"context"
	"crypto/ed25519"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/heman/ledgerpay/internal/audit"
	"github.com/heman/ledgerpay/internal/cache"
	"github.com/heman/ledgerpay/internal/httpapi"
	"github.com/heman/ledgerpay/internal/ledger"
	"github.com/heman/ledgerpay/internal/mandate"
	"github.com/heman/ledgerpay/internal/obs"
	"github.com/heman/ledgerpay/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	name := getenv("REPLICA_NAME", "ledger")
	addr := getenv("LISTEN_ADDR", ":8080")
	obs.InitLogger(name)

	pool, err := store.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		slog.Error("database_connect_failed", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	redis := cache.NewRedis(os.Getenv("REDIS_URL"))
	if redis != nil {
		if err := redis.Ping(ctx); err != nil {
			slog.Warn("redis_unavailable_fail_open", "error", err)
		} else {
			slog.Info("redis_connected")
		}
	}

	key := mandate.KeyFromSeed(os.Getenv("MANDATE_SIGNING_SEED"))
	srv := &httpapi.Server{
		Ledger:        ledger.New(pool, key.Public().(ed25519.PublicKey)),
		Mandates:      &mandate.Store{Pool: pool, Key: key},
		Audit:         &audit.Store{Pool: pool},
		Cache:         redis,
		Metrics:       obs.NewMetrics(name),
		Auth:          httpapi.AuthConfigFromEnv(pool),
		WebhookSecret: os.Getenv("PAYIN_WEBHOOK_SECRET"),
		Name:          name,
	}
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		slog.Info("server_listening", "addr", addr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server_failed", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdown)
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
