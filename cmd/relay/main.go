package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/heman/ledgerpay/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/segmentio/kafka-go"
)

const (
	outboxBatchSize = 100
	pollInterval    = 250 * time.Millisecond
	maxRetryDelay   = 5 * time.Second
)

type outboxRecord struct {
	id      int64
	eventID uuid.UUID
	payload []byte
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	pool, err := store.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}
	defer pool.Close()

	topic := getenv("KAFKA_TOPIC", "transfer-events")
	brokers := parseBrokers(getenv("KAFKA_BROKERS", "redpanda:9092"))
	writer := &kafka.Writer{
		Addr:                   kafka.TCP(brokers...),
		Topic:                  topic,
		Balancer:               &kafka.Hash{},
		RequiredAcks:           kafka.RequireAll,
		Async:                  false,
		AllowAutoTopicCreation: false,
		MaxAttempts:            5,
		BatchSize:              outboxBatchSize,
		BatchTimeout:           50 * time.Millisecond,
		ReadTimeout:            10 * time.Second,
		WriteTimeout:           10 * time.Second,
	}
	defer writer.Close()

	log.Printf("outbox_relay_started topic=%s brokers=%s delivery=at_least_once", topic, strings.Join(brokers, ","))
	retryDelay := pollInterval
	for {
		published, err := publishBatch(ctx, pool, writer)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Printf("outbox_publish_error error=%q retry_in=%s", err, retryDelay)
			if !wait(ctx, retryDelay) {
				return nil
			}
			retryDelay *= 2
			if retryDelay > maxRetryDelay {
				retryDelay = maxRetryDelay
			}
			continue
		}

		retryDelay = pollInterval
		if published > 0 {
			log.Printf("outbox_batch_published count=%d", published)
			continue
		}
		if !wait(ctx, pollInterval) {
			return nil
		}
	}
}

func publishBatch(ctx context.Context, pool *pgxpool.Pool, writer *kafka.Writer) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin outbox transaction: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()

	rows, err := tx.Query(ctx, `
		SELECT id, event_id, payload
		FROM outbox
		WHERE published_at IS NULL
		ORDER BY id
		LIMIT $1
		FOR UPDATE SKIP LOCKED
	`, outboxBatchSize)
	if err != nil {
		return 0, fmt.Errorf("claim outbox rows: %w", err)
	}
	var batch []outboxRecord
	for rows.Next() {
		var record outboxRecord
		if err := rows.Scan(&record.id, &record.eventID, &record.payload); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan outbox row: %w", err)
		}
		batch = append(batch, record)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read outbox rows: %w", err)
	}
	if len(batch) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("finish empty outbox transaction: %w", err)
		}
		return 0, nil
	}

	messages := make([]kafka.Message, 0, len(batch))
	ids := make([]int64, 0, len(batch))
	for _, record := range batch {
		messages = append(messages, kafka.Message{
			Key:   []byte(record.eventID.String()),
			Value: record.payload,
		})
		ids = append(ids, record.id)
	}

	publishCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = writer.WriteMessages(publishCtx, messages...)
	cancel()
	if err != nil {
		return 0, fmt.Errorf("write batch to Kafka: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE outbox
		SET published_at = now()
		WHERE id = ANY($1) AND published_at IS NULL
	`, ids)
	if err != nil {
		return 0, fmt.Errorf("mark outbox rows published: %w", err)
	}
	if tag.RowsAffected() != int64(len(batch)) {
		return 0, fmt.Errorf("marked %d outbox rows published; expected %d", tag.RowsAffected(), len(batch))
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit published outbox rows: %w", err)
	}
	return len(batch), nil
}

func parseBrokers(raw string) []string {
	var brokers []string
	for _, broker := range strings.Split(raw, ",") {
		if broker = strings.TrimSpace(broker); broker != "" {
			brokers = append(brokers, broker)
		}
	}
	return brokers
}

func getenv(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
