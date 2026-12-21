package mandate

import (
	"context"
	"crypto/ed25519"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func Authorize(ctx context.Context, tx pgx.Tx, pub ed25519.PublicKey, mandateID uuid.UUID, requestHash string, confirmationID *uuid.UUID, spendPaise, payer int64, payees []int64, now time.Time) error {
	var e Envelope
	var confirmAbove *int64
	var allowed []int64
	var principalID int64
	var sig []byte
	err := tx.QueryRow(ctx, `
		SELECT principal_id, status, payer_account_id, per_tx_limit_paise, cumulative_limit_paise,
		       spent_paise, allowed_payees, valid_from, valid_until, confirm_above_paise, policy_sig
		FROM mandates
		WHERE id = $1
		FOR UPDATE
	`, mandateID).Scan(
		&principalID, &e.Status, &e.PayerAccountID, &e.PerTxLimitPaise, &e.CumulativeLimitPaise,
		&e.SpentPaise, &allowed, &e.ValidFrom, &e.ValidUntil, &confirmAbove, &sig,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("unknown mandate")
	}
	if err != nil {
		return err
	}
	e.AllowedPayees = allowed
	e.ConfirmAbovePaise = confirmAbove
	if err := Verify(pub, Policy{
		ID: mandateID.String(), PrincipalID: principalID, PayerAccountID: e.PayerAccountID,
		PerTxLimitPaise: e.PerTxLimitPaise, CumulativeLimitPaise: e.CumulativeLimitPaise,
		AllowedPayees: allowed, ValidFrom: e.ValidFrom, ValidUntil: e.ValidUntil,
		ConfirmAbovePaise: confirmAbove,
	}, sig); err != nil {
		return err
	}

	confirmed := false
	if confirmationID != nil {
		var storedHash string
		err := tx.QueryRow(ctx, `
			SELECT request_hash FROM mandate_confirmations
			WHERE id = $1 AND mandate_id = $2
		`, *confirmationID, mandateID).Scan(&storedHash)
		if err != nil {
			return errors.New("confirmation not found for this mandate")
		}
		if storedHash != requestHash {
			return errors.New("confirmation does not match this transfer body")
		}
		confirmed = true
	}

	if err := Check(e, now, spendPaise, payer, payees, confirmed); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, `
		UPDATE mandates
		SET spent_paise = spent_paise + $2,
		    status = CASE WHEN spent_paise + $2 >= cumulative_limit_paise THEN 'exhausted' ELSE status END
		WHERE id = $1 AND status = 'active'
	`, mandateID, spendPaise)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInactive
	}
	return nil
}
