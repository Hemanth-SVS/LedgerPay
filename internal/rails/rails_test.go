package rails

import "testing"

func TestWebhookSignature(t *testing.T) {
	secret := "whsec_test_secret"
	payload := []byte(`{"event_id":"evt_1","provider":"razorpay","account_id":1,"amount_paise":5000}`)
	sig := SignWebhook(secret, payload)

	if !VerifyWebhookSignature(secret, payload, sig) {
		t.Fatal("expected valid raw hex signature to verify")
	}
	if !VerifyWebhookSignature(secret, payload, "sha256="+sig) {
		t.Fatal("expected sha256= prefixed signature to verify")
	}
	if VerifyWebhookSignature(secret, []byte(`{"tampered":true}`), sig) {
		t.Fatal("expected tampered payload to fail verification")
	}
	if VerifyWebhookSignature("", payload, sig) || VerifyWebhookSignature(secret, payload, "not-hex") {
		t.Fatal("expected empty secret or malformed hex to fail verification")
	}
}
