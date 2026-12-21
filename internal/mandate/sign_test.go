package mandate

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestSignatureRejectsTamperedCap(t *testing.T) {
	key := KeyFromSeed("test")
	pub := key.Public().(ed25519.PublicKey)
	p := Policy{
		ID: "m1", PrincipalID: 1, PayerAccountID: 1,
		PerTxLimitPaise: 5000, CumulativeLimitPaise: 8000,
		AllowedPayees:   []int64{42},
		ValidFrom:       time.Unix(1_700_000_000, 0).UTC(),
		ValidUntil:      time.Unix(1_700_086_400, 0).UTC(),
	}
	sig := Sign(key, p)
	if err := Verify(pub, p, sig); err != nil {
		t.Fatal(err)
	}
	p.CumulativeLimitPaise = 9_000_000
	if err := Verify(pub, p, sig); err != ErrBadSignature {
		t.Fatalf("got %v", err)
	}
}
