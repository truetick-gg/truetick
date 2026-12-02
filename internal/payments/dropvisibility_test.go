package payments

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func handlerWithLog(secret string) (*Handler, *fakeProc, *bytes.Buffer) {
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }
	var buf bytes.Buffer
	h.logf = func(format string, args ...any) { fmt.Fprintf(&buf, format+"\n", args...) }
	return h, fp, &buf
}

// A bad signature is the loudest thing that can happen to this endpoint: either
// the shared secret rotated and EVERY payment is now being dropped, or someone
// is probing. It answered 401 and wrote nothing anywhere, so a customer who
// paid and never got credited was the detection mechanism.
func TestBadSignatureIsLogged(t *testing.T) {
	h, _, logs := handlerWithLog("sec")
	body := `{"event_id":"ntf_1","event_type":"transaction.completed"}`
	w := post(h, body, "ts=1900000000;h1=deadbeef")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", w.Code)
	}
	if logs.Len() == 0 {
		t.Fatal("a rejected signature produced no log line")
	}
	// The secret must never reach the log.
	if strings.Contains(logs.String(), "sec") && !strings.Contains(logs.String(), "signature") {
		t.Errorf("log may contain the secret: %q", logs.String())
	}
}

// A body over the read limit gets silently truncated, so the HMAC is computed
// over a prefix and fails — surfacing as "invalid signature" and sending the
// operator hunting for a key mismatch that does not exist. Name the real cause.
func TestOversizedBodyIsRejectedAsOversized(t *testing.T) {
	h, _, logs := handlerWithLog("sec")
	huge := `{"event_id":"ntf_1","event_type":"transaction.completed","pad":"` + strings.Repeat("x", 1<<20+64) + `"}`
	w := post(h, huge, "ts=1900000000;h1=whatever")

	if w.Code == http.StatusUnauthorized {
		t.Fatalf("oversized body reported as a signature failure (401) — the real cause is hidden")
	}
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("code = %d, want 413", w.Code)
	}
	if !strings.Contains(strings.ToLower(logs.String()), "too large") {
		t.Errorf("log does not name the size as the cause: %q", logs.String())
	}
}

// A money event in another currency is real money we are choosing not to book.
// Acking it silently means the wallet and Paddle diverge with no trace at all.
func TestNonUSDMoneyEventIsLogged(t *testing.T) {
	h, fp, logs := handlerWithLog("sec")
	body := `{"event_id":"ntf_eur","event_type":"transaction.completed","data":{"id":"txn_1","status":"completed",` +
		`"currency_code":"EUR","details":{"totals":{"total":"1000"}},"custom_data":{"account_id":"default"}}}`
	if w := post(h, body, signedHeader("sec", "1900000000", []byte(body))); w.Code != 200 {
		t.Fatalf("code = %d, want 200", w.Code)
	}
	if fp.calls != 0 {
		t.Fatalf("a non-USD event must not credit the wallet")
	}
	out := logs.String()
	if !strings.Contains(out, "EUR") {
		t.Errorf("log does not name the currency that was dropped: %q", out)
	}
	if !strings.Contains(out, "ntf_eur") {
		t.Errorf("log does not name the event: %q", out)
	}
}

// Routine non-money traffic (subscription.updated and friends) must NOT be
// logged per delivery, or the signal above drowns in it.
func TestNonMoneyEventIsNotLogged(t *testing.T) {
	h, _, logs := handlerWithLog("sec")
	body := `{"event_id":"ntf_sub","event_type":"subscription.updated","data":{"id":"sub_1","status":"active"}}`
	if w := post(h, body, signedHeader("sec", "1900000000", []byte(body))); w.Code != 200 {
		t.Fatalf("code = %d", w.Code)
	}
	if logs.Len() != 0 {
		t.Errorf("routine non-money event was logged, which will bury the real drops: %q", logs.String())
	}
}

// An unparseable body from a VALID signature means Paddle changed the schema
// under us — the one case where 400 is right and silence is not.
func TestUnparseableBodyIsLogged(t *testing.T) {
	h, _, logs := handlerWithLog("sec")
	body := `{"event_id":"ntf_x","event_type":"transaction.completed","data":{"details":{"totals":{"total":"not-a-number"}}}}`
	w := post(h, body, signedHeader("sec", "1900000000", []byte(body)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", w.Code)
	}
	if logs.Len() == 0 {
		t.Error("a signed but unparseable payload produced no log line")
	}
}
