package payments

import (
	"strings"
	"testing"
	"time"
)

// adjBody builds an adjustment notification. eventID varies per delivery;
// adjID is the adjustment itself and is what must key idempotency.
func adjBody(eventID, adjID, eventType, action, status, total string) string {
	return `{"event_id":"` + eventID + `","event_type":"` + eventType + `","data":{` +
		`"id":"` + adjID + `","action":"` + action + `","status":"` + status + `",` +
		`"currency_code":"USD","totals":{"total":"` + total + `"},` +
		`"custom_data":{"account_id":"default"}}}`
}

func postSigned(t *testing.T, h *Handler, secret, body string) int {
	t.Helper()
	return post(h, body, signedHeader(secret, "1900000000", []byte(body))).Code
}

func newRefundHandler(secret string) (*Handler, *fakeProc) {
	fp := &fakeProc{}
	h := NewHandler(secret, fp)
	h.now = func() time.Time { return time.Unix(1_900_000_000, 0) }
	return h, fp
}

// THE bug: one refund arrives as adjustment.created and then adjustment.updated
// (Paddle approves most live-account refunds after creation, so the pair is the
// normal path, not an edge case). They describe ONE adjustment but carry
// different event_ids, and the dedup key was "paddle:"+event_id — so
// webhook_events never collapsed them and ProcessReversal debited twice. A $20
// refund took $40 off the wallet, and ProcessReversal explicitly permits going
// negative, so nothing downstream stopped it.
//
// The key has to be the adjustment's own id (data.id, `adj_…`), which both
// deliveries share.
func TestOneAdjustmentDebitsOnceAcrossCreatedAndUpdated(t *testing.T) {
	secret := "sec"
	h, fp := newRefundHandler(secret)

	created := adjBody("ntf_first", "adj_01hq", "adjustment.created", "refund", "approved", "2000")
	updated := adjBody("ntf_second", "adj_01hq", "adjustment.updated", "refund", "approved", "2000")

	if code := postSigned(t, h, secret, created); code != 200 {
		t.Fatalf("created: code=%d", code)
	}
	first := fp.revEventID
	if code := postSigned(t, h, secret, updated); code != 200 {
		t.Fatalf("updated: code=%d", code)
	}

	if fp.revEventID != first {
		t.Errorf("the two deliveries produced different dedup keys (%q then %q) — "+
			"the store cannot collapse them and the wallet is debited twice",
			first, fp.revEventID)
	}
	if !strings.Contains(fp.revEventID, "adj_01hq") {
		t.Errorf("dedup key %q is not derived from the adjustment id", fp.revEventID)
	}
	if strings.Contains(fp.revEventID, "ntf_") {
		t.Errorf("dedup key %q still carries the per-delivery notification id", fp.revEventID)
	}
}

// Paddle's own docs (developer.paddle.com, adjustment.created, read 2026-08-27):
// "Most refunds for live accounts must be approved by Paddle", and the states
// are pending_approval → approved | rejected.
//
// Debiting on pending_approval is worse than the double-debit: if Paddle then
// REJECTS the refund, the customer never got their money back AND their wallet
// was emptied. Only an approved adjustment moves money.
func TestPendingAndRejectedAdjustmentsDoNotDebit(t *testing.T) {
	for _, status := range []string{"pending_approval", "rejected"} {
		t.Run(status, func(t *testing.T) {
			secret := "sec"
			h, fp := newRefundHandler(secret)
			body := adjBody("ntf_x", "adj_01pending", "adjustment.created", "refund", status, "2000")
			if code := postSigned(t, h, secret, body); code != 200 {
				t.Fatalf("code=%d, want 200 (ack, don't retry)", code)
			}
			if fp.reversals != 0 {
				t.Errorf("status %s debited the wallet (%d reversals) — the refund may never be approved",
					status, fp.reversals)
			}
		})
	}
}

// An approved refund that arrives only as adjustment.updated (creation was seen
// as pending) must still be charged: skipping non-approved states must not skip
// the money entirely.
func TestApprovedUpdateAfterPendingCreateStillDebits(t *testing.T) {
	secret := "sec"
	h, fp := newRefundHandler(secret)

	pending := adjBody("ntf_1", "adj_01flow", "adjustment.created", "refund", "pending_approval", "2000")
	approved := adjBody("ntf_2", "adj_01flow", "adjustment.updated", "refund", "approved", "2000")

	postSigned(t, h, secret, pending)
	if fp.reversals != 0 {
		t.Fatalf("pending debited early: %d", fp.reversals)
	}
	if code := postSigned(t, h, secret, approved); code != 200 {
		t.Fatalf("approved: code=%d", code)
	}
	if fp.reversals != 1 {
		t.Errorf("approved refund produced %d reversals, want 1", fp.reversals)
	}
}

// transaction.refunded does not exist in Paddle Billing. The event list at
// developer.paddle.com/webhooks/overview (read 2026-08-27) carries
// transaction.{billed,canceled,completed,created,paid,past_due,payment_failed,
// ready,revised,updated} — and no refunded. It was a guess, and it is the kind
// of guess that makes a second, unkeyed debit path.
func TestTransactionRefundedIsNotATrigger(t *testing.T) {
	secret := "sec"
	h, fp := newRefundHandler(secret)
	body := `{"event_id":"ntf_tr","event_type":"transaction.refunded","data":{"id":"txn_01","status":"completed",` +
		`"currency_code":"USD","details":{"totals":{"total":"2000"}},"custom_data":{"account_id":"default"}}}`
	if code := postSigned(t, h, secret, body); code != 200 {
		t.Fatalf("code=%d, want 200", code)
	}
	if fp.reversals != 0 || fp.calls != 0 {
		t.Errorf("a non-existent event type moved money: reversals=%d calls=%d", fp.reversals, fp.calls)
	}
}

// Without data.id there is no stable key, so a retry would debit again. Refuse
// to move money and say so, rather than inventing a key from the delivery id.
func TestAdjustmentWithoutIdDoesNotDebit(t *testing.T) {
	secret := "sec"
	h, fp := newRefundHandler(secret)
	body := `{"event_id":"ntf_noid","event_type":"adjustment.created","data":{"action":"refund","status":"approved",` +
		`"currency_code":"USD","totals":{"total":"2000"},"custom_data":{"account_id":"default"}}}`
	if code := postSigned(t, h, secret, body); code != 200 {
		t.Fatalf("code=%d, want 200 (ack; a retry cannot help)", code)
	}
	if fp.reversals != 0 {
		t.Errorf("debited without a stable dedup key: %d reversals", fp.reversals)
	}
}

// Top-ups keep keying on event_id: they trigger on a single event type
// (transaction.completed), so there is no created/updated pair to collapse, and
// changing the key would risk re-crediting an already-processed event whose row
// is already in webhook_events under the old key.
func TestTopUpKeyIsUnchanged(t *testing.T) {
	secret := "sec"
	h, fp := newRefundHandler(secret)
	body := `{"event_id":"ntf_topup","event_type":"transaction.completed","data":{"id":"txn_9","status":"completed",` +
		`"currency_code":"USD","details":{"totals":{"total":"1000"}},"custom_data":{"account_id":"default"}}}`
	if code := postSigned(t, h, secret, body); code != 200 {
		t.Fatalf("code=%d", code)
	}
	if fp.eventID != "paddle:ntf_topup" {
		t.Errorf("top-up dedup key = %q, want paddle:ntf_topup", fp.eventID)
	}
}
