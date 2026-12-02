package store

import (
	"context"
	"time"

	"mchost/internal/store/sqlc"
)

// DayMicros is one day's µ$ total (revenue or charges), used by admin
// analytics time series.
type DayMicros struct {
	Day    time.Time
	Micros int64
}

// DayCount is one day's row count (e.g. signups), used by admin analytics
// time series.
type DayCount struct {
	Day   time.Time
	Count int64
}

// SourceCount is a count bucketed by a label (e.g. referral source).
type SourceCount struct {
	Source string
	Count  int64
}

// PayingAccount is one account's real-money topups vs. real usage spend in a
// window (µ$, both non-negative here regardless of the underlying ledger
// sign convention).
type PayingAccount struct {
	AccountID, Email         string
	TopupMicros, SpendMicros int64
}

// RevenueByDay returns real money received per day over the last N days:
// paddle-noted topups plus refunds, net (refunds are negative — no abs()).
// kind='topup' alone is NOT enough — promo/signup/referral credits share it
// and are not money; note LIKE 'paddle:%' is the actual money marker.
func (s *Store) RevenueByDay(ctx context.Context, days int) ([]DayMicros, error) {
	rows, err := s.q.AnalyticsRevenueByDay(ctx, int32(days))
	if err != nil {
		return nil, err
	}
	out := make([]DayMicros, 0, len(rows))
	for _, r := range rows {
		out = append(out, DayMicros{Day: r.Day.Time, Micros: r.Micros})
	}
	return out, nil
}

// ChargesByDay returns real service usage charged per day over the last N
// days: accrual (metered) + flat (daily flat-plan) ledger kinds, reported
// positive (both write negative amounts against the wallet).
func (s *Store) ChargesByDay(ctx context.Context, days int) ([]DayMicros, error) {
	rows, err := s.q.AnalyticsChargesByDay(ctx, int32(days))
	if err != nil {
		return nil, err
	}
	out := make([]DayMicros, 0, len(rows))
	for _, r := range rows {
		out = append(out, DayMicros{Day: r.Day.Time, Micros: r.Micros})
	}
	return out, nil
}

// SignupsByDay returns new-account counts per day over the last N days,
// excluding the legacy boot-time 'default' account (internal/api/admin.go
// systemAccountID — not a real signup).
func (s *Store) SignupsByDay(ctx context.Context, days int) ([]DayCount, error) {
	rows, err := s.q.AnalyticsSignupsByDay(ctx, int32(days))
	if err != nil {
		return nil, err
	}
	out := make([]DayCount, 0, len(rows))
	for _, r := range rows {
		out = append(out, DayCount{Day: r.Day.Time, Count: r.Cnt})
	}
	return out, nil
}

// SignupSources buckets new-account counts by referral_source over the last
// N days (NULL bucketed as "(none)"), excluding 'default'.
func (s *Store) SignupSources(ctx context.Context, days int) ([]SourceCount, error) {
	rows, err := s.q.AnalyticsSignupSources(ctx, int32(days))
	if err != nil {
		return nil, err
	}
	out := make([]SourceCount, 0, len(rows))
	for _, r := range rows {
		out = append(out, SourceCount{Source: r.Source, Count: r.Cnt})
	}
	return out, nil
}

// PayingAccounts returns accounts that are "paying" in the last N days: real
// paddle money >= minTopupMicros AND real service usage (charges) in the
// same window. Promo/signup/referral credit is not money and never
// satisfies the topup side of this predicate. Excludes 'default'.
func (s *Store) PayingAccounts(ctx context.Context, days int, minTopupMicros int64) ([]PayingAccount, error) {
	rows, err := s.q.AnalyticsPayingAccounts(ctx, sqlc.AnalyticsPayingAccountsParams{
		Days: int32(days), MinTopupMicros: minTopupMicros,
	})
	if err != nil {
		return nil, err
	}
	out := make([]PayingAccount, 0, len(rows))
	for _, r := range rows {
		out = append(out, PayingAccount{AccountID: r.ID, Email: r.Email, TopupMicros: r.TopupMicros, SpendMicros: r.SpendMicros})
	}
	return out, nil
}

// TopSpenders returns the top `limit` accounts by real usage spend (accrual
// + flat) in the last N days, excluding 'default'. TopupMicros is always 0
// here (this ranks by spend, not by money in) — callers wanting both sides
// combine with PayingAccounts.
func (s *Store) TopSpenders(ctx context.Context, days int, limit int) ([]PayingAccount, error) {
	rows, err := s.q.AnalyticsTopSpenders(ctx, sqlc.AnalyticsTopSpendersParams{
		Days: int32(days), MaxRows: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]PayingAccount, 0, len(rows))
	for _, r := range rows {
		out = append(out, PayingAccount{AccountID: r.ID, Email: r.Email, TopupMicros: r.TopupMicros, SpendMicros: r.SpendMicros})
	}
	return out, nil
}

// FreeFunnel returns three honest-scarcity counters: active free-plan
// servers, unclaimed waitlist entries, and the number of distinct accounts
// that used the free tier (free_awake_usage) and ALSO have real paddle
// money — a proxy for accounts with both free-tier usage and Paddle
// top-ups (no ordering/causality between the two is implied or measured).
func (s *Store) FreeFunnel(ctx context.Context) (active, waiting, usedNowPaying int64, err error) {
	row, err := s.q.AnalyticsFreeFunnel(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	return row.FreeActive, row.FreeWaiting, row.FreeUsedNowPaying, nil
}
