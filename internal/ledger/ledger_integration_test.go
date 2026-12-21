package ledger

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/heman/ledgerpay/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTransferConcurrentSameIdempotencyKey(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run the Postgres integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	primaryPool, err := store.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect and migrate test database: %v", err)
	}
	t.Cleanup(primaryPool.Close)
	secondPool := newIntegrationPool(t, ctx, dsn, 8)
	thirdPool := newIntegrationPool(t, ctx, dsn, 8)
	services := []*Service{
		New(primaryPool, nil),
		New(secondPool, nil),
		New(thirdPool, nil),
	}

	fromID := integrationAccountID()
	toID := integrationAccountID()
	offsetID := integrationAccountID()
	for toID == fromID || toID == offsetID {
		toID = integrationAccountID()
	}
	for offsetID == fromID || offsetID == toID {
		offsetID = integrationAccountID()
	}
	accountIDs := []int64{fromID, toID, offsetID}
	key := "integration:" + uuid.NewString()
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if err := cleanupIntegrationData(cleanupCtx, primaryPool, key, accountIDs); err != nil {
			t.Errorf("clean up integration data: %v", err)
		}
	})

	if _, err := primaryPool.Exec(ctx, `
		INSERT INTO accounts (id, cached_balance, overdraft_limit)
		VALUES ($1, 10000, 0), ($2, 0, 0), ($3, -10000, 0)
	`, fromID, toID, offsetID); err != nil {
		t.Fatalf("create integration accounts: %v", err)
	}
	openingTransferID := uuid.New()
	if _, err := primaryPool.Exec(ctx, `
		INSERT INTO transfers (id, status) VALUES ($1, 'committed')
	`, openingTransferID); err != nil {
		t.Fatalf("create opening transfer: %v", err)
	}
	if _, err := primaryPool.Exec(ctx, `
		INSERT INTO journal_lines (transfer_id, account_id, amount)
		VALUES ($1, $2, 10000), ($1, $3, -10000)
	`, openingTransferID, fromID, offsetID); err != nil {
		t.Fatalf("create balanced opening journal: %v", err)
	}

	body, err := json.Marshal(TransferRequest{Lines: []Line{
		{AccountID: fromID, Amount: -500},
		{AccountID: toID, Amount: 500},
	}})
	if err != nil {
		t.Fatalf("marshal transfer request: %v", err)
	}

	const requestCount = 100
	start := make(chan struct{})
	results := make(chan transferResult, requestCount)
	for i := 0; i < requestCount; i++ {
		service := services[i%len(services)]
		go func() {
			<-start
			status, response, err := service.Transfer(ctx, key, body)
			results <- transferResult{status: status, body: response, err: err}
		}()
	}
	close(start)

	var transferID string
	for i := 0; i < requestCount; i++ {
		result := <-results
		if result.err != nil {
			t.Errorf("request %d failed: %v", i, result.err)
			continue
		}
		if result.status != 201 {
			t.Errorf("request %d returned status %d, want 201", i, result.status)
			continue
		}
		var response TransferResponse
		if err := json.Unmarshal(result.body, &response); err != nil {
			t.Errorf("request %d returned invalid response: %v", i, err)
			continue
		}
		if transferID == "" {
			transferID = response.TransferID
		} else if response.TransferID != transferID {
			t.Errorf("request %d returned transfer %s; want %s", i, response.TransferID, transferID)
		}
	}
	if transferID == "" {
		t.Fatal("no request returned a transfer ID")
	}

	changedBody, err := json.Marshal(TransferRequest{Lines: []Line{
		{AccountID: fromID, Amount: -501},
		{AccountID: toID, Amount: 501},
	}})
	if err != nil {
		t.Fatalf("marshal changed request: %v", err)
	}
	status, _, err := services[1].Transfer(ctx, key, changedBody)
	if status != 422 || !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("changed-body replay returned (%d, %v), want (422, ErrIdempotencyConflict)", status, err)
	}

	var transferCount, journalCount, outboxCount, idempotencyCount int64
	if err := primaryPool.QueryRow(ctx, `SELECT COUNT(*) FROM transfers WHERE id = $1`, transferID).
		Scan(&transferCount); err != nil {
		t.Fatalf("count transfer: %v", err)
	}
	if err := primaryPool.QueryRow(ctx, `SELECT COUNT(*) FROM journal_lines WHERE transfer_id = $1`, transferID).
		Scan(&journalCount); err != nil {
		t.Fatalf("count journal lines: %v", err)
	}
	if err := primaryPool.QueryRow(ctx, `SELECT COUNT(*) FROM outbox WHERE transfer_id = $1`, transferID).
		Scan(&outboxCount); err != nil {
		t.Fatalf("count outbox events: %v", err)
	}
	if err := primaryPool.QueryRow(ctx, `SELECT COUNT(*) FROM idempotency_keys WHERE key = $1`, key).
		Scan(&idempotencyCount); err != nil {
		t.Fatalf("count idempotency keys: %v", err)
	}
	if transferCount != 1 || journalCount != 2 || outboxCount != 1 || idempotencyCount != 1 {
		t.Errorf("persisted rows: transfers=%d journal_lines=%d outbox=%d idempotency=%d; want 1, 2, 1, 1",
			transferCount, journalCount, outboxCount, idempotencyCount)
	}

	var fromBalance, toBalance int64
	if err := primaryPool.QueryRow(ctx, `SELECT cached_balance FROM accounts WHERE id = $1`, fromID).
		Scan(&fromBalance); err != nil {
		t.Fatalf("read source balance: %v", err)
	}
	if err := primaryPool.QueryRow(ctx, `SELECT cached_balance FROM accounts WHERE id = $1`, toID).
		Scan(&toBalance); err != nil {
		t.Fatalf("read destination balance: %v", err)
	}
	if fromBalance != 9500 || toBalance != 500 {
		t.Errorf("balances are %d and %d; want 9500 and 500 paise", fromBalance, toBalance)
	}
}

type transferResult struct {
	status int
	body   []byte
	err    error
}

func integrationAccountID() int64 {
	id := uuid.New()
	value := binary.BigEndian.Uint64(id[:8]) & ((1 << 60) - 1)
	return int64(value) + (1 << 60)
}

func newIntegrationPool(t *testing.T, ctx context.Context, dsn string, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse test database URL: %v", err)
	}
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open test database pool: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func cleanupIntegrationData(ctx context.Context, pool *pgxpool.Pool, key string, accountIDs []int64) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT DISTINCT transfer_id
		FROM journal_lines
		WHERE account_id = ANY($1)
	`, accountIDs)
	if err != nil {
		return err
	}
	var transferIDs []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		transferIDs = append(transferIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE key = $1`, key); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM consumer_inbox WHERE transfer_id = ANY($1)`, transferIDs); err != nil {
		return err
	}
	for _, id := range transferIDs {
		if _, err := tx.Exec(ctx, `DELETE FROM outbox WHERE transfer_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM journal_lines WHERE transfer_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM transfers WHERE id = $1`, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM accounts WHERE id = ANY($1)`, accountIDs); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit cleanup: %w", err)
	}
	return nil
}
