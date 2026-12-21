package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/heman/ledgerpay/internal/store"
)

func main() {
	ctx := context.Background()
	pool, err := store.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	var drift int64
	err = pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(ABS(a.cached_balance - COALESCE(j.journal_balance, 0))), 0)
		FROM accounts a
		LEFT JOIN (
			SELECT account_id, SUM(amount) AS journal_balance
			FROM journal_lines
			GROUP BY account_id
		) j ON j.account_id = a.id
	`).Scan(&drift)
	if err != nil {
		log.Fatal(err)
	}

	var conservation int64
	err = pool.QueryRow(ctx, `SELECT COALESCE(SUM(cached_balance), 0) FROM accounts`).Scan(&conservation)
	if err != nil {
		log.Fatal(err)
	}

	var unbalancedTransfers int64
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM (
			SELECT t.id
			FROM transfers t
			LEFT JOIN journal_lines j ON j.transfer_id = t.id
			GROUP BY t.id
			HAVING COUNT(j.id) < 2 OR COALESCE(SUM(j.amount), 0) <> 0
		) invalid
	`).Scan(&unbalancedTransfers)
	if err != nil {
		log.Fatal(err)
	}

	log.Printf(
		"reconciliation_at=%s drift_paise=%d conservation_paise=%d unbalanced_transfers=%d",
		time.Now().UTC().Format(time.RFC3339), drift, conservation, unbalancedTransfers,
	)
	if drift != 0 || conservation != 0 || unbalancedTransfers != 0 {
		os.Exit(2)
	}
}
