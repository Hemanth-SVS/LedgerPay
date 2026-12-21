package mandate

import (
	"testing"
	"time"
)

func TestCompilePolicy(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	d, err := Compile("payer 1, 50 rupees per payment, total 200, payee 42, confirm over 30, for 7 days", now)
	if err != nil {
		t.Fatal(err)
	}
	if d.PayerAccountID != 1 || d.PerTxLimitPaise != 5000 || d.CumulativeLimitPaise != 20000 {
		t.Fatalf("%+v", d)
	}
	if d.ConfirmAbovePaise == nil || *d.ConfirmAbovePaise != 3000 {
		t.Fatalf("confirm %+v", d.ConfirmAbovePaise)
	}
	if len(d.AllowedPayees) != 1 || d.AllowedPayees[0] != 42 {
		t.Fatalf("payees %+v", d.AllowedPayees)
	}
	if !d.ValidUntil.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("until %s", d.ValidUntil)
	}
}
