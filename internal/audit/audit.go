package audit

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Entry struct {
	ID           int64           `json:"id"`
	Actor        string          `json:"actor"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id"`
	RequestID    string          `json:"request_id"`
	Metadata     json.RawMessage `json:"metadata"`
	CreatedAt    time.Time       `json:"created_at"`
}

type Store struct {
	Pool *pgxpool.Pool
}

func (s *Store) Record(ctx context.Context, actor, action, resourceType, resourceID, requestID string, metadata map[string]any) {
	if s == nil || s.Pool == nil {
		return
	}
	if actor == "" {
		actor = "anonymous"
	}
	raw, err := json.Marshal(metadata)
	if err != nil || len(raw) == 0 {
		raw = []byte("{}")
	}
	_, _ = s.Pool.Exec(ctx, `
		INSERT INTO audit_logs (actor, action, resource_type, resource_id, request_id, metadata)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, actor, action, resourceType, resourceID, requestID, raw)
}

func (s *Store) List(ctx context.Context, limit int) ([]Entry, error) {
	if s == nil || s.Pool == nil {
		return []Entry{}, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id, actor, action, resource_type, resource_id, request_id, metadata, created_at
		FROM audit_logs
		ORDER BY id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Entry, 0)
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.ResourceType, &e.ResourceID, &e.RequestID, &e.Metadata, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
