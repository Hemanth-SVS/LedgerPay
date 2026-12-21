package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"

	"github.com/google/uuid"
	"github.com/heman/ledgerpay/internal/store"
	"github.com/jackc/pgx/v5"
)

func main() {
	ctx := context.Background()
	n := 10000
	if v := os.Getenv("ACCOUNT_COUNT"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			n = parsed
		} else {
			log.Fatalf("invalid ACCOUNT_COUNT %q", v)
		}
	}
	opening := int64(100_000) // ₹1000.00 in paise
	if v := os.Getenv("OPENING_BALANCE"); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			opening = parsed
		} else {
			log.Fatalf("invalid OPENING_BALANCE %q", v)
		}
	}
	if n <= 0 || n > 1_000_000 {
		log.Fatalf("ACCOUNT_COUNT must be between 1 and 1000000")
	}
	if opening <= 0 || opening > math.MaxInt64/int64(n) {
		log.Fatalf("OPENING_BALANCE must be positive and treasury total must fit in BIGINT")
	}

	pool, err := store.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `LOCK TABLE accounts IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		log.Fatal(err)
	}
	var existing int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM accounts`).Scan(&existing); err != nil {
		log.Fatal(err)
	}
	if existing != 0 {
		log.Printf("database already contains %d accounts; seed skipped to preserve ledger history", existing)
		return
	}

	// Account 0 is the treasury. Customer openings are credits; the treasury
	// debit makes the journal sum to zero, so drift and conservation start at 0.
	rows := make([][]any, 0, n+1)
	rows = append(rows, []any{int64(0), -opening * int64(n), int64(0)})
	for i := 1; i <= n; i++ {
		rows = append(rows, []any{int64(i), opening, int64(0)})
	}
	if _, err = tx.CopyFrom(ctx,
		pgx.Identifier{"accounts"},
		[]string{"id", "cached_balance", "overdraft_limit"},
		pgx.CopyFromRows(rows),
	); err != nil {
		log.Fatal(err)
	}

	transferID := uuid.New()
	if _, err = tx.Exec(ctx, `INSERT INTO transfers (id, status) VALUES ($1, 'committed')`, transferID); err != nil {
		log.Fatal(err)
	}
	lines := make([][]any, 0, n+1)
	lines = append(lines, []any{transferID, int64(0), -opening * int64(n)})
	for i := 1; i <= n; i++ {
		lines = append(lines, []any{transferID, int64(i), opening})
	}
	if _, err = tx.CopyFrom(ctx,
		pgx.Identifier{"journal_lines"},
		[]string{"transfer_id", "account_id", "amount"},
		pgx.CopyFromRows(lines),
	); err != nil {
		log.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("seeded %d accounts with opening_balance=%d paise; treasury account 0 offsets them\n", n, opening)
}
