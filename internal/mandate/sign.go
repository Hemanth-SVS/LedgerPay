package mandate

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sort"
	"time"
)

var ErrBadSignature = errors.New("mandate policy signature does not match")

// DevSeed is only for local docker. A real deployment injects MANDATE_SIGNING_SEED.
const DevSeed = "ledgerpay-dev-signing-seed-v1"

func KeyFromSeed(seed string) ed25519.PrivateKey {
	if seed == "" {
		seed = DevSeed
	}
	sum := sha256.Sum256([]byte(seed))
	return ed25519.NewKeyFromSeed(sum[:])
}

type Policy struct {
	ID                   string
	PrincipalID          int64
	PayerAccountID       int64
	PerTxLimitPaise      int64
	CumulativeLimitPaise int64
	AllowedPayees        []int64
	ValidFrom            time.Time
	ValidUntil           time.Time
	ConfirmAbovePaise    *int64
}

func (p Policy) Bytes() []byte {
	payees := append([]int64(nil), p.AllowedPayees...)
	sort.Slice(payees, func(i, j int) bool { return payees[i] < payees[j] })
	buf := make([]byte, 0, 128+8*len(payees))
	buf = append(buf, p.ID...)
	buf = appendU64(buf, uint64(p.PrincipalID))
	buf = appendU64(buf, uint64(p.PayerAccountID))
	buf = appendU64(buf, uint64(p.PerTxLimitPaise))
	buf = appendU64(buf, uint64(p.CumulativeLimitPaise))
	for _, id := range payees {
		buf = appendU64(buf, uint64(id))
	}
	buf = appendU64(buf, uint64(p.ValidFrom.UTC().Unix()))
	buf = appendU64(buf, uint64(p.ValidUntil.UTC().Unix()))
	if p.ConfirmAbovePaise != nil {
		buf = appendU64(buf, uint64(*p.ConfirmAbovePaise))
	}
	return buf
}

func Sign(key ed25519.PrivateKey, p Policy) []byte {
	return ed25519.Sign(key, p.Bytes())
}

func Verify(pub ed25519.PublicKey, p Policy, sig []byte) error {
	if len(pub) == 0 || !ed25519.Verify(pub, p.Bytes(), sig) {
		return ErrBadSignature
	}
	return nil
}

func appendU64(b []byte, v uint64) []byte {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], v)
	return append(b, tmp[:]...)
}

func PubHex(key ed25519.PrivateKey) string {
	return hex.EncodeToString(key.Public().(ed25519.PublicKey))
}
