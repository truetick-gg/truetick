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

type fakeInsights struct {
	ledger   []store.LedgerBucket
	counts   []store.CountBucket
	distinct store.DistinctCounts
	events   []store.ActivityEvent
	typeCnt  map[string]int64
	signups  []store.SignupAccount

	ledgerCalls  [][2]time.Time
	lastBucket   string
	lastFilter   store.ActivityFilter
	rosterOrders []string
}

func (f *fakeInsights) LedgerBuckets(_ context.Context, from, to time.Time, bucket string) ([]store.LedgerBucket, error) {
	f.ledgerCalls = append(f.ledgerCalls, [2]time.Time{from, to})
	f.lastBucket = bucket
	return f.ledger, nil
}
func (f *fakeInsights) CountBuckets(_ context.Context, _, _ time.Time, _ string) ([]store.CountBucket, error) {
	return f.counts, nil
}
func (f *fakeInsights) DistinctCounts(_ context.Context, _, _ time.Time) (store.DistinctCounts, error) {
	return f.distinct, nil
}
func (f *fakeInsights) Coverage(_ context.Context) (store.AnalyticsCoverage, error) {
	return store.AnalyticsCoverage{}, nil
}
func (f *fakeInsights) AccountRoster(_ context.Context, _, _ time.Time, orderBy string, _ int) ([]store.RosterRow, error) {
	f.rosterOrders = append(f.rosterOrders, orderBy)
	return nil, nil
}
func (f *fakeInsights) Activity(_ context.Context, flt store.ActivityFilter) ([]store.ActivityEvent, error) {
	f.lastFilter = flt
	if len(f.events) > flt.Limit {
		return f.events[:flt.Limit], nil
	}
	return f.events, nil
}
func (f *fakeInsights) ActivityTypeCounts(_ context.Context, _, _ time.Time, _ string) (map[string]int64, error) {
	return f.typeCnt, nil
}
func (f *fakeInsights) SignupAccounts(_ context.Context, _, _ time.Time) ([]store.SignupAccount, error) {
	return f.signups, nil
}

func insightsSvc(fi *fakeInsights) *Service {
	svc := newAdminSvc(&fakeAdmin{})
	if fi != nil {
		svc.SetAdminInsightsStore(fi)
	}
	return svc
}

func aday(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestResolveAnalyticsRange(t *testing.T) {
	now := time.Date(2026, 11, 7, 15, 30, 0, 0, time.UTC)
	cases := []struct {
		name, from, to   string
		wantFrom, wantTo string
		wantDays         int
		wantCode         codes.Code
	}{
		{"default last 30 days", "", "", "2026-10-09", "2026-11-07", 30, codes.OK},
		{"explicit", "2026-11-01", "2026-11-03", "2026-11-01", "2026-11-03", 3, codes.OK},
		{"single day", "2026-11-05", "2026-11-05", "2026-11-05", "2026-11-05", 1, codes.OK},
		{"to only", "", "2026-10-31", "2026-10-02", "2026-10-31", 30, codes.OK},
		{"future to clamped", "2026-11-01", "2027-01-01", "2026-11-01", "2026-11-07", 7, codes.OK},
		{"from after to", "2026-11-05", "2026-11-01", "", "", 0, codes.InvalidArgument},
		{"garbage", "yesterday", "", "", "", 0, codes.InvalidArgument},
		{"too long", "2024-01-01", "2026-11-07", "", "", 0, codes.InvalidArgument},
	}
	for _, c := range cases {
		r, err := resolveAnalyticsRange(c.from, c.to, now)
		if status.Code(err) != c.wantCode {
			t.Fatalf("%s: code %v, want %v", c.name, status.Code(err), c.wantCode)
		}
		if err != nil {
			continue
		}
		if dayString(r.from) != c.wantFrom || dayString(r.to) != c.wantTo || r.days != c.wantDays {
			t.Errorf("%s: got %s..%s (%d), want %s..%s (%d)", c.name, dayString(r.from), dayString(r.to), r.days, c.wantFrom, c.wantTo, c.wantDays)
		}
	}
}

func TestAnalyticsRangePreviousAndEnd(t *testing.T) {
	r := analyticsRange{from: aday("2026-11-01"), to: aday("2026-11-07"), days: 7}
	p := r.previous()
	if dayString(p.from) != "2026-10-25" || dayString(p.to) != "2026-10-31" || p.days != 7 {
		t.Fatalf("previous = %s..%s", dayString(p.from), dayString(p.to))
	}
	if !r.end().Equal(aday("2026-11-08")) {
		t.Fatalf("end = %v, want exclusive midnight after the last day", r.end())
	}
}

func TestResolveAnalyticsBucket(t *testing.T) {
	for _, c := range []struct {
		in   string
		days int
		want string
		code codes.Code
	}{
		{"", 30, "day", codes.OK}, {"", 92, "day", codes.OK}, {"", 93, "week", codes.OK},
		{"week", 7, "week", codes.OK}, {"day", 365, "day", codes.OK},
		{"month", 30, "", codes.InvalidArgument},
		{"day'); DROP TABLE ledger;--", 30, "", codes.InvalidArgument},
	} {
		got, err := resolveAnalyticsBucket(c.in, c.days)
		if status.Code(err) != c.code || got != c.want {
			t.Errorf("bucket(%q,%d) = %q,%v; want %q,%v", c.in, c.days, got, status.Code(err), c.want, c.code)
		}
	}
}

func TestOverviewSumsBucketsAndQueriesPreviousPeriod(t *testing.T) {
	fi := &fakeInsights{
		ledger: []store.LedgerBucket{
			{Bucket: aday("2026-11-01"), Category: "payment", Micros: 5_000_000, Count: 1},
			{Bucket: aday("2026-11-02"), Category: "payment", Micros: 10_000_000, Count: 2},
			{Bucket: aday("2026-11-02"), Category: "charge_flat", Micros: -3_000_000, Count: 4},
		},
		counts: []store.CountBucket{
			{Bucket: aday("2026-11-01"), Metric: "signup", Count: 3},
			{Bucket: aday("2026-11-02"), Metric: "signup", Count: 4},
		},
		distinct: store.DistinctCounts{Payers: 2, FirstPayers: 1, BilledAccounts: 5, BilledServers: 6},
	}
	svc := insightsSvc(fi)
	resp, err := svc.AdminAnalyticsOverview(platformCtx(adminAcct), &pb.AdminAnalyticsOverviewRequest{From: "2026-11-01", To: "2026-11-02"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.From != "2026-11-01" || resp.To != "2026-11-02" || resp.PrevFrom != "2026-10-30" || resp.PrevTo != "2026-10-31" || resp.Bucket != "day" {
		t.Fatalf("range echo: %+v", resp)
	}
	amounts := map[string]*pb.AnalyticsAmount{}
	for _, a := range resp.Current.Ledger {
		amounts[a.Category] = a
	}
	if a := amounts["payment"]; a == nil || a.Micros != 15_000_000 || a.Count != 3 {
		t.Errorf("payment total = %+v", a)
	}
	if a := amounts["charge_flat"]; a == nil || a.Micros != -3_000_000 {
		t.Errorf("charge_flat total = %+v (raw sign must be kept)", a)
	}
	if len(resp.Current.Counts) != 1 || resp.Current.Counts[0].Count != 7 {
		t.Errorf("signup total = %+v", resp.Current.Counts)
	}
	if resp.Current.Payers != 2 || resp.Current.FirstPayers != 1 || resp.Current.BilledServers != 6 {
		t.Errorf("distinct = %+v", resp.Current)
	}
	if len(resp.LedgerSeries) != 3 || len(resp.CountSeries) != 2 {
		t.Errorf("series lengths %d/%d", len(resp.LedgerSeries), len(resp.CountSeries))
	}
	// Two ledger reads: current [11-01, 11-03) and previous [10-30, 11-01).
	if len(fi.ledgerCalls) != 2 ||
		!fi.ledgerCalls[0][0].Equal(aday("2026-11-01")) || !fi.ledgerCalls[0][1].Equal(aday("2026-11-03")) ||
		!fi.ledgerCalls[1][0].Equal(aday("2026-10-30")) || !fi.ledgerCalls[1][1].Equal(aday("2026-11-01")) {
		t.Errorf("ledger calls = %v", fi.ledgerCalls)
	}
	if len(fi.rosterOrders) != 2 || fi.rosterOrders[0] != "paid" || fi.rosterOrders[1] != "spend" {
		t.Errorf("roster orders = %v", fi.rosterOrders)
	}
}

func TestAnalyticsV2RequiresStore(t *testing.T) {
	svc := insightsSvc(nil)
	ctx := platformCtx(adminAcct)
	if _, err := svc.AdminAnalyticsOverview(ctx, &pb.AdminAnalyticsOverviewRequest{}); status.Code(err) != codes.Internal {
		t.Errorf("overview without store: %v", err)
	}
	if _, err := svc.AdminAnalyticsActivity(ctx, &pb.AdminAnalyticsActivityRequest{}); status.Code(err) != codes.Internal {
		t.Errorf("activity without store: %v", err)
	}
	if _, err := svc.AdminAnalyticsCohorts(ctx, &pb.AdminAnalyticsCohortsRequest{}); status.Code(err) != codes.Internal {
		t.Errorf("cohorts without store: %v", err)
	}
}

func TestActivityValidatesAndPages(t *testing.T) {
	ev := func(ref string) store.ActivityEvent {
		return store.ActivityEvent{TS: aday("2026-11-01"), Type: "payment", Ref: ref}
	}
	fi := &fakeInsights{
		events:  []store.ActivityEvent{ev("l3"), ev("l2"), ev("l1")},
		typeCnt: map[string]int64{"payment": 3, "signup": 0},
	}
	svc := insightsSvc(fi)
	ctx := platformCtx(adminAcct)

	if _, err := svc.AdminAnalyticsActivity(ctx, &pb.AdminAnalyticsActivityRequest{Types: []string{"bogus"}}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("unknown type: %v", err)
	}
	if _, err := svc.AdminAnalyticsActivity(ctx, &pb.AdminAnalyticsActivityRequest{Offset: -1}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("negative offset: %v", err)
	}

	resp, err := svc.AdminAnalyticsActivity(ctx, &pb.AdminAnalyticsActivityRequest{Limit: 2, Types: []string{"payment"}, Query: "  a@b.c  "})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.HasMore || len(resp.Events) != 2 || resp.Limit != 2 {
		t.Errorf("page: hasMore=%v len=%d limit=%d", resp.HasMore, len(resp.Events), resp.Limit)
	}
	if fi.lastFilter.Limit != 3 || fi.lastFilter.Query != "a@b.c" || len(fi.lastFilter.Types) != 1 {
		t.Errorf("filter forwarded = %+v", fi.lastFilter)
	}
	if len(resp.TypeCounts) != 1 || resp.TypeCounts[0].Metric != "payment" {
		t.Errorf("type counts should drop zero types: %+v", resp.TypeCounts)
	}

	resp, err = svc.AdminAnalyticsActivity(ctx, &pb.AdminAnalyticsActivityRequest{Limit: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Limit != activityMaxLimit || resp.HasMore {
		t.Errorf("limit cap: %d hasMore=%v", resp.Limit, resp.HasMore)
	}
}

func TestBuildCohorts(t *testing.T) {
	at := func(s string) *time.Time { v := aday(s); return &v }
	r := analyticsRange{from: aday("2026-10-28"), to: aday("2026-11-07"), days: 11}
	accts := []store.SignupAccount{
		// Week of Mon 10-26.
		{ID: "a1", CreatedAt: aday("2026-10-28"), ReferralSource: " Discord ", UTMSource: "chatgpt.com",
			FirstServerAt: at("2026-10-28"), FirstUsageAt: at("2026-10-29"), FirstPaidAt: at("2026-10-30"), PaidMicros: 5_000_000},
		{ID: "a2", CreatedAt: aday("2026-11-01"), ReferralSource: "discord"},
		// Week of Mon 11-02.
		{ID: "a3", CreatedAt: aday("2026-11-03"), FirstServerAt: at("2026-11-03"), FirstPaidAt: at("2026-11-07"), PaidMicros: 10_000_000},
	}
	resp := buildCohorts(r, accts)
	if len(resp.ByWeek) != 2 || resp.ByWeek[0].Key != "2026-10-26" || resp.ByWeek[1].Key != "2026-11-02" {
		t.Fatalf("weeks = %+v", resp.ByWeek)
	}
	w0 := resp.ByWeek[0]
	if w0.Signups != 2 || w0.CreatedServer != 1 || w0.BilledUsage != 1 || w0.Paid != 1 || w0.PaidMicros != 5_000_000 {
		t.Errorf("week0 = %+v", w0)
	}
	if w0.MedianDaysToPay == nil || *w0.MedianDaysToPay != 2 {
		t.Errorf("week0 median = %v, want 2", w0.MedianDaysToPay)
	}
	if resp.ByWeek[1].MedianDaysToPay == nil || *resp.ByWeek[1].MedianDaysToPay != 4 {
		t.Errorf("week1 median = %v, want 4", resp.ByWeek[1].MedianDaysToPay)
	}
	// "Discord" and " discord" fold together; "(none)" for the empty answer.
	if len(resp.BySource) != 2 || resp.BySource[0].Key != "discord" || resp.BySource[0].Signups != 2 || resp.BySource[1].Key != "(none)" {
		t.Errorf("sources = %+v", resp.BySource)
	}
	if resp.BySource[0].MedianDaysToPay == nil {
		t.Errorf("discord has a payer, median expected")
	}
	if len(resp.ByUtm) != 2 || resp.ByUtm[0].Key != "(none)" || resp.ByUtm[0].Signups != 2 {
		t.Errorf("utm = %+v", resp.ByUtm)
	}
}

func TestBuildCohortsKeepsEmptyWeeks(t *testing.T) {
	r := analyticsRange{from: aday("2026-10-01"), to: aday("2026-10-31"), days: 31}
	resp := buildCohorts(r, nil)
	// 10-01 is a Thursday → weeks start 09-28, 10-05, 10-12, 10-19, 10-26.
	if len(resp.ByWeek) != 5 || resp.ByWeek[0].Key != "2026-09-28" || resp.ByWeek[4].Key != "2026-10-26" {
		t.Fatalf("weeks = %+v", resp.ByWeek)
	}
	for _, w := range resp.ByWeek {
		if w.Signups != 0 || w.MedianDaysToPay != nil {
			t.Errorf("empty week %s = %+v", w.Key, w)
		}
	}
}

func TestWeekStartIsMonday(t *testing.T) {
	for in, want := range map[string]string{
		"2026-11-02": "2026-11-02", // Monday
		"2026-11-08": "2026-11-02", // Sunday
		"2026-11-07": "2026-11-02", // Saturday
	} {
		if got := dayString(weekStart(aday(in))); got != want {
			t.Errorf("weekStart(%s) = %s, want %s", in, got, want)
		}
	}
}
