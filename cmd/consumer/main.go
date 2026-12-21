package main

import (
	"context"
	"encoding/json"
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

type transferEvent struct {
	Event      string `json:"event"`
	EventID    string `json:"event_id"`
	TransferID string `json:"transfer_id"`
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
	reader := kafka.NewReader(kafka.ReaderConfig{
		Brokers:        brokers,
		Topic:          topic,
		GroupID:        getenv("KAFKA_GROUP_ID", "ledgerpay-inbox-v1"),
		MinBytes:       1,
		MaxBytes:       10_000_000,
		MaxWait:        500 * time.Millisecond,
		CommitInterval: 0,
		StartOffset:    kafka.FirstOffset,
	})
	defer reader.Close()
	log.Printf("event_consumer_started topic=%s group=%s brokers=%s", topic, reader.Config().GroupID, strings.Join(brokers, ","))

	for {
		message, err := reader.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("fetch Kafka message: %w", err)
		}

		disposition, transferID, err := persistMessage(ctx, pool, message)
		if err != nil {
			// Stop before reading a later message from this partition. A later
			// group offset could otherwise move beyond this failed event.
			return fmt.Errorf("persist Kafka message topic=%s partition=%d offset=%d: %w",
				message.Topic, message.Partition, message.Offset, err)
		}
		if err := reader.CommitMessages(ctx, message); err != nil {
			// The inbox write is durable. If the offset commit failed, restart
			// and let the event_id uniqueness constraint absorb redelivery.
			return fmt.Errorf("commit Kafka offset topic=%s partition=%d offset=%d: %w",
				message.Topic, message.Partition, message.Offset, err)
		}
		log.Printf("event_consumed disposition=%s event_id=%q transfer_id=%s partition=%d offset=%d",
			disposition, string(message.Key), transferID, message.Partition, message.Offset)
	}
}

func persistMessage(ctx context.Context, pool *pgxpool.Pool, message kafka.Message) (string, string, error) {
	eventID, transferID, err := decodeTransferEvent(message)
	if err != nil {
		if saveErr := persistDeadLetter(ctx, pool, message, err); saveErr != nil {
			return "", "", fmt.Errorf("persist dead letter (%v): %w", err, saveErr)
		}
		return "dead_letter", "", nil
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()

	tag, err := tx.Exec(ctx, `
		INSERT INTO consumer_inbox (
			event_id, transfer_id, payload, topic, partition_id, message_offset
		)
		VALUES ($1, $2, $3::jsonb, $4, $5, $6)
		ON CONFLICT (event_id) DO NOTHING
	`, eventID, transferID, string(message.Value), message.Topic, message.Partition, message.Offset)
	if err != nil {
		return "", "", fmt.Errorf("insert inbox event: %w", err)
	}

	disposition := "processed"
	if tag.RowsAffected() == 0 {
		var existingTransferID uuid.UUID
		var samePayload bool
		if err := tx.QueryRow(ctx, `
			SELECT transfer_id, payload = $2::jsonb
			FROM consumer_inbox
			WHERE event_id = $1
			FOR SHARE
		`, eventID, string(message.Value)).Scan(&existingTransferID, &samePayload); err != nil {
			return "", "", fmt.Errorf("read existing inbox event: %w", err)
		}
		if existingTransferID != transferID || !samePayload {
			return "", "", fmt.Errorf("event_id %s was reused with different content", eventID)
		}
		disposition = "duplicate"
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", fmt.Errorf("commit inbox event: %w", err)
	}
	return disposition, transferID.String(), nil
}

func decodeTransferEvent(message kafka.Message) (uuid.UUID, uuid.UUID, error) {
	eventID, err := uuid.Parse(strings.TrimSpace(string(message.Key)))
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("invalid event_id key: %w", err)
	}
	var event transferEvent
	if err := json.Unmarshal(message.Value, &event); err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("invalid event JSON: %w", err)
	}
	if event.Event != "transfer.committed" {
		return uuid.Nil, uuid.Nil, fmt.Errorf("unsupported event type %q", event.Event)
	}
	transferID, err := uuid.Parse(event.TransferID)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("invalid transfer_id: %w", err)
	}
	// Older rows created by the log-only relay predate event_id in the JSON
	// payload. Their Kafka key is still the durable outbox event identifier.
	if event.EventID != "" {
		payloadEventID, err := uuid.Parse(event.EventID)
		if err != nil || payloadEventID != eventID {
			return uuid.Nil, uuid.Nil, fmt.Errorf("payload event_id does not match Kafka key")
		}
	}
	return eventID, transferID, nil
}

func persistDeadLetter(ctx context.Context, pool *pgxpool.Pool, message kafka.Message, cause error) error {
	key := message.Key
	if key == nil {
		key = []byte{}
	}
	payload := message.Value
	if payload == nil {
		payload = []byte{}
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO consumer_dead_letters (
			topic, partition_id, message_offset, message_key, payload, error
		)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (topic, partition_id, message_offset) DO NOTHING
	`, message.Topic, message.Partition, message.Offset, key, payload, cause.Error())
	if err != nil {
		return fmt.Errorf("insert dead-letter event: %w", err)
	}
	return nil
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
