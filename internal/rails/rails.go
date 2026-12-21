package rails

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

var (
	ErrInvalidSignature = errors.New("invalid webhook signature")
	ErrWebhookDisabled  = errors.New("payin webhook secret is not configured")
)

type PayInEvent struct {
	EventID     string `json:"event_id"`
	Provider    string `json:"provider"`
	AccountID   int64  `json:"account_id"`
	AmountPaise int64  `json:"amount_paise"`
	Reference   string `json:"reference,omitempty"`
}

// VerifyWebhookSignature validates an HMAC-SHA256 hex signature (supporting optional "sha256=" prefix).
func VerifyWebhookSignature(secret string, payload []byte, signatureHeader string) bool {
	if secret == "" || signatureHeader == "" {
		return false
	}
	sigHex := strings.TrimPrefix(strings.TrimSpace(signatureHeader), "sha256=")
	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}

// SignWebhook computes the hex HMAC-SHA256 signature for a payload (used by tests and callers).
func SignWebhook(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}
