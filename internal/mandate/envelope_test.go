package mandate

import (
	"testing"
	"time"
)

func TestEnvelopeAllowsInBoundSpend(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	confirm := int64(8000)
	e := Envelope{
		Status:               "active",
		PayerAccountID:       1,
		PerTxLimitPaise:      10000,
		CumulativeLimitPaise: 50000,
		SpentPaise:           10000,
		AllowedPayees:        []int64{42},
		ValidFrom:            now.Add(-time.Hour),
		ValidUntil:           now.Add(24 * time.Hour),
		ConfirmAbovePaise:    &confirm,
	}
	if err := Check(e, now, 5000, 1, []int64{42}, false); err != nil {
		t.Fatal(err)
	}
}

func TestEnvelopeRejectsCumulativeAndPayeeAndStepUp(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	confirm := int64(1000)
	e := Envelope{
		Status:               "active",
		PayerAccountID:       1,
		PerTxLimitPaise:      10000,
		CumulativeLimitPaise: 12000,
		SpentPaise:           8000,
		AllowedPayees:        []int64{42},
		ValidFrom:            now.Add(-time.Hour),
		ValidUntil:           now.Add(24 * time.Hour),
		ConfirmAbovePaise:    &confirm,
	}
	if err := Check(e, now, 5000, 1, []int64{42}, true); err != ErrCumulativeLimit {
		t.Fatalf("cumulative: got %v", err)
	}
	e.SpentPaise = 0
	if err := Check(e, now, 2000, 1, []int64{99}, true); err != ErrPayeeNotAllowed {
		t.Fatalf("payee: got %v", err)
	}
	if err := Check(e, now, 2000, 1, []int64{42}, false); err != ErrStepUpRequired {
		t.Fatalf("step-up: got %v", err)
	}
}

func TestEnvelopeCumulativeLimitDoesNotOverflow(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	e := Envelope{
		Status:               "active",
		PayerAccountID:       1,
		PerTxLimitPaise:      1<<63 - 1,
		CumulativeLimitPaise: 1<<63 - 1,
		SpentPaise:           1<<63 - 2,
		AllowedPayees:        []int64{42},
		ValidFrom:            now.Add(-time.Hour),
		ValidUntil:           now.Add(time.Hour),
	}
	if err := Check(e, now, 2, 1, []int64{42}, true); err != ErrCumulativeLimit {
		t.Fatalf("got %v, want ErrCumulativeLimit", err)
	}
}
