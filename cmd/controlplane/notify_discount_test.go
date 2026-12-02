package main

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

// The expiry sweep (internal/billing) and this email dispatcher share no
// type: the sweep writes a map[string]string into the outbox and
// sendEligibleEmail reads it back by key. Nothing but these key strings ties
// the two layers together, and a rename on either side fails silently — the
// dispatcher would log "bad payload" and the partner would simply never hear
// that their discount is ending.
//
// So the contract is pinned from both ends:
//   - internal/billing.TestDiscountExpiryNotificationPayloadKeys asserts the
//     sweep writes EXACTLY these five keys, with these values;
//   - discountPayload below mirrors billing's unexported payload() builder,
//     and the tests here prove the dispatcher turns it into the right email.
//
// Together they fail the moment one side drifts from the other.
func discountPayload(r store.ExpiringDiscount) map[string]string {
	return map[string]string{
		"percent":   strconv.FormatFloat(float64(r.Bps)/100, 'f', -1, 64),
		"bps":       strconv.Itoa(int(r.Bps)),
		"until":     r.Until.UTC().Format(time.RFC3339),
		"untilDate": r.Until.UTC().Format("2006-01-02"),
		"note":      r.Note,
	}
}

func discountDeps(m *fakeMailer) notifyDeps {
	// Only mailer and walletURL: both discount kinds build their copy from
	// the row's own payload, so a balance/serverName lookup would be a bug.
	// Leaving those deps nil makes such a bug a panic, not a silent pass.
	return notifyDeps{mailer: m, walletURL: "https://truetick.gg/dashboard/wallet"}
}

// The payload the sweep actually writes must reach the customer as the right
// email — right kind, right address, right date, right percent.
func TestSendEligibleEmailDiscountNotices(t *testing.T) {
	r := store.ExpiringDiscount{
		AccountID: "p1",
		Bps:       5000,
		Until:     time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Note:      "n",
	}
	for _, tc := range []struct{ kind, wantSubject string }{
		{"discount_expiring", "ends on Dec 2, 2026"},
		{"discount_ended", "has ended"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			m := &fakeMailer{}
			row := store.PendingDelivery{
				ID: 1, AccountID: r.AccountID, Kind: tc.kind,
				Email: "o@x.com", Payload: discountPayload(r),
			}
			sendEligibleEmail(context.Background(), row, discountDeps(m))
			if len(m.sent) != 1 {
				t.Fatalf("sent = %d, want 1", len(m.sent))
			}
			got := m.sent[0]
			if got.to != "o@x.com" {
				t.Fatalf("to = %q, want o@x.com", got.to)
			}
			if !strings.Contains(got.subject, tc.wantSubject) {
				t.Fatalf("subject = %q, want it to contain %q", got.subject, tc.wantSubject)
			}
			// The percent is the one number in this copy, and it comes from
			// the payload — not from a rate the dispatcher made up.
			if !strings.Contains(got.text, "50%") {
				t.Fatalf("body does not carry the payload's percent: %q", got.text)
			}
			if !strings.Contains(got.text, "Dec 2, 2026") {
				t.Fatalf("body does not carry the payload's date: %q", got.text)
			}
		})
	}
}

// A payload whose `until` will not parse must send NOTHING. The alternative —
// falling back to a zero time — would mail the partner "ends on Jan 1, 1"
// (or "ended on", which is worse: it claims a charge change that did not
// happen). Dropping the row is the honest failure.
func TestSendEligibleEmailDiscountBadUntilSendsNothing(t *testing.T) {
	for _, until := range []string{"2026-12-02", "", "not-a-time"} {
		m := &fakeMailer{}
		row := store.PendingDelivery{
			ID: 2, AccountID: "p1", Kind: "discount_expiring", Email: "o@x.com",
			Payload: map[string]string{"percent": "50", "until": until},
		}
		sendEligibleEmail(context.Background(), row, discountDeps(m))
		if len(m.sent) != 0 {
			t.Fatalf("until %q: sent %d emails, want 0 (%+v)", until, len(m.sent), m.sent)
		}
	}
}

// A payload that parses but carries no percent is the same class of fault:
// the copy is built around that number, so an empty one must not go out.
func TestSendEligibleEmailDiscountMissingPercentSendsNothing(t *testing.T) {
	m := &fakeMailer{}
	row := store.PendingDelivery{
		ID: 3, AccountID: "p1", Kind: "discount_ended", Email: "o@x.com",
		Payload: map[string]string{"until": "2026-12-02T00:00:00Z"},
	}
	sendEligibleEmail(context.Background(), row, discountDeps(m))
	if len(m.sent) != 0 {
		t.Fatalf("sent %d emails with no percent: %+v", len(m.sent), m.sent)
	}
}
