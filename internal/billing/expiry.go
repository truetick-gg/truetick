package billing

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"mchost/internal/store"
)

// DiscountExpiryStore is the store surface the expiry sweep needs.
type DiscountExpiryStore interface {
	ListDiscountsExpiringBetween(ctx context.Context, from, to time.Time) ([]store.ExpiringDiscount, error)
	ClaimEvent(ctx context.Context, eventID string) (bool, error)
	InsertNotification(ctx context.Context, n store.Notification) error
}

// DiscountWarnLead is how far ahead of discount_until the owner (and the
// operator, for the check-in) are warned — ADR-0076 §4.7.
const DiscountWarnLead = 14 * 24 * time.Hour

// discountEndedLookback bounds the "ended" scan so a discount that lapsed
// weeks before this code shipped does not produce a notice out of nowhere.
const discountEndedLookback = 7 * 24 * time.Hour

// DiscountExpiry turns discount_until into two owner notifications
// (discount_expiring 14 days ahead, discount_ended once it lapses) and one
// operator Discord alert for the check-in. Each notification is idempotent
// through its own DedupKey (InsertNotification's ON CONFLICT DO NOTHING) —
// safe to insert again on every hourly sweep, so a transient insert failure
// is simply retried next tick instead of being lost. The webhook_events
// claim is NOT used for the notification: it exists only to fire the
// (non-idempotent) operator alert at most once per (account, until).
type DiscountExpiry struct {
	st  DiscountExpiryStore
	ops func(subject, body string) // operator alert rail (ADR-0058); nil = off
	now func() time.Time
}

func NewDiscountExpiry(st DiscountExpiryStore, ops func(subject, body string)) *DiscountExpiry {
	return &DiscountExpiry{st: st, ops: ops, now: time.Now}
}

// percentLabel renders bps as a human percent: 5000 → "50", 2550 → "25.5".
func percentLabel(bps int32) string {
	return strconv.FormatFloat(float64(bps)/100, 'f', -1, 64)
}

func (d *DiscountExpiry) payload(r store.ExpiringDiscount) map[string]string {
	return map[string]string{
		"percent":   percentLabel(r.Bps),
		"bps":       strconv.Itoa(int(r.Bps)),
		"until":     r.Until.UTC().Format(time.RFC3339),
		"untilDate": r.Until.UTC().Format("2006-01-02"),
		"note":      r.Note,
	}
}

// emit inserts the owner notification for r first (idempotent via its
// DedupKey — InsertNotification's ON CONFLICT DO NOTHING makes repeating
// this insert on every future sweep harmless), so a transient insert
// failure only delays the notice to the next hourly sweep instead of
// losing it forever. Only once that insert succeeds, and only when alert
// is true, does it claim the one-shot webhook_events event and fire the
// operator alert — the claim gates ONLY that non-idempotent alert, never
// the notification itself.
func (d *DiscountExpiry) emit(ctx context.Context, kind, evPrefix string, r store.ExpiringDiscount, alert bool) {
	ev := fmt.Sprintf("%s:%s:%d", evPrefix, r.AccountID, r.Until.Unix())
	if err := d.st.InsertNotification(ctx, store.Notification{
		AccountID: r.AccountID,
		Kind:      kind,
		Payload:   d.payload(r),
		DedupKey:  ev,
	}); err != nil {
		log.Printf("discount expiry: notify %s: %v (will retry next sweep)", ev, err)
		return
	}
	if !alert || d.ops == nil {
		return
	}
	ok, err := d.st.ClaimEvent(ctx, ev)
	if err != nil {
		log.Printf("discount expiry: claim %s: %v", ev, err)
		return
	}
	if !ok {
		return
	}
	d.ops(
		fmt.Sprintf("[truetick] partner discount expires %s", r.Until.UTC().Format("2006-01-02")),
		fmt.Sprintf("account %s · %s%% · %s — check-in before it lapses (ADR-0076)", r.AccountID, percentLabel(r.Bps), r.Note),
	)
}

// Tick runs one sweep. Exported for tests and for the hourly Run loop.
func (d *DiscountExpiry) Tick(ctx context.Context) {
	now := d.now().UTC()
	expiring, err := d.st.ListDiscountsExpiringBetween(ctx, now, now.Add(DiscountWarnLead))
	if err != nil {
		log.Printf("discount expiry: list expiring: %v", err)
		return
	}
	for _, r := range expiring {
		// A comp (100 %, store.CompBps) gets no expiry notice: its copy says
		// "nothing stops", which is false for a comp on a $0 wallet, and the
		// only comps (2026-11) end with the service itself.
		if IsPromoDiscount(r.Note) || store.IsComp(r.Bps) {
			continue
		}
		d.emit(ctx, "discount_expiring", "discount-expiring", r, true)
	}
	ended, err := d.st.ListDiscountsExpiringBetween(ctx, now.Add(-discountEndedLookback), now)
	if err != nil {
		log.Printf("discount expiry: list ended: %v", err)
		return
	}
	for _, r := range ended {
		if IsPromoDiscount(r.Note) || store.IsComp(r.Bps) {
			continue
		}
		d.emit(ctx, "discount_ended", "discount-ended", r, false)
	}
}

// Run ticks hourly until ctx is cancelled, with an immediate first tick.
func (d *DiscountExpiry) Run(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	d.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.Tick(ctx)
		}
	}
}

// IsPromoDiscount reports whether a stored discount came from a public promo
// code (api/emerald.go notes it "promo <CODE>") rather than a partner deal.
// The expiry sweep skips those: its emails promise a renewal at a partner
// check-in and page the operator, neither of which a promo has.
func IsPromoDiscount(note string) bool {
	return strings.HasPrefix(note, "promo ")
}
