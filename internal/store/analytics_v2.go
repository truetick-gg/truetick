package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// Admin analytics v2 (overview / activity / cohorts). Every method takes a
// half-open [from, to) range; the API layer builds it from inclusive UTC
// calendar days. Ledger classification lives in SQL (query.sql, the CASE in
// AnalyticsLedgerBuckets / AnalyticsActivity / AnalyticsActivityTypeCounts).

// LedgerBucket is one (bucket, category) ledger aggregate. Micros is the raw
// ledger sum: charges, clawbacks and refunds stay negative.
type LedgerBucket struct {
	Bucket   time.Time
	Category string
	Micros   int64
	Count    int64
}

// CountBucket is one (bucket, metric) event count.
type CountBucket struct {
	Bucket time.Time
	Metric string
	Count  int64
}

// DistinctCounts are the range totals that cannot be summed from buckets.
type DistinctCounts struct {
	Payers, FirstPayers, BilledAccounts, BilledServers int64
}

// AnalyticsCoverage is the earliest row each analytics source holds (nil =
// the source is empty).
type AnalyticsCoverage struct {
	LedgerSince, AccountsSince, ServerCreateSince, ServerEventsSince *time.Time
}

// RosterRow is one account's money/credit/spend in a range.
type RosterRow struct {
	AccountID, Email                      string
	CreatedAt                             time.Time
	PaidMicros, CreditMicros, SpendMicros int64
	FirstPaidAt                           *time.Time
}

// ActivityEvent is one row of the unified admin activity feed.
type ActivityEvent struct {
	TS                              time.Time
	Type, AccountID, Email          string
	ServerID, Hostname, Detail, Ref string
	AmountMicros                    int64
}

// ActivityFilter selects a page of the activity feed.
type ActivityFilter struct {
	From, To      time.Time
	Types         []string // empty = all
	Query         string   // account id, server id or email substring; "" = all
	Limit, Offset int
}

// SignupAccount is one account created in a range with its all-time
// conversion milestones (nil = never happened).
type SignupAccount struct {
	ID                                       string
	CreatedAt                                time.Time
	ReferralSource, UTMSource                string
	FirstServerAt, FirstUsageAt, FirstPaidAt *time.Time
	PaidMicros                               int64
}

func tstz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func optTime(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

// LedgerBuckets aggregates the ledger per (bucket, category). bucket must be
// "day" or "week" (validated by the caller).
func (s *Store) LedgerBuckets(ctx context.Context, from, to time.Time, bucket string) ([]LedgerBucket, error) {
	rows, err := s.q.AnalyticsLedgerBuckets(ctx, sqlc.AnalyticsLedgerBucketsParams{Bucket: bucket, FromTs: tstz(from), ToTs: tstz(to)})
	if err != nil {
		return nil, err
	}
	out := make([]LedgerBucket, 0, len(rows))
	for _, r := range rows {
		out = append(out, LedgerBucket{Bucket: r.Bucket.Time, Category: r.Category, Micros: r.Micros, Count: r.Cnt})
	}
	return out, nil
}

// CountBuckets counts signups, server creates/deletes and wake/start events
// per (bucket, metric).
func (s *Store) CountBuckets(ctx context.Context, from, to time.Time, bucket string) ([]CountBucket, error) {
	rows, err := s.q.AnalyticsCountBuckets(ctx, sqlc.AnalyticsCountBucketsParams{Bucket: bucket, FromTs: tstz(from), ToTs: tstz(to)})
	if err != nil {
		return nil, err
	}
	out := make([]CountBucket, 0, len(rows))
	for _, r := range rows {
		out = append(out, CountBucket{Bucket: r.Bucket.Time, Metric: r.Metric, Count: r.Cnt})
	}
	return out, nil
}

// DistinctCounts returns payers / first-time payers / billed accounts and
// servers in range.
func (s *Store) DistinctCounts(ctx context.Context, from, to time.Time) (DistinctCounts, error) {
	r, err := s.q.AnalyticsDistinctCounts(ctx, sqlc.AnalyticsDistinctCountsParams{FromTs: tstz(from), ToTs: tstz(to)})
	if err != nil {
		return DistinctCounts{}, err
	}
	return DistinctCounts{Payers: r.Payers, FirstPayers: r.FirstPayers, BilledAccounts: r.BilledAccounts, BilledServers: r.BilledServers}, nil
}

// Coverage returns the earliest row of each analytics source.
func (s *Store) Coverage(ctx context.Context) (AnalyticsCoverage, error) {
	r, err := s.q.AnalyticsCoverage(ctx)
	if err != nil {
		return AnalyticsCoverage{}, err
	}
	return AnalyticsCoverage{
		LedgerSince:       optTime(r.LedgerSince),
		AccountsSince:     optTime(r.AccountsSince),
		ServerCreateSince: optTime(r.ServerCreateSince),
		ServerEventsSince: optTime(r.ServerEventsSince),
	}, nil
}

// AccountRoster ranks accounts in range by "spend" (usage charges) or, for
// any other orderBy, by Paddle money net of refunds.
func (s *Store) AccountRoster(ctx context.Context, from, to time.Time, orderBy string, limit int) ([]RosterRow, error) {
	rows, err := s.q.AnalyticsAccountRoster(ctx, sqlc.AnalyticsAccountRosterParams{
		FromTs: tstz(from), ToTs: tstz(to), OrderBy: orderBy, MaxRows: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]RosterRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, RosterRow{
			AccountID: r.ID, Email: r.Email, CreatedAt: r.CreatedAt.Time,
			PaidMicros: r.PaidMicros, CreditMicros: r.CreditMicros, SpendMicros: r.SpendMicros,
			FirstPaidAt: optTime(r.FirstPaidAt),
		})
	}
	return out, nil
}

// Activity returns one page of the unified activity feed, newest first.
func (s *Store) Activity(ctx context.Context, f ActivityFilter) ([]ActivityEvent, error) {
	types := f.Types
	if types == nil {
		types = []string{}
	}
	rows, err := s.q.AnalyticsActivity(ctx, sqlc.AnalyticsActivityParams{
		FromTs: tstz(f.From), ToTs: tstz(f.To), Types: types, Query: f.Query,
		MaxRows: int32(f.Limit), SkipRows: int32(f.Offset),
	})
	if err != nil {
		return nil, err
	}
	out := make([]ActivityEvent, 0, len(rows))
	for _, r := range rows {
		out = append(out, ActivityEvent{
			TS: r.Ts.Time, Type: r.Type, AccountID: r.AccountID, Email: r.Email,
			ServerID: r.ServerID, Hostname: r.Hostname, AmountMicros: r.AmountMicros,
			Detail: r.Detail, Ref: r.Ref,
		})
	}
	return out, nil
}

// ActivityTypeCounts counts the feed per type in range with the query filter
// applied (types filter not applied — these feed the filter chips).
func (s *Store) ActivityTypeCounts(ctx context.Context, from, to time.Time, query string) (map[string]int64, error) {
	rows, err := s.q.AnalyticsActivityTypeCounts(ctx, sqlc.AnalyticsActivityTypeCountsParams{FromTs: tstz(from), ToTs: tstz(to), Query: query})
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.Type] = r.Cnt
	}
	return out, nil
}

// SignupAccounts returns accounts created in range with their all-time
// conversion milestones, oldest first.
func (s *Store) SignupAccounts(ctx context.Context, from, to time.Time) ([]SignupAccount, error) {
	rows, err := s.q.AnalyticsSignupAccounts(ctx, sqlc.AnalyticsSignupAccountsParams{FromTs: tstz(from), ToTs: tstz(to)})
	if err != nil {
		return nil, err
	}
	out := make([]SignupAccount, 0, len(rows))
	for _, r := range rows {
		out = append(out, SignupAccount{
			ID: r.ID, CreatedAt: r.CreatedAt.Time,
			ReferralSource: r.ReferralSource, UTMSource: r.UtmSource,
			FirstServerAt: optTime(r.FirstServerAt), FirstUsageAt: optTime(r.FirstUsageAt),
			FirstPaidAt: optTime(r.FirstPaidAt), PaidMicros: r.PaidMicros,
		})
	}
	return out, nil
}
