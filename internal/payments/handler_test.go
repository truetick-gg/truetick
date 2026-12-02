package payments

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

type fakeProc struct {
	eventID             string
	account             string
	micros              int64
	refererRewardMicros int64
	minTopUpMicros      int64
	maxPerReferrer      int
	calls               int
	err                 error // if non-nil, ProcessTopUp returns it

	revEventID string
	revAccount string
	revMicros  int64
	reversals  int
	revErr     error // if non-nil, ProcessReversal returns it
}

func (f *fakeProc) ProcessTopUp(_ context.Context, eventID, account string, micros, refererRewardMicros, minTopUpMicros int64, maxPerReferrer int) (bool, error) {
	f.calls++
	f.eventID, f.account, f.micros = eventID, account, micros
	f.refererRewardMicros, f.minTopUpMicros, f.maxPerReferrer = refererRewardMicros, minTopUpMicros, maxPerReferrer
	if f.err != nil {
		return false, f.err
	}
	return true, nil
}

func (f *fakeProc) ProcessReversal(_ context.Context, eventID, account string, micros int64) (bool, error) {
	f.reversals++
	f.revEventID, f.revAccount, f.revMicros = eventID, account, micros
	if f.revErr != nil {
		return false, f.revErr
	}
	return true, nil
}

func post(h http.Handler, body, sig string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/webhooks/paddle", strings.NewReader(body))
	if sig != "" {
		r.Header.Set("Paddle-Signature", sig)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHandler(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }

	body := samplePayload // from event_test.go (transaction.completed, USD, total 1000, account default)
	sig := signedHeader(secret, "1900000000", []byte(body))

	if w := post(h, body, sig); w.Code != 200 {
		t.Fatalf("valid: code=%d", w.Code)
	}
	if fp.calls != 1 || fp.account != "default" || fp.micros != 10_000_000 {
		t.Fatalf("proc: %+v", fp)
	}
	if fp.eventID != "paddle:evt_123" { // handler prefixes the source onto the id
		t.Fatalf("eventID = %q, want paddle:evt_123", fp.eventID)
	}
	// bad signature -> 401, no processing
	if w := post(h, body, "ts=1900000000;h1=deadbeef"); w.Code != 401 {
		t.Fatalf("bad sig: code=%d", w.Code)
	}
	// non-completed event -> 200, ignored (re-sign a refunded event)
	other := `{"event_id":"e2","event_type":"transaction.updated","data":{"status":"ready","currency_code":"USD","details":{"totals":{"total":"500"}},"custom_data":{"account_id":"default"}}}`
	if w := post(h, other, signedHeader(secret, "1900000000", []byte(other))); w.Code != 200 {
		t.Fatalf("ignored: code=%d", w.Code)
	}
	if fp.calls != 1 { // unchanged
		t.Fatalf("ignored event must not process; calls=%d", fp.calls)
	}
	// non-USD completed event -> 200, ignored
	eur := `{"event_id":"e3","event_type":"transaction.completed","data":{"status":"completed","currency_code":"EUR","details":{"totals":{"total":"1000"}},"custom_data":{"account_id":"default"}}}`
	if w := post(h, eur, signedHeader(secret, "1900000000", []byte(eur))); w.Code != 200 {
		t.Fatalf("non-USD: code=%d", w.Code)
	}
	if fp.calls != 1 {
		t.Fatalf("non-USD event must not process; calls=%d", fp.calls)
	}
	// missing signature header -> 401
	if w := post(h, body, ""); w.Code != 401 {
		t.Fatalf("missing sig: code=%d", w.Code)
	}
	// valid signature over bad JSON -> 400
	bad := `{not json`
	if w := post(h, bad, signedHeader(secret, "1900000000", []byte(bad))); w.Code != 400 {
		t.Fatalf("bad json: code=%d", w.Code)
	}
	// completed USD but empty account_id (misconfigured checkout) -> 400, no processing
	noacct := `{"event_id":"e5","event_type":"transaction.completed","data":{"status":"completed","currency_code":"USD","details":{"totals":{"total":"1000"}},"custom_data":{"account_id":""}}}`
	if w := post(h, noacct, signedHeader(secret, "1900000000", []byte(noacct))); w.Code != 400 {
		t.Fatalf("empty account_id: code=%d", w.Code)
	}
	if fp.calls != 1 {
		t.Fatalf("empty account_id must not process; calls=%d", fp.calls)
	}
	// non-POST method -> 405
	gr := httptest.NewRequest(http.MethodGet, "/webhooks/paddle", nil)
	gw := httptest.NewRecorder()
	h.ServeHTTP(gw, gr)
	if gw.Code != 405 {
		t.Fatalf("GET: code=%d", gw.Code)
	}
}

// TestHandlerRefundDebits: a refund/chargeback adjustment must DEBIT the wallet
// (clawback) via ProcessReversal, NOT credit it — otherwise a refunded top-up's
// credit persists as free compute (M-1).
func TestHandlerRefundDebits(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }

	// Paddle Billing models a refund as an adjustment (action=refund); the amount
	// lives at data.totals.total (not data.details.totals.total), and data.id is
	// the adjustment's own id — required, `^adj_[a-z\d]{26}$` per
	// developer.paddle.com (read 2026-08-27). The fixture used to omit it, which
	// is why this test could pin the old, broken dedup key.
	body := `{"event_id":"ntf_1","event_type":"adjustment.created","data":{"id":"adj_01test","action":"refund","status":"approved","currency_code":"USD","totals":{"total":"1000"},"custom_data":{"account_id":"default"}}}`
	if w := post(h, body, signedHeader(secret, "1900000000", []byte(body))); w.Code != 200 {
		t.Fatalf("refund: code=%d", w.Code)
	}
	if fp.reversals != 1 || fp.revAccount != "default" || fp.revMicros != 10_000_000 {
		t.Fatalf("reversal not processed: %+v", fp)
	}
	// Keyed on the ADJUSTMENT, not the delivery: adjustment.created and the
	// adjustment.updated that follows approval carry different event_ids, and
	// keying on those debited the wallet twice for one refund.
	if fp.revEventID != "paddle-adj:adj_01test" {
		t.Fatalf("reversal eventID = %q, want paddle-adj:adj_01test", fp.revEventID)
	}
	if fp.calls != 0 {
		t.Fatalf("a refund must not credit (ProcessTopUp); topup calls=%d", fp.calls)
	}
}

// A refund adjustment with no account_id (Paddle may not propagate custom_data
// onto adjustments) must ack 200 and NOT attempt a reversal — it's surfaced for
// a manual AdminAdjustWallet clawback instead of looping.
func TestHandlerRefundWithoutAccountAcks(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }
	body := `{"event_id":"ntf_2","event_type":"adjustment.created","data":{"id":"adj_02test","action":"chargeback","status":"approved","currency_code":"USD","totals":{"total":"1000"},"custom_data":{"account_id":""}}}`
	if w := post(h, body, signedHeader(secret, "1900000000", []byte(body))); w.Code != 200 {
		t.Fatalf("refund no-acct: code=%d, want 200", w.Code)
	}
	if fp.reversals != 0 {
		t.Fatalf("a refund without account_id must not reverse; reversals=%d", fp.reversals)
	}
}

// A non-refund adjustment (e.g. chargeback_reverse, money coming back) must NOT
// debit the wallet.
func TestHandlerNonRefundAdjustmentIgnored(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }
	body := `{"event_id":"ntf_3","event_type":"adjustment.created","data":{"id":"adj_03test","action":"chargeback_reverse","status":"approved","currency_code":"USD","totals":{"total":"1000"},"custom_data":{"account_id":"default"}}}`
	if w := post(h, body, signedHeader(secret, "1900000000", []byte(body))); w.Code != 200 {
		t.Fatalf("non-refund adjustment: code=%d", w.Code)
	}
	if fp.reversals != 0 || fp.calls != 0 {
		t.Fatalf("a chargeback_reverse must not move money; reversals=%d calls=%d", fp.reversals, fp.calls)
	}
}

// TestHandlerRejectsEmptyEventID: a completed event with no event_id must be
// rejected (400), not processed — an empty id collapses the dedup key (L-8).
func TestHandlerRejectsEmptyEventID(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }
	body := `{"event_id":"","event_type":"transaction.completed","data":{"status":"completed","currency_code":"USD","details":{"totals":{"total":"1000"}},"custom_data":{"account_id":"default"}}}`
	if w := post(h, body, signedHeader(secret, "1900000000", []byte(body))); w.Code != 400 {
		t.Fatalf("empty event_id: code=%d, want 400", w.Code)
	}
	if fp.calls != 0 {
		t.Fatalf("empty event_id must not process; calls=%d", fp.calls)
	}
}

// TestHandlerAcksUnknownAccount: when processing reports the account_id has no
// wallet (store.ErrUnknownAccount), the handler must ack with 200 so Paddle stops
// retrying forever — there is no possible progress on a retry of the same payload.
func TestHandlerAcksUnknownAccount(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{err: store.ErrUnknownAccount}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }

	body := samplePayload
	sig := signedHeader(secret, "1900000000", []byte(body))
	if w := post(h, body, sig); w.Code != 200 {
		t.Fatalf("unknown account: code=%d, want 200 (ack-and-drop)", w.Code)
	}
	if fp.calls != 1 {
		t.Fatalf("unknown account must still attempt processing once; calls=%d", fp.calls)
	}
}

// TestHandlerThreadsReferralConfig: SetReferralConfig's values must reach every
// ProcessTopUp call (Gate 2 wiring) — a plain NewHandler defaults both to 0
// (feature off), and SetReferralConfig overrides them.
func TestHandlerThreadsReferralConfig(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }
	h.SetReferralConfig(3_000_000, 5_000_000, 20)

	body := samplePayload
	sig := signedHeader(secret, "1900000000", []byte(body))
	if w := post(h, body, sig); w.Code != 200 {
		t.Fatalf("valid: code=%d", w.Code)
	}
	if fp.refererRewardMicros != 3_000_000 || fp.minTopUpMicros != 5_000_000 || fp.maxPerReferrer != 20 {
		t.Fatalf("referral config not threaded: reward=%d minTopUp=%d maxPerReferrer=%d", fp.refererRewardMicros, fp.minTopUpMicros, fp.maxPerReferrer)
	}
}

// TestHandlerRetriesOnTransientError: a generic (non-sentinel) processing error
// must still return 500 so Paddle retries the (recoverable) delivery.
func TestHandlerRetriesOnTransientError(t *testing.T) {
	secret := "sec"
	fp := &fakeProc{err: errors.New("db down")}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }

	body := samplePayload
	sig := signedHeader(secret, "1900000000", []byte(body))
	if w := post(h, body, sig); w.Code != 500 {
		t.Fatalf("transient error: code=%d, want 500 (retry)", w.Code)
	}
}
