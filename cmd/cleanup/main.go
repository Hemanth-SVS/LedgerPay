package main

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/heman/ledgerpay/internal/obs"
	"github.com/heman/ledgerpay/internal/store"
)

func main() {
	ctx := context.Background()
	obs.InitLogger("cleanup")

	pool, err := store.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		slog.Error("database_connect_failed", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	idemHours := envInt("IDEMPOTENCY_TTL_HOURS", 72)
	outboxHours := envInt("OUTBOX_TTL_HOURS", 168)

	idemCutoff := time.Now().UTC().Add(-time.Duration(idemHours) * time.Hour)
	outboxCutoff := time.Now().UTC().Add(-time.Duration(outboxHours) * time.Hour)

	tag1, err := pool.Exec(ctx, `
		DELETE FROM idempotency_keys
		WHERE created_at < $1
	`, idemCutoff)
	if err != nil {
		slog.Error("cleanup_idempotency_failed", "error", err)
		os.Exit(1)
	}

	tag2, err := pool.Exec(ctx, `
		DELETE FROM outbox
		WHERE published_at IS NOT NULL AND published_at < $1
	`, outboxCutoff)
	if err != nil {
		slog.Error("cleanup_outbox_failed", "error", err)
		os.Exit(1)
	}

	slog.Info("retention_cleanup_complete",
		"idempotency_deleted", tag1.RowsAffected(),
		"outbox_deleted", tag2.RowsAffected(),
		"idempotency_ttl_hours", idemHours,
		"outbox_ttl_hours", outboxHours,
	)
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}
