package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// AdminAnalyticsStore is the subset of *store.Store the admin growth-dashboard
// analytics RPC needs (admin analytics, slice 4, Task 2) — the seven
// aggregate methods added by Task 1 (internal/store/analytics.go).
type AdminAnalyticsStore interface {
	RevenueByDay(ctx context.Context, days int) ([]store.DayMicros, error)
	ChargesByDay(ctx context.Context, days int) ([]store.DayMicros, error)
	SignupsByDay(ctx context.Context, days int) ([]store.DayCount, error)
	SignupSources(ctx context.Context, days int) ([]store.SourceCount, error)
	PayingAccounts(ctx context.Context, days int, minTopupMicros int64) ([]store.PayingAccount, error)
	TopSpenders(ctx context.Context, days int, limit int) ([]store.PayingAccount, error)
	FreeFunnel(ctx context.Context) (active, waiting, usedNowPaying int64, err error)
}

// SetAdminAnalyticsStore wires the admin analytics store (optional dependency,
// same convention as SetAdminOpsStore/SetForensicsStore). nil (the default)
// means AdminAnalytics returns Internal — unlike AdminOpsStore's fail-open
// freeze pre-checks, there is no meaningful degraded behavior for a dashboard
// RPC with no data source: this RPC is useless without it.
func (s *Service) SetAdminAnalyticsStore(a AdminAnalyticsStore) { s.adminAnalytics = a }

const (
	// payingMinTopupMicros is the growth-sprint "paying" bar: >= $5 of REAL
	// Paddle money (paddle-noted topups net of refunds — see
	// AnalyticsPayingAccounts/PayingAccounts) in-window, AND real service
	// usage (accrual+flat charges) in the same window.
	payingMinTopupMicros = 5_000_000
	// topSpendersLimit caps the top-spenders roster returned by AdminAnalytics.
	topSpendersLimit = 10
)

// AdminAnalytics returns the admin growth-dashboard aggregates: revenue/
// charges/signups time series, signup sources, the paying-account roster,
// top spenders by usage, and the free-tier funnel counters.
func (s *Service) AdminAnalytics(ctx context.Context, r *pb.AdminAnalyticsRequest) (*pb.AdminAnalyticsResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	if s.adminAnalytics == nil {
		log.Printf("AdminAnalytics: adminAnalytics store not wired")
		return nil, status.Error(codes.Internal, "internal error")
	}
	days := clampAnalyticsDays(r.Days)

	revenue, err := s.adminAnalytics.RevenueByDay(ctx, days)
	if err != nil {
		log.Printf("AdminAnalytics: revenue by day: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	charges, err := s.adminAnalytics.ChargesByDay(ctx, days)
	if err != nil {
		log.Printf("AdminAnalytics: charges by day: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	signups, err := s.adminAnalytics.SignupsByDay(ctx, days)
	if err != nil {
		log.Printf("AdminAnalytics: signups by day: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	sources, err := s.adminAnalytics.SignupSources(ctx, days)
	if err != nil {
		log.Printf("AdminAnalytics: signup sources: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	paying, err := s.adminAnalytics.PayingAccounts(ctx, days, payingMinTopupMicros)
	if err != nil {
		log.Printf("AdminAnalytics: paying accounts: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	topSpenders, err := s.adminAnalytics.TopSpenders(ctx, days, topSpendersLimit)
	if err != nil {
		log.Printf("AdminAnalytics: top spenders: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	active, waiting, usedNowPaying, err := s.adminAnalytics.FreeFunnel(ctx)
	if err != nil {
		log.Printf("AdminAnalytics: free funnel: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	out := &pb.AdminAnalyticsResponse{
		RevenueByDay:      dayPointsFromMicros(revenue),
		ChargesByDay:      dayPointsFromMicros(charges),
		SignupsByDay:      dayPointsFromCounts(signups),
		Paying:            payingAccountsToPB(paying),
		TopSpenders:       payingAccountsToPB(topSpenders),
		FreeActive:        active,
		FreeWaitlist:      waiting,
		FreeUsedNowPaying: usedNowPaying,
		Days:              int32(days),
	}
	for _, src := range sources {
		out.SignupSources = append(out.SignupSources, &pb.SourceCount{Source: src.Source, Count: src.Count})
	}
	return out, nil
}

// clampAnalyticsDays applies the admin analytics window rule: 0 (or
// negative) -> 30, then clamped to [7, 365].
func clampAnalyticsDays(days int32) int {
	d := int(days)
	if d <= 0 {
		d = 30
	}
	if d < 7 {
		d = 7
	}
	if d > 365 {
		d = 365
	}
	return d
}

// dayPointsFromMicros maps a money time series to DayPoint (count left at
// its zero value). Day formatting normalizes to UTC before formatting —
// analytics.go's Day is already UTC-pinned, but calling .UTC() here makes
// that invariant load-bearing at the call site too, not just upstream.
func dayPointsFromMicros(rows []store.DayMicros) []*pb.DayPoint {
	out := make([]*pb.DayPoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, &pb.DayPoint{Day: r.Day.UTC().Format("2006-01-02"), Micros: r.Micros})
	}
	return out
}

// dayPointsFromCounts maps a count time series (e.g. signups) to DayPoint
// (micros left at its zero value).
func dayPointsFromCounts(rows []store.DayCount) []*pb.DayPoint {
	out := make([]*pb.DayPoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, &pb.DayPoint{Day: r.Day.UTC().Format("2006-01-02"), Count: r.Count})
	}
	return out
}

// payingAccountsToPB maps the shared store.PayingAccount shape (used by both
// PayingAccounts and TopSpenders) to the pb.PayingAccount roster row.
func payingAccountsToPB(rows []store.PayingAccount) []*pb.PayingAccount {
	out := make([]*pb.PayingAccount, 0, len(rows))
	for _, r := range rows {
		out = append(out, &pb.PayingAccount{
			AccountId:   r.AccountID,
			Email:       r.Email,
			TopupMicros: r.TopupMicros,
			SpendMicros: r.SpendMicros,
		})
	}
	return out
}
