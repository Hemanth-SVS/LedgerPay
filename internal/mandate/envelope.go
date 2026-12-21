package mandate

import (
	"errors"
	"time"
)

var (
	ErrInactive        = errors.New("mandate is not active")
	ErrExpired         = errors.New("mandate is outside its validity window")
	ErrPerTxLimit      = errors.New("amount exceeds per-transaction limit")
	ErrCumulativeLimit = errors.New("amount would exceed cumulative mandate cap")
	ErrPayeeNotAllowed = errors.New("payee is not on the mandate allowlist")
	ErrWrongPayer      = errors.New("payer account is not the mandate payer")
	ErrStepUpRequired  = errors.New("amount requires a human confirmation on this mandate")
	ErrZeroSpend       = errors.New("spend must be positive")
)

// Envelope is the authorization surface a 2025 agent-pay protocol should
// actually enforce (not merely express). See Google AP2 mandates, Stripe
// Shared Payment Token usage_limits, MAS Purpose Bound Money, and
// Temporal-Value-Domain capability tokens.
type Envelope struct {
	Status               string
	PayerAccountID       int64
	PerTxLimitPaise      int64
	CumulativeLimitPaise int64
	SpentPaise           int64
	AllowedPayees        []int64
	ValidFrom            time.Time
	ValidUntil           time.Time
	ConfirmAbovePaise    *int64
}

func Check(e Envelope, now time.Time, spendPaise int64, payer int64, payees []int64, confirmed bool) error {
	if spendPaise <= 0 {
		return ErrZeroSpend
	}
	if e.Status != "active" {
		return ErrInactive
	}
	if now.Before(e.ValidFrom) || !now.Before(e.ValidUntil) {
		return ErrExpired
	}
	if payer != e.PayerAccountID {
		return ErrWrongPayer
	}
	if spendPaise > e.PerTxLimitPaise {
		return ErrPerTxLimit
	}
	if e.SpentPaise < 0 || e.SpentPaise > e.CumulativeLimitPaise ||
		spendPaise > e.CumulativeLimitPaise-e.SpentPaise {
		return ErrCumulativeLimit
	}
	allowed := map[int64]struct{}{}
	for _, id := range e.AllowedPayees {
		allowed[id] = struct{}{}
	}
	if len(allowed) == 0 {
		return ErrPayeeNotAllowed
	}
	for _, p := range payees {
		if _, ok := allowed[p]; !ok {
			return ErrPayeeNotAllowed
		}
	}
	if e.ConfirmAbovePaise != nil && spendPaise > *e.ConfirmAbovePaise && !confirmed {
		return ErrStepUpRequired
	}
	return nil
}

func SpendOf(accountIDs []int64, amounts []int64) (payer int64, payees []int64, spend int64) {
	payeeSet := map[int64]struct{}{}
	for i := range accountIDs {
		amt := amounts[i]
		id := accountIDs[i]
		if amt > 0 {
			spend += amt
			payeeSet[id] = struct{}{}
		}
		if amt < 0 && payer == 0 {
			payer = id
		}
	}
	for id := range payeeSet {
		payees = append(payees, id)
	}
	return payer, payees, spend
}
