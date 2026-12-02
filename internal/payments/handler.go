package payments

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"mchost/internal/store"
)

// Processor credits/debits a wallet for verified Paddle events (satisfied by
// *store.Store). ProcessTopUp credits a top-up (and, for a qualifying top-up
// with a pending referral, completes it + rewards the referrer — Gate 2);
// ProcessReversal debits a refund or chargeback clawback. Both are idempotent
// by eventID.
type Processor interface {
	ProcessTopUp(ctx context.Context, eventID, accountID string, micros, refererRewardMicros, minTopUpMicros int64, maxPerReferrer int) (bool, error)
	ProcessReversal(ctx context.Context, eventID, accountID string, micros int64) (bool, error)
}

// isRefund reports whether ev is a money-OUT reversal we must claw back from the
// wallet. chargeback_reverse / credit (money back IN) are intentionally excluded.
//
// Two corrections against developer.paddle.com, read 2026-08-27:
//
//  1. There is no transaction.refunded event in Paddle Billing. The published
//     list is transaction.{billed,canceled,completed,created,paid,past_due,
//     payment_failed,ready,revised,updated}. The old branch was a guess, and a
//     guess that opened a second debit path keyed differently from the first.
//
//  2. The status gate is the important half. Adjustments go
//     pending_approval → approved | rejected, and Paddle's docs say "most
//     refunds for live accounts must be approved by Paddle". Debiting on
//     creation meant that a refund Paddle later REJECTED still emptied the
//     customer's wallet: no money back from us, and no balance either. Only an
//     approved adjustment moves money.
func isRefund(ev Event) bool {
	switch ev.Type {
	case "adjustment.created", "adjustment.updated":
		if ev.Action != "refund" && ev.Action != "chargeback" {
			return false
		}
		return ev.Status == "approved"
	}
	return false
}

// reversalKey is the idempotency key for a clawback.
//
// It MUST be the adjustment's own id, not the notification id: one refund is
// announced twice — adjustment.created, then adjustment.updated when Paddle
// approves it — and those carry different event_ids. Keying on the delivery
// meant webhook_events never collapsed the pair, ProcessReversal ran twice, and
// a $20 refund took $40 off the wallet. ProcessReversal permits a negative
// balance, so nothing downstream caught it, and a negative balance blocks every
// server the account owns.
func reversalKey(ev Event) string { return "paddle-adj:" + ev.ObjectID }

// Handler is the /webhooks/paddle HTTP handler.
type Handler struct {
	secret string
	proc   Processor
	now    func() time.Time

	// referralRefererRewardMicros / referralMinTopUpMicros / referralMaxPerReferrer
	// wire Gate 2 (referral completion + referrer reward, hard-capped) into every
	// top-up this handler processes. Set via SetReferralConfig; zero reward
	// disables the gate entirely (ProcessTopUp treats refererRewardMicros<=0 as
	// off).
	referralRefererRewardMicros int64
	referralMinTopUpMicros      int64
	referralMaxPerReferrer      int
	// logf is log.Printf in production; injected in tests so the drop paths
	// below can be asserted on. Every early return in ServeHTTP that concerns
	// money goes through it — silence on those paths meant a customer who paid
	// and never got credited was the detection mechanism (audit 2026-08-27).
	logf func(string, ...any)
}

// NewHandler creates a Handler that verifies Paddle webhook signatures using
// secret and delegates top-up processing to proc.
func NewHandler(secret string, proc Processor) *Handler {
	return &Handler{secret: secret, proc: proc, now: time.Now, logf: log.Printf}
}

// SetReferralConfig wires Gate 2 (referral completion + referrer reward,
// hard-capped at maxPerReferrer, internal/store.ProcessTopUp) into this
// handler. Call once after NewHandler — mirrors the api.Service.SetReferralConfig
// wiring used for Gate 1.
func (h *Handler) SetReferralConfig(refererRewardMicros, minTopUpMicros int64, maxPerReferrer int) {
	h.referralRefererRewardMicros = refererRewardMicros
	h.referralMinTopUpMicros = minTopUpMicros
	h.referralMaxPerReferrer = maxPerReferrer
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Read one byte PAST the limit so truncation is detectable. Silently
	// truncating makes the HMAC fail over a prefix, which surfaced as "invalid
	// signature" and sent the operator hunting a key mismatch that never existed.
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	if len(body) > maxBody {
		h.logf("paddle webhook: body too large (>%d bytes) — rejecting; signature was NOT the problem", maxBody)
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err := VerifySignature(h.secret, r.Header.Get("Paddle-Signature"), body, h.now()); err != nil {
		// Loud on purpose: either the shared secret rotated and every payment is
		// now being dropped, or someone is probing. Never log the body or secret.
		h.logf("paddle webhook: signature rejected (%v) — if this repeats, PADDLE_WEBHOOK_SECRET is stale and payments are being lost", err)
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	ev, err := ParseEvent(body)
	if err != nil {
		// Signed by Paddle but unparseable: the schema moved under us.
		h.logf("paddle webhook: signed payload did not parse (%v) — schema drift, money may be going unbooked", err)
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	credit := ev.Type == "transaction.completed" && ev.Status == "completed" && ev.Currency == "USD"
	refund := isRefund(ev) && ev.Currency == "USD"
	if !credit && !refund {
		// Routine non-money traffic (subscription.*, transaction.created, …) is
		// ignored quietly — logging every delivery would bury the line below.
		// A money event we are declining because of its CURRENCY is different:
		// that is real money diverging from the wallet with no other trace.
		if isMoneyType(ev) && ev.Currency != "USD" {
			h.logf("paddle webhook: dropping %s money event %s in %s (only USD is booked)", ev.Type, ev.ID, ev.Currency)
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	if ev.ID == "" {
		// A money event with no event_id can't be safely deduped — the dedup key
		// would collapse to the constant "paddle:" and poison idempotency (L-8).
		// 4xx is terminal (Paddle won't retry); a real event always carries one.
		http.Error(w, "missing event_id", http.StatusBadRequest)
		return
	}
	micros := ev.TotalCents * 10_000 // 1 cent = 10_000 micro-dollars
	// Reject non-positive / unparseable amounts terminally (ack, don't retry): a
	// $0 or negative total can never make progress through the credit/debit path,
	// so a 500 would loop forever (L-7).
	if micros <= 0 {
		h.logf("paddle webhook: non-positive total on event %s — acking to drop", ev.ID)
		w.WriteHeader(http.StatusOK)
		return
	}
	eventID := "paddle:" + ev.ID
	if ev.AccountID == "" {
		if refund {
			// Paddle may not propagate custom_data.account_id onto an adjustment;
			// we can't auto-clawback. Surface for a manual AdminAdjustWallet debit
			// rather than looping (the credit was made against the original txn).
			h.logf("paddle webhook: refund %s has no account_id — manual clawback needed", eventID)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "missing account_id", http.StatusBadRequest) // misconfigured checkout — surface it
		return
	}
	if refund {
		if ev.ObjectID == "" {
			// No stable key: a redelivery would debit a second time. Refuse to
			// move money rather than invent a key from the delivery id, and ack
			// so Paddle stops retrying something a retry cannot fix.
			h.logf("paddle webhook: refund %s has no data.id — not debiting (manual clawback if real)", eventID)
			w.WriteHeader(http.StatusOK)
			return
		}
		_, err = h.proc.ProcessReversal(r.Context(), reversalKey(ev), ev.AccountID, micros)
	} else {
		_, err = h.proc.ProcessTopUp(r.Context(), eventID, ev.AccountID, micros, h.referralRefererRewardMicros, h.referralMinTopUpMicros, h.referralMaxPerReferrer)
	}
	switch {
	case errors.Is(err, store.ErrUnknownAccount):
		// Terminal: no wallet for this account_id. Acking (200) stops Paddle from
		// retrying a payload that can never make progress. No dedup row persisted,
		// so a corrected redelivery can still credit/debit.
		h.logf("paddle webhook: unknown account for event %s — acking to stop retries", eventID)
		w.WriteHeader(http.StatusOK)
		return
	case err != nil:
		http.Error(w, "processing error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// isMoneyType reports whether an event describes money moving, regardless of
// whether we end up booking it. Used to tell "declined because of currency"
// (worth a log line) from routine subscription traffic (not).
func isMoneyType(ev Event) bool { return isMoneyEventType(ev.Type) }

// isMoneyEventType is the type-only form, usable from ParseEvent before an
// Event exists.
func isMoneyEventType(t string) bool {
	switch t {
	case "transaction.completed", "adjustment.created", "adjustment.updated":
		return true
	}
	return false
}
