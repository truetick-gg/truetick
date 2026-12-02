package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// AccountDiscount is the raw stored partner discount (ADR-0076). Until nil =
// no expiry stored (schema allows it for the expand migration; the admin RPC
// never writes it). Use EffectiveDiscountBps to decide what applies now.
type AccountDiscount struct {
	Bps   int32
	Until *time.Time
	Note  string
}

// ExpiringDiscount is one row of ListDiscountsExpiringBetween.
type ExpiringDiscount struct {
	AccountID string
	Bps       int32
	Until     time.Time
	Note      string
}

// CompBps is a full (100 %) discount: a comped account. Nothing is charged
// and an empty or negative wallet neither stops nor blocks its servers until
// the discount's end date (founder, 2026-11-09: free servers handed out for
// the last weeks before shutdown). Only an admin can set it, always with an
// end date, so it ends on its own.
const CompBps int32 = 10000

// IsComp reports whether an effective discount (EffectiveDiscountBps) is a comp.
func IsComp(effectiveBps int32) bool { return effectiveBps >= CompBps }

// AccountFunded is the "may this account run servers" gate (ADR-0020): a
// positive wallet, or an active comp. One definition for every start/wake
// path, so the panel, the proxy and the agent cannot disagree.
func (s *Store) AccountFunded(ctx context.Context, accountID string) (bool, error) {
	pos, err := s.WalletPositive(ctx, accountID)
	if err != nil || pos {
		return pos, err
	}
	return s.AccountComped(ctx, accountID)
}

// AccountComped reports whether the account has an active comp right now.
func (s *Store) AccountComped(ctx context.Context, accountID string) (bool, error) {
	d, err := s.AccountDiscount(ctx, accountID)
	if err != nil {
		return false, err
	}
	return IsComp(EffectiveDiscountBps(d.Bps, d.Until, time.Now())), nil
}

// EffectiveDiscountBps is the ONE definition of "does the discount apply at
// now": bps > 0 and (no expiry or expiry strictly after now). At the expiry
// instant itself the discount is already off.
func EffectiveDiscountBps(bps int32, until *time.Time, now time.Time) int32 {
	if bps <= 0 {
		return 0
	}
	if until != nil && !until.After(now) {
		return 0
	}
	return bps
}

func (s *Store) AccountDiscount(ctx context.Context, accountID string) (AccountDiscount, error) {
	r, err := s.q.AccountDiscount(ctx, accountID)
	if err != nil {
		return AccountDiscount{}, err
	}
	d := AccountDiscount{Bps: r.DiscountBps, Note: r.DiscountNote}
	if r.DiscountUntil.Valid {
		u := r.DiscountUntil.Time.UTC()
		d.Until = &u
	}
	return d, nil
}

// SetAccountDiscount stores bps/until/note verbatim. Validation (ceiling,
// required expiry) lives in the API layer — the store is not the policy.
func (s *Store) SetAccountDiscount(ctx context.Context, accountID string, bps int32, until *time.Time, note string) error {
	var u pgtype.Timestamptz
	if until != nil {
		u = pgtype.Timestamptz{Time: until.UTC(), Valid: true}
	}
	return s.q.SetAccountDiscount(ctx, sqlc.SetAccountDiscountParams{
		DiscountBps:   bps,
		DiscountUntil: u,
		DiscountNote:  note,
		ID:            accountID,
	})
}

// ListActiveDiscounts returns accountID -> bps for every discount that applies
// at now. Billers call it once per sweep.
func (s *Store) ListActiveDiscounts(ctx context.Context, now time.Time) (map[string]int32, error) {
	rows, err := s.q.ListActiveDiscounts(ctx, pgtype.Timestamptz{Time: now.UTC(), Valid: true})
	if err != nil {
		return nil, err
	}
	out := make(map[string]int32, len(rows))
	for _, r := range rows {
		out[r.ID] = r.DiscountBps
	}
	return out, nil
}

// ListDiscountsExpiringBetween returns discounts whose expiry is in (from, to].
func (s *Store) ListDiscountsExpiringBetween(ctx context.Context, from, to time.Time) ([]ExpiringDiscount, error) {
	rows, err := s.q.ListDiscountsExpiringBetween(ctx, sqlc.ListDiscountsExpiringBetweenParams{
		FromTs: pgtype.Timestamptz{Time: from.UTC(), Valid: true},
		ToTs:   pgtype.Timestamptz{Time: to.UTC(), Valid: true},
	})
	if err != nil {
		return nil, err
	}
	out := make([]ExpiringDiscount, 0, len(rows))
	for _, r := range rows {
		out = append(out, ExpiringDiscount{
			AccountID: r.ID,
			Bps:       r.DiscountBps,
			Until:     r.DiscountUntil.Time.UTC(),
			Note:      r.DiscountNote,
		})
	}
	return out, nil
}

// ClaimEvent is the exported once-only claim on the webhook_events dedup table
// (the same table flat-day and resize charges dedup on). true = first claim.
func (s *Store) ClaimEvent(ctx context.Context, eventID string) (bool, error) {
	n, err := s.q.InsertWebhookEvent(ctx, eventID)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// AccountCreatedAt returns when the account was created (zero time if the row
// carries none). The EMERALD promo (api/emerald.go) is for accounts created on
// or after its start only.
func (s *Store) AccountCreatedAt(ctx context.Context, accountID string) (time.Time, error) {
	t, err := s.q.AccountCreatedAt(ctx, accountID)
	if err != nil {
		return time.Time{}, err
	}
	if !t.Valid {
		return time.Time{}, nil
	}
	return t.Time, nil
}
