package billing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

type fakeExpiryStore struct {
	rows     []store.ExpiringDiscount
	listErr  error
	claimed  map[string]bool
	notifs   []store.Notification
	seenKeys map[string]bool
	windows  [][2]time.Time
	notifErr error
}

func (f *fakeExpiryStore) ListDiscountsExpiringBetween(_ context.Context, from, to time.Time) ([]store.ExpiringDiscount, error) {
	f.windows = append(f.windows, [2]time.Time{from, to})
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []store.ExpiringDiscount
	for _, r := range f.rows {
		if r.Until.After(from) && !r.Until.After(to) {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeExpiryStore) ClaimEvent(_ context.Context, id string) (bool, error) {
	if f.claimed == nil {
		f.claimed = map[string]bool{}
	}
	if f.claimed[id] {
		return false, nil
	}
	f.claimed[id] = true
	return true, nil
}
func (f *fakeExpiryStore) InsertNotification(_ context.Context, n store.Notification) error {
	if f.notifErr != nil {
		return f.notifErr
	}
	if f.seenKeys == nil {
		f.seenKeys = map[string]bool{}
	}
	// Emulate the real ON CONFLICT DO NOTHING (internal/store/notifications.go):
	// a repeat insert for the same DedupKey succeeds without appending a second row.
	if n.DedupKey != "" && f.seenKeys[n.DedupKey] {
		return nil
	}
	if n.DedupKey != "" {
		f.seenKeys[n.DedupKey] = true
	}
	f.notifs = append(f.notifs, n)
	return nil
}

var expiryNow = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

func TestDiscountExpiryWarnsOnceInsideTheLeadWindow(t *testing.T) {
	soon := expiryNow.Add(10 * 24 * time.Hour)
	far := expiryNow.Add(40 * 24 * time.Hour)
	st := &fakeExpiryStore{rows: []store.ExpiringDiscount{
		{AccountID: "p1", Bps: 5000, Until: soon, Note: "partner: CHAOS"},
		{AccountID: "p2", Bps: 5000, Until: far, Note: "partner: later"},
	}}
	var ops []string
	d := NewDiscountExpiry(st, func(subject, body string) { ops = append(ops, subject+"\n"+body) })
	d.now = func() time.Time { return expiryNow }

	d.Tick(context.Background())
	d.Tick(context.Background()) // second sweep: dedup, nothing new

	if len(st.notifs) != 1 {
		t.Fatalf("notifications = %d, want 1 (p1 once, p2 outside 14 d)", len(st.notifs))
	}
	n := st.notifs[0]
	if n.AccountID != "p1" || n.Kind != "discount_expiring" || n.Payload["percent"] != "50" ||
		n.Payload["until"] != soon.Format(time.RFC3339) || n.Payload["untilDate"] != "2026-09-12" || n.Payload["note"] != "partner: CHAOS" {
		t.Fatalf("notification = %+v", n)
	}
	if n.DedupKey == "" {
		t.Fatalf("notification must carry a dedup key")
	}
	if len(ops) != 1 || !strings.Contains(ops[0], "2026-09-12") || !strings.Contains(ops[0], "p1") {
		t.Fatalf("operator alerts = %q, want one naming the date and the account", ops)
	}
}

func TestDiscountExpiryEndedNoticeAfterUntil(t *testing.T) {
	ended := expiryNow.Add(-6 * time.Hour)
	st := &fakeExpiryStore{rows: []store.ExpiringDiscount{{AccountID: "p1", Bps: 2550, Until: ended, Note: "n"}}}
	d := NewDiscountExpiry(st, nil)
	d.now = func() time.Time { return expiryNow }
	d.Tick(context.Background())
	if len(st.notifs) != 1 || st.notifs[0].Kind != "discount_ended" || st.notifs[0].Payload["percent"] != "25.5" {
		t.Fatalf("notifications = %+v, want one discount_ended at 25.5 %%", st.notifs)
	}
}

func TestDiscountExpiryListErrorEmitsNothing(t *testing.T) {
	st := &fakeExpiryStore{listErr: errors.New("db down")}
	called := false
	d := NewDiscountExpiry(st, func(string, string) { called = true })
	d.now = func() time.Time { return expiryNow }
	d.Tick(context.Background())
	if len(st.notifs) != 0 || called {
		t.Fatalf("nothing may be emitted when the read fails")
	}
}

func TestDiscountExpiryRetriesNotificationAfterInsertFailure(t *testing.T) {
	soon := expiryNow.Add(10 * 24 * time.Hour)
	st := &fakeExpiryStore{
		rows:     []store.ExpiringDiscount{{AccountID: "p1", Bps: 5000, Until: soon, Note: "partner: CHAOS"}},
		notifErr: errors.New("db down"),
	}
	var ops []string
	d := NewDiscountExpiry(st, func(subject, body string) { ops = append(ops, subject+"\n"+body) })
	d.now = func() time.Time { return expiryNow }

	// First sweep: the insert fails transiently. Nothing may be claimed or
	// alerted — a permanent webhook_events claim here would drop the owner's
	// notice forever, since ClaimEvent never expires.
	d.Tick(context.Background())
	if len(st.notifs) != 0 {
		t.Fatalf("notifications = %d, want 0 while the insert is failing", len(st.notifs))
	}
	if len(ops) != 0 {
		t.Fatalf("operator alerts = %d, want 0 while the insert is failing", len(ops))
	}
	if len(st.claimed) != 0 {
		t.Fatalf("claimed = %v, want nothing claimed while the insert is failing", st.claimed)
	}

	// Second sweep: the transient failure is gone — the same row is retried
	// and now lands, and the operator alert fires exactly once.
	st.notifErr = nil
	d.Tick(context.Background())
	if len(st.notifs) != 1 {
		t.Fatalf("notifications = %d, want 1 once the insert succeeds", len(st.notifs))
	}
	if len(ops) != 1 {
		t.Fatalf("operator alerts = %d, want 1 once the insert succeeds", len(ops))
	}

	// Third sweep: dedup holds — no second notification, no second alert.
	d.Tick(context.Background())
	if len(st.notifs) != 1 || len(ops) != 1 {
		t.Fatalf("third sweep: notifications = %d, alerts = %d, want 1 and 1 (dedup)", len(st.notifs), len(ops))
	}
}

// The email dispatcher in cmd/controlplane rebuilds its copy out of this
// payload and the two packages share no type — only these key strings tie
// them together, and a rename on either side fails SILENTLY: the dispatcher
// logs "bad payload" and the partner never hears from us. Pin the exact set
// here; cmd/controlplane/notify_discount_test.go mirrors it and proves the
// dispatcher turns these five into the right email.
func TestDiscountExpiryNotificationPayloadKeys(t *testing.T) {
	until := expiryNow.Add(10 * 24 * time.Hour)
	st := &fakeExpiryStore{rows: []store.ExpiringDiscount{
		{AccountID: "p1", Bps: 5000, Until: until, Note: "partner: CHAOS"},
	}}
	d := NewDiscountExpiry(st, nil)
	d.now = func() time.Time { return expiryNow }
	d.Tick(context.Background())

	if len(st.notifs) != 1 {
		t.Fatalf("notifications = %d, want 1", len(st.notifs))
	}
	want := map[string]string{
		"percent":   "50",
		"bps":       "5000",
		"until":     until.UTC().Format(time.RFC3339),
		"untilDate": "2026-09-12",
		"note":      "partner: CHAOS",
	}
	got := st.notifs[0].Payload
	if len(got) != len(want) {
		t.Fatalf("payload = %v, want exactly the %d keys %v", got, len(want), want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("payload[%q] = %q, want %q (full payload %v)", k, got[k], v, got)
		}
	}
}

// A promo-code discount (api/emerald.go, note "promo EMERALD") gets neither
// the partner warning nor the "ended — want to renew?" notice, nor an alert.
func TestDiscountExpirySkipsPromoDiscounts(t *testing.T) {
	st := &fakeExpiryStore{rows: []store.ExpiringDiscount{
		{AccountID: "e1", Bps: 3000, Until: expiryNow.Add(5 * 24 * time.Hour), Note: "promo EMERALD"},
		{AccountID: "e2", Bps: 3000, Until: expiryNow.Add(-time.Hour), Note: "promo EMERALD"},
	}}
	var ops []string
	d := NewDiscountExpiry(st, func(subject, body string) { ops = append(ops, subject) })
	d.now = func() time.Time { return expiryNow }
	d.Tick(context.Background())
	if len(st.notifs) != 0 || len(ops) != 0 {
		t.Fatalf("promo discounts got notices %+v / alerts %v", st.notifs, ops)
	}
	if !IsPromoDiscount("promo EMERALD") || IsPromoDiscount("partner: CHAOS") {
		t.Fatal("IsPromoDiscount misclassifies")
	}
}

// A comp (100 %) gets neither the expiring nor the ended notice: their copy
// says "nothing stops", which is false for a comp on a $0 wallet.
func TestDiscountExpirySkipsComps(t *testing.T) {
	st := &fakeExpiryStore{rows: []store.ExpiringDiscount{
		{AccountID: "c1", Bps: store.CompBps, Until: expiryNow.Add(5 * 24 * time.Hour), Note: "by founder: free node"},
		{AccountID: "c2", Bps: store.CompBps, Until: expiryNow.Add(-time.Hour), Note: "by founder: free node"},
	}}
	var ops []string
	d := NewDiscountExpiry(st, func(subject, body string) { ops = append(ops, subject) })
	d.now = func() time.Time { return expiryNow }
	d.Tick(context.Background())
	if len(st.notifs) != 0 || len(ops) != 0 {
		t.Fatalf("comps got notices %+v / alerts %v", st.notifs, ops)
	}
}
