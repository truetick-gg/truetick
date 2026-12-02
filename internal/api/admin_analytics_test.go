package api

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeAnalytics is an in-memory implementation of AdminAnalyticsStore. It
// records the last `days` arg seen (across every method — AdminAnalytics
// calls all seven with the same clamped value) plus the threshold/limit
// passed to PayingAccounts/TopSpenders, so tests can assert the handler
// clamps and forwards these correctly.
type fakeAnalytics struct {
	revenue []store.DayMicros
	charges []store.DayMicros
	signups []store.DayCount
	sources []store.SourceCount
	paying  []store.PayingAccount
	top     []store.PayingAccount

	active, waiting, usedNowPaying int64

	lastDays             int
	lastMinTopupMicros   int64
	lastTopSpendersLimit int
}

func (f *fakeAnalytics) RevenueByDay(_ context.Context, days int) ([]store.DayMicros, error) {
	f.lastDays = days
	return f.revenue, nil
}
func (f *fakeAnalytics) ChargesByDay(_ context.Context, days int) ([]store.DayMicros, error) {
	f.lastDays = days
	return f.charges, nil
}
func (f *fakeAnalytics) SignupsByDay(_ context.Context, days int) ([]store.DayCount, error) {
	f.lastDays = days
	return f.signups, nil
}
func (f *fakeAnalytics) SignupSources(_ context.Context, days int) ([]store.SourceCount, error) {
	f.lastDays = days
	return f.sources, nil
}
func (f *fakeAnalytics) PayingAccounts(_ context.Context, days int, minTopupMicros int64) ([]store.PayingAccount, error) {
	f.lastDays = days
	f.lastMinTopupMicros = minTopupMicros
	return f.paying, nil
}
func (f *fakeAnalytics) TopSpenders(_ context.Context, days int, limit int) ([]store.PayingAccount, error) {
	f.lastDays = days
	f.lastTopSpendersLimit = limit
	return f.top, nil
}
func (f *fakeAnalytics) FreeFunnel(_ context.Context) (active, waiting, usedNowPaying int64, err error) {
	return f.active, f.waiting, f.usedNowPaying, nil
}

// analyticsSvc builds a Service seeded with an admin role (mirrors
// forensicsSvc/newAdminSvc) and optionally wires the analytics store. A nil
// aa leaves the setter uncalled, exercising the "store not wired" path.
func analyticsSvc(fa *fakeAdmin, aa AdminAnalyticsStore) *Service {
	if fa == nil {
		fa = &fakeAdmin{}
	}
	svc := newAdminSvc(fa)
	if aa != nil {
		svc.SetAdminAnalyticsStore(aa)
	}
	return svc
}

func TestAdminAnalyticsRequiresAdmin(t *testing.T) {
	svc := analyticsSvc(nil, &fakeAnalytics{})
	if _, err := svc.AdminAnalytics(platformCtx("acc-user"), &pb.AdminAnalyticsRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin code = %v, want PermissionDenied", status.Code(err))
	}
	if _, err := svc.AdminAnalytics(context.Background(), &pb.AdminAnalyticsRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no-caller code = %v, want PermissionDenied", status.Code(err))
	}
}

// TestAdminAnalyticsNilStoreIsInternal verifies AdminAnalytics is useless
// without its store wired: the admin check must still run first (a
// non-admin gets PermissionDenied even with no store), but an admin caller
// against an unwired store gets a clear Internal, not a panic or empty
// success.
func TestAdminAnalyticsNilStoreIsInternal(t *testing.T) {
	svc := analyticsSvc(nil, nil) // setter never called
	if _, err := svc.AdminAnalytics(platformCtx("acc-user"), &pb.AdminAnalyticsRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin code = %v, want PermissionDenied (admin gate must run before the store check)", status.Code(err))
	}
	if _, err := svc.AdminAnalytics(adminCtx(), &pb.AdminAnalyticsRequest{}); status.Code(err) != codes.Internal {
		t.Fatalf("nil-store code = %v, want Internal", status.Code(err))
	}
}

// TestAdminAnalyticsClampsDays covers the window clamp: 0 -> 30 (default),
// below 7 -> 7 (floor), above 365 -> 365 (ceiling), and a normal in-range
// value passes through unchanged. Asserts both the response's `days` field
// and the value actually forwarded to the store.
func TestAdminAnalyticsClampsDays(t *testing.T) {
	cases := []struct {
		name string
		in   int32
		want int32
	}{
		{"zero defaults to 30", 0, 30},
		{"negative defaults to 30", -5, 30},
		{"below floor clamps to 7", 3, 7},
		{"above ceiling clamps to 365", 1000, 365},
		{"in-range passes through", 90, 90},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fa := &fakeAnalytics{}
			svc := analyticsSvc(nil, fa)
			r, err := svc.AdminAnalytics(adminCtx(), &pb.AdminAnalyticsRequest{Days: tc.in})
			if err != nil {
				t.Fatalf("AdminAnalytics: %v", err)
			}
			if r.Days != tc.want {
				t.Fatalf("response Days = %d, want %d", r.Days, tc.want)
			}
			if int32(fa.lastDays) != tc.want {
				t.Fatalf("store saw days = %d, want %d", fa.lastDays, tc.want)
			}
		})
	}
}

// TestAdminAnalyticsPassesThresholdAndLimit verifies the paying-account money
// bar (>= $5 real Paddle money) and the top-spenders row cap are the
// documented constants, not caller-controlled.
func TestAdminAnalyticsPassesThresholdAndLimit(t *testing.T) {
	fa := &fakeAnalytics{}
	svc := analyticsSvc(nil, fa)
	if _, err := svc.AdminAnalytics(adminCtx(), &pb.AdminAnalyticsRequest{}); err != nil {
		t.Fatalf("AdminAnalytics: %v", err)
	}
	if fa.lastMinTopupMicros != 5_000_000 {
		t.Fatalf("minTopupMicros = %d, want 5_000_000", fa.lastMinTopupMicros)
	}
	if fa.lastTopSpendersLimit != 10 {
		t.Fatalf("topSpenders limit = %d, want 10", fa.lastTopSpendersLimit)
	}
}

// TestAdminAnalyticsMapsSeriesAndRoster proves every field the store returns
// makes it through to the response, with day formatting normalized to UTC
// "YYYY-MM-DD" REGARDLESS of the time.Time's original location (a Day stored
// at 2026-03-06T00:30 JST is still 2026-03-05 UTC — proves the handler calls
// .UTC() before formatting, not just .Format() on whatever zone it was
// handed).
func TestAdminAnalyticsMapsSeriesAndRoster(t *testing.T) {
	jst := time.FixedZone("JST", 9*3600)
	crossingDay := time.Date(2026, 3, 6, 0, 30, 0, 0, jst) // == 2026-03-05T15:30 UTC

	fa := &fakeAnalytics{
		revenue: []store.DayMicros{{Day: crossingDay, Micros: 8_000_000}},
		charges: []store.DayMicros{{Day: crossingDay, Micros: 1_500_000}},
		signups: []store.DayCount{{Day: crossingDay, Count: 3}},
		sources: []store.SourceCount{{Source: "reddit", Count: 2}, {Source: "(none)", Count: 1}},
		paying: []store.PayingAccount{
			{AccountID: "acc-a", Email: "a@x.com", TopupMicros: 6_000_000, SpendMicros: 1_000_000},
		},
		top: []store.PayingAccount{
			{AccountID: "acc-big", Email: "big@x.com", TopupMicros: 0, SpendMicros: 9_000_000},
		},
		active: 2, waiting: 5, usedNowPaying: 1,
	}
	svc := analyticsSvc(nil, fa)

	r, err := svc.AdminAnalytics(adminCtx(), &pb.AdminAnalyticsRequest{Days: 30})
	if err != nil {
		t.Fatalf("AdminAnalytics: %v", err)
	}

	wantDay := "2026-03-05"
	if len(r.RevenueByDay) != 1 || r.RevenueByDay[0].Day != wantDay || r.RevenueByDay[0].Micros != 8_000_000 {
		t.Fatalf("RevenueByDay = %+v, want day=%s micros=8000000", r.RevenueByDay, wantDay)
	}
	if len(r.ChargesByDay) != 1 || r.ChargesByDay[0].Day != wantDay || r.ChargesByDay[0].Micros != 1_500_000 {
		t.Fatalf("ChargesByDay = %+v", r.ChargesByDay)
	}
	if len(r.SignupsByDay) != 1 || r.SignupsByDay[0].Day != wantDay || r.SignupsByDay[0].Count != 3 {
		t.Fatalf("SignupsByDay = %+v", r.SignupsByDay)
	}
	if len(r.SignupSources) != 2 || r.SignupSources[0].Source != "reddit" || r.SignupSources[0].Count != 2 {
		t.Fatalf("SignupSources = %+v", r.SignupSources)
	}
	if len(r.Paying) != 1 || r.Paying[0].AccountId != "acc-a" || r.Paying[0].Email != "a@x.com" ||
		r.Paying[0].TopupMicros != 6_000_000 || r.Paying[0].SpendMicros != 1_000_000 {
		t.Fatalf("Paying = %+v", r.Paying)
	}
	if len(r.TopSpenders) != 1 || r.TopSpenders[0].AccountId != "acc-big" || r.TopSpenders[0].SpendMicros != 9_000_000 {
		t.Fatalf("TopSpenders = %+v", r.TopSpenders)
	}
	if r.FreeActive != 2 || r.FreeWaitlist != 5 || r.FreeUsedNowPaying != 1 {
		t.Fatalf("free funnel = active=%d waitlist=%d used=%d, want 2/5/1", r.FreeActive, r.FreeWaitlist, r.FreeUsedNowPaying)
	}
}

// TestAdminGetStatsUsesPaddleOnlyTopups proves the Overview honesty fix:
// AdminGetStats.TopupMicros must come from SumPaddleTopupsSince, NOT from
// SumLedgerKindSince(ctx, "topup", days) — the latter also counts promo/
// admin/signup/referral credit. fakeAdmin is set up so the two methods
// return DISTINCT values; only the paddle-only one may land in the response.
func TestAdminGetStatsUsesPaddleOnlyTopups(t *testing.T) {
	distinctPaddle := int64(4_200_000)
	fa := &fakeAdmin{
		users: 1, usersNew: 0,
		sums:         map[string]int64{"topup": 99_000_000, "accrual": 0, "flat": 0}, // includes promo/admin credit — must NOT surface
		paddleTopups: &distinctPaddle,
	}
	svc := newAdminSvc(fa)
	r, err := svc.AdminGetStats(adminCtx(), &pb.AdminGetStatsRequest{})
	if err != nil {
		t.Fatalf("AdminGetStats: %v", err)
	}
	if r.TopupMicros != distinctPaddle {
		t.Fatalf("TopupMicros = %d, want %d (the paddle-only sum, not sums[\"topup\"]=99_000_000)", r.TopupMicros, distinctPaddle)
	}
}
