package mandate

import (
	"context"
	"crypto/ed25519"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	Pool *pgxpool.Pool
	Key  ed25519.PrivateKey
}

type Principal struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type Mandate struct {
	ID                   string  `json:"id"`
	PrincipalID          int64   `json:"principal_id"`
	ParentID             *string `json:"parent_id,omitempty"`
	Kind                 string  `json:"kind"`
	PayerAccountID       int64   `json:"payer_account_id"`
	PerTxLimitPaise      int64   `json:"per_tx_limit_paise"`
	CumulativeLimitPaise int64   `json:"cumulative_limit_paise"`
	SpentPaise           int64   `json:"spent_paise"`
	AllowedPayees        []int64 `json:"allowed_payees"`
	ValidFrom            string  `json:"valid_from"`
	ValidUntil           string  `json:"valid_until"`
	ConfirmAbovePaise    *int64  `json:"confirm_above_paise,omitempty"`
	Status               string  `json:"status"`
	IntentText           string  `json:"intent_text"`
}

func (s *Store) CreatePrincipal(ctx context.Context, kind, name string) (Principal, error) {
	var p Principal
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO principals (kind, name) VALUES ($1, $2)
		RETURNING id, kind, name
	`, kind, name).Scan(&p.ID, &p.Kind, &p.Name)
	return p, err
}

func (s *Store) CreateMandate(ctx context.Context, principalID int64, parent *uuid.UUID, kind string, d Draft) (Mandate, error) {
	id := uuid.New()
	sig := Sign(s.Key, Policy{
		ID: id.String(), PrincipalID: principalID, PayerAccountID: d.PayerAccountID,
		PerTxLimitPaise: d.PerTxLimitPaise, CumulativeLimitPaise: d.CumulativeLimitPaise,
		AllowedPayees: d.AllowedPayees, ValidFrom: d.ValidFrom, ValidUntil: d.ValidUntil,
		ConfirmAbovePaise: d.ConfirmAbovePaise,
	})
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO mandates (
			id, principal_id, parent_id, kind, payer_account_id,
			per_tx_limit_paise, cumulative_limit_paise, spent_paise,
			allowed_payees, valid_from, valid_until, confirm_above_paise,
			status, intent_text, policy_sig
		) VALUES ($1,$2,$3,$4,$5,$6,$7,0,$8,$9,$10,$11,'active',$12,$13)
	`, id, principalID, parent, kind, d.PayerAccountID,
		d.PerTxLimitPaise, d.CumulativeLimitPaise,
		d.AllowedPayees, d.ValidFrom, d.ValidUntil, d.ConfirmAbovePaise,
		d.IntentText, sig)
	if err != nil {
		return Mandate{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id uuid.UUID) (Mandate, error) {
	var m Mandate
	var parent *uuid.UUID
	var from, until time.Time
	err := s.Pool.QueryRow(ctx, `
		SELECT id, principal_id, parent_id, kind, payer_account_id,
		       per_tx_limit_paise, cumulative_limit_paise, spent_paise,
		       allowed_payees, valid_from, valid_until, confirm_above_paise,
		       status, intent_text
		FROM mandates WHERE id = $1
	`, id).Scan(
		&m.ID, &m.PrincipalID, &parent, &m.Kind, &m.PayerAccountID,
		&m.PerTxLimitPaise, &m.CumulativeLimitPaise, &m.SpentPaise,
		&m.AllowedPayees, &from, &until, &m.ConfirmAbovePaise,
		&m.Status, &m.IntentText,
	)
	if err != nil {
		return Mandate{}, err
	}
	if parent != nil {
		p := parent.String()
		m.ParentID = &p
	}
	m.ValidFrom = from.UTC().Format(time.RFC3339)
	m.ValidUntil = until.UTC().Format(time.RFC3339)
	return m, nil
}

func (s *Store) Confirm(ctx context.Context, mandateID uuid.UUID, requestHash string) (uuid.UUID, error) {
	id := uuid.New()
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO mandate_confirmations (id, mandate_id, request_hash)
		VALUES ($1, $2, $3)
		ON CONFLICT (mandate_id, request_hash) DO NOTHING
	`, id, mandateID, requestHash)
	if err != nil {
		return uuid.Nil, err
	}
	var out uuid.UUID
	err = s.Pool.QueryRow(ctx, `
		SELECT id FROM mandate_confirmations WHERE mandate_id = $1 AND request_hash = $2
	`, mandateID, requestHash).Scan(&out)
	return out, err
}

func (s *Store) List(ctx context.Context, limit int) ([]Mandate, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id, principal_id, parent_id, kind, payer_account_id,
		       per_tx_limit_paise, cumulative_limit_paise, spent_paise,
		       allowed_payees, valid_from, valid_until, confirm_above_paise,
		       status, intent_text
		FROM mandates ORDER BY created_at DESC LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mandate
	for rows.Next() {
		var m Mandate
		var parent *uuid.UUID
		var from, until time.Time
		if err := rows.Scan(
			&m.ID, &m.PrincipalID, &parent, &m.Kind, &m.PayerAccountID,
			&m.PerTxLimitPaise, &m.CumulativeLimitPaise, &m.SpentPaise,
			&m.AllowedPayees, &from, &until, &m.ConfirmAbovePaise,
			&m.Status, &m.IntentText,
		); err != nil {
			return nil, err
		}
		if parent != nil {
			p := parent.String()
			m.ParentID = &p
		}
		m.ValidFrom = from.UTC().Format(time.RFC3339)
		m.ValidUntil = until.UTC().Format(time.RFC3339)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) Revoke(ctx context.Context, id uuid.UUID) error {
	_, err := s.Pool.Exec(ctx, `UPDATE mandates SET status = 'revoked' WHERE id = $1`, id)
	return err
}
