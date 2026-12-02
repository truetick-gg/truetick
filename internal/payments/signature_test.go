package payments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

func signedHeader(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + ":"))
	mac.Write(body)
	return fmt.Sprintf("ts=%s;h1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

func TestVerifySignature(t *testing.T) {
	secret := "pdl_ntfset_secret"
	body := []byte(`{"event_id":"evt_1"}`)
	now := time.Unix(1_900_000_000, 0)
	ts := "1900000000"

	if err := VerifySignature(secret, signedHeader(secret, ts, body), body, now); err != nil {
		t.Fatalf("valid sig rejected: %v", err)
	}
	// wrong secret -> mismatch
	if err := VerifySignature(secret, signedHeader("other", ts, body), body, now); err == nil {
		t.Fatal("expected mismatch for wrong secret")
	}
	// stale ts (past) -> rejected
	old := time.Unix(1_900_000_000+3600, 0)
	if err := VerifySignature(secret, signedHeader(secret, ts, body), body, old); err == nil {
		t.Fatal("expected stale-timestamp rejection")
	}
	// future ts -> rejected (skew enforced both directions)
	future := time.Unix(1_900_000_000-3600, 0)
	if err := VerifySignature(secret, signedHeader(secret, ts, body), body, future); err == nil {
		t.Fatal("expected future-timestamp rejection")
	}
	// empty secret -> rejected (fail closed)
	if err := VerifySignature("", signedHeader(secret, ts, body), body, now); err == nil {
		t.Fatal("expected empty-secret rejection")
	}
	// malformed header
	if err := VerifySignature(secret, "garbage", body, now); err == nil {
		t.Fatal("expected malformed-header error")
	}
}
