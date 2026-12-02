package api

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// AdminInsightsStore is the subset of *store.Store behind the admin analytics
// v2 RPCs (overview / activity / cohorts). Separate from AdminAnalyticsStore
// so the v1 dashboard RPC and its fakes stay untouched.
type AdminInsightsStore interface {
	LedgerBuckets(ctx context.Context, from, to time.Time, bucket string) ([]store.LedgerBucket, error)
	CountBuckets(ctx context.Context, from, to time.Time, bucket string) ([]store.CountBucket, error)
	DistinctCounts(ctx context.Context, from, to time.Time) (store.DistinctCounts, error)
	Coverage(ctx context.Context) (store.AnalyticsCoverage, error)
	AccountRoster(ctx context.Context, from, to time.Time, orderBy string, limit int) ([]store.RosterRow, error)
	Activity(ctx context.Context, f store.ActivityFilter) ([]store.ActivityEvent, error)
	ActivityTypeCounts(ctx context.Context, from, to time.Time, query string) (map[string]int64, error)
	SignupAccounts(ctx context.Context, from, to time.Time) ([]store.SignupAccount, error)
}

// SetAdminInsightsStore wires the analytics v2 store. nil (the default) makes
// the v2 RPCs return Internal, like AdminAnalytics without its store.
func (s *Service) SetAdminInsightsStore(a AdminInsightsStore) { s.adminInsights = a }

const (
	analyticsDayLayout     = "2006-01-02"
	analyticsDefaultDays   = 30
	analyticsMaxDays       = 731
	analyticsAutoDayBucket = 92 // ranges up to this many days chart per day, longer per week
	analyticsRosterLimit   = 25
	activityDefaultLimit   = 100
	activityMaxLimit       = 500
	activityMaxOffset      = 100_000
	activityMaxQueryLen    = 200
)

// ActivityTypes is every type the activity feed can emit — ledger categories
// first (same names as the overview's ledger categories), then the
// non-ledger events. Mirrors the CASE expressions in query.sql.
var ActivityTypes = []string{
	"payment", "refund", "charge_flat", "charge_metered",
	"credit_signup", "credit_admin", "credit_clawback", "credit_promo",
	"credit_referral", "credit_contribution", "other",
	"signup", "server_create", "server_delete", "server_reap", "server_resize",
	"server_migrate", "server_auto_migrate", "server_owner_move",
	"wake", "start_error", "wake_timeout", "quota_stop",
}

var errStoreNotWired = errors.New("admin insights store not wired")

// analyticsRange is a resolved inclusive UTC day range.
type analyticsRange struct {
	from, to time.Time // midnight UTC of the first and last day (inclusive)
	days     int
}

// end is the exclusive upper bound: midnight after the last day.
func (r analyticsRange) end() time.Time { return r.to.AddDate(0, 0, 1) }

func (r analyticsRange) previous() analyticsRange {
	to := r.from.AddDate(0, 0, -1)
	return analyticsRange{from: to.AddDate(0, 0, -(r.days - 1)), to: to, days: r.days}
}

func utcDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// resolveAnalyticsRange turns the request's from/to ("YYYY-MM-DD", UTC,
// inclusive, either may be empty) into a range. Defaults: to = today,
// from = to - 29 days. A to past today is clamped to today (the future has no
// rows, and charting it would draw fake zero days).
func resolveAnalyticsRange(fromS, toS string, now time.Time) (analyticsRange, error) {
	today := utcDay(now)
	to := today
	if toS != "" {
		t, err := time.Parse(analyticsDayLayout, toS)
		if err != nil {
			return analyticsRange{}, status.Error(codes.InvalidArgument, "to must be YYYY-MM-DD")
		}
		to = t
	}
	if to.After(today) {
		to = today
	}
	from := to.AddDate(0, 0, -(analyticsDefaultDays - 1))
	if fromS != "" {
		f, err := time.Parse(analyticsDayLayout, fromS)
		if err != nil {
			return analyticsRange{}, status.Error(codes.InvalidArgument, "from must be YYYY-MM-DD")
		}
		from = f
	}
	if from.After(to) {
		return analyticsRange{}, status.Error(codes.InvalidArgument, "from must not be after to")
	}
	days := int(to.Sub(from).Hours()/24) + 1
	if days > analyticsMaxDays {
		return analyticsRange{}, status.Errorf(codes.InvalidArgument, "range is limited to %d days", analyticsMaxDays)
	}
	return analyticsRange{from: from, to: to, days: days}, nil
}

func resolveAnalyticsBucket(b string, days int) (string, error) {
	switch b {
	case "":
		if days <= analyticsAutoDayBucket {
			return "day", nil
		}
		return "week", nil
	case "day", "week":
		return b, nil
	}
	return "", status.Error(codes.InvalidArgument, `bucket must be "day" or "week"`)
}

func dayString(t time.Time) string { return t.UTC().Format(analyticsDayLayout) }

func tsOrNil(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

func analyticsInternal(op string, err error) error {
	log.Printf("admin analytics v2: %s: %v", op, err)
	return status.Error(codes.Internal, "internal error")
}

// analyticsTotals sums a range's buckets into totals (counts are additive
// across buckets; distinct counts come from their own query).
func (s *Service) analyticsTotals(ctx context.Context, r analyticsRange, bucket string) (*pb.AnalyticsTotals, []store.LedgerBucket, []store.CountBucket, error) {
	ledger, err := s.adminInsights.LedgerBuckets(ctx, r.from, r.end(), bucket)
	if err != nil {
		return nil, nil, nil, analyticsInternal("ledger buckets", err)
	}
	counts, err := s.adminInsights.CountBuckets(ctx, r.from, r.end(), bucket)
	if err != nil {
		return nil, nil, nil, analyticsInternal("count buckets", err)
	}
	distinct, err := s.adminInsights.DistinctCounts(ctx, r.from, r.end())
	if err != nil {
		return nil, nil, nil, analyticsInternal("distinct counts", err)
	}
	return buildAnalyticsTotals(ledger, counts, distinct), ledger, counts, nil
}

func buildAnalyticsTotals(ledger []store.LedgerBucket, counts []store.CountBucket, d store.DistinctCounts) *pb.AnalyticsTotals {
	type amt struct{ micros, count int64 }
	byCat := map[string]*amt{}
	for _, l := range ledger {
		a := byCat[l.Category]
		if a == nil {
			a = &amt{}
			byCat[l.Category] = a
		}
		a.micros += l.Micros
		a.count += l.Count
	}
	byMetric := map[string]int64{}
	for _, c := range counts {
		byMetric[c.Metric] += c.Count
	}
	out := &pb.AnalyticsTotals{
		Payers: d.Payers, FirstPayers: d.FirstPayers,
		BilledAccounts: d.BilledAccounts, BilledServers: d.BilledServers,
	}
	cats := make([]string, 0, len(byCat))
	for k := range byCat {
		cats = append(cats, k)
	}
	sort.Strings(cats)
	for _, k := range cats {
		out.Ledger = append(out.Ledger, &pb.AnalyticsAmount{Category: k, Micros: byCat[k].micros, Count: byCat[k].count})
	}
	metrics := make([]string, 0, len(byMetric))
	for k := range byMetric {
		metrics = append(metrics, k)
	}
	sort.Strings(metrics)
	for _, k := range metrics {
		out.Counts = append(out.Counts, &pb.AnalyticsCount{Metric: k, Count: byMetric[k]})
	}
	return out
}

func rosterToPB(rows []store.RosterRow) []*pb.AnalyticsRosterRow {
	out := make([]*pb.AnalyticsRosterRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, &pb.AnalyticsRosterRow{
			AccountId: r.AccountID, Email: r.Email, CreatedAt: timestamppb.New(r.CreatedAt),
			PaidMicros: r.PaidMicros, CreditMicros: r.CreditMicros, SpendMicros: r.SpendMicros,
			FirstPaidAt: tsOrNil(r.FirstPaidAt),
		})
	}
	return out
}

// AdminAnalyticsOverview: totals for the range and the equal-length range
// before it, per-bucket series, top accounts by money in and by spend, and
// the data-coverage dates.
func (s *Service) AdminAnalyticsOverview(ctx context.Context, req *pb.AdminAnalyticsOverviewRequest) (*pb.AdminAnalyticsOverviewResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	if s.adminInsights == nil {
		return nil, analyticsInternal("overview", errStoreNotWired)
	}
	r, err := resolveAnalyticsRange(req.GetFrom(), req.GetTo(), time.Now())
	if err != nil {
		return nil, err
	}
	bucket, err := resolveAnalyticsBucket(req.GetBucket(), r.days)
	if err != nil {
		return nil, err
	}
	prev := r.previous()

	cur, ledger, counts, err := s.analyticsTotals(ctx, r, bucket)
	if err != nil {
		return nil, err
	}
	prevTotals, _, _, err := s.analyticsTotals(ctx, prev, bucket)
	if err != nil {
		return nil, err
	}
	topPaid, err := s.adminInsights.AccountRoster(ctx, r.from, r.end(), "paid", analyticsRosterLimit)
	if err != nil {
		return nil, analyticsInternal("roster paid", err)
	}
	topSpend, err := s.adminInsights.AccountRoster(ctx, r.from, r.end(), "spend", analyticsRosterLimit)
	if err != nil {
		return nil, analyticsInternal("roster spend", err)
	}
	cov, err := s.adminInsights.Coverage(ctx)
	if err != nil {
		return nil, analyticsInternal("coverage", err)
	}

	out := &pb.AdminAnalyticsOverviewResponse{
		From: dayString(r.from), To: dayString(r.to), Bucket: bucket,
		PrevFrom: dayString(prev.from), PrevTo: dayString(prev.to),
		Current: cur, Previous: prevTotals,
		TopPaid: rosterToPB(topPaid), TopSpend: rosterToPB(topSpend),
		Coverage: &pb.AnalyticsCoverage{
			LedgerSince:       tsOrNil(cov.LedgerSince),
			AccountsSince:     tsOrNil(cov.AccountsSince),
			ServerCreateSince: tsOrNil(cov.ServerCreateSince),
			ServerEventsSince: tsOrNil(cov.ServerEventsSince),
		},
	}
	for _, l := range ledger {
		out.LedgerSeries = append(out.LedgerSeries, &pb.AnalyticsSeriesPoint{
			Bucket: dayString(l.Bucket), Metric: l.Category, Value: l.Micros, Count: l.Count,
		})
	}
	for _, c := range counts {
		out.CountSeries = append(out.CountSeries, &pb.AnalyticsSeriesPoint{
			Bucket: dayString(c.Bucket), Metric: c.Metric, Value: c.Count, Count: c.Count,
		})
	}
	return out, nil
}

// AdminAnalyticsActivity: one page of the unified activity feed plus per-type
// counts for the filter chips.
func (s *Service) AdminAnalyticsActivity(ctx context.Context, req *pb.AdminAnalyticsActivityRequest) (*pb.AdminAnalyticsActivityResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	if s.adminInsights == nil {
		return nil, analyticsInternal("activity", errStoreNotWired)
	}
	r, err := resolveAnalyticsRange(req.GetFrom(), req.GetTo(), time.Now())
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(ActivityTypes))
	for _, t := range ActivityTypes {
		known[t] = true
	}
	types := []string{}
	for _, t := range req.GetTypes() {
		if !known[t] {
			return nil, status.Errorf(codes.InvalidArgument, "unknown activity type %q", t)
		}
		types = append(types, t)
	}
	query := strings.TrimSpace(req.GetQuery())
	if utf8.RuneCountInString(query) > activityMaxQueryLen {
		return nil, status.Error(codes.InvalidArgument, "query is too long")
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = activityDefaultLimit
	}
	if limit > activityMaxLimit {
		limit = activityMaxLimit
	}
	offset := int(req.GetOffset())
	if offset < 0 || offset > activityMaxOffset {
		return nil, status.Error(codes.InvalidArgument, "offset out of range")
	}

	// limit+1 tells us whether another page exists without a COUNT(*).
	rows, err := s.adminInsights.Activity(ctx, store.ActivityFilter{
		From: r.from, To: r.end(), Types: types, Query: query, Limit: limit + 1, Offset: offset,
	})
	if err != nil {
		return nil, analyticsInternal("activity", err)
	}
	counts, err := s.adminInsights.ActivityTypeCounts(ctx, r.from, r.end(), query)
	if err != nil {
		return nil, analyticsInternal("activity type counts", err)
	}

	out := &pb.AdminAnalyticsActivityResponse{
		From: dayString(r.from), To: dayString(r.to), Limit: int32(limit), Offset: int32(offset),
	}
	if len(rows) > limit {
		out.HasMore = true
		rows = rows[:limit]
	}
	for _, e := range rows {
		out.Events = append(out.Events, &pb.AnalyticsActivityEvent{
			Ts: timestamppb.New(e.TS), Type: e.Type, AccountId: e.AccountID, Email: e.Email,
			ServerId: e.ServerID, Hostname: e.Hostname, AmountMicros: e.AmountMicros,
			Detail: e.Detail, Ref: e.Ref,
		})
	}
	for _, t := range ActivityTypes {
		if n := counts[t]; n > 0 {
			out.TypeCounts = append(out.TypeCounts, &pb.AnalyticsCount{Metric: t, Count: n})
		}
	}
	return out, nil
}

// AdminAnalyticsCohorts: accounts created in range grouped by signup week,
// referral source and utm_source, with all-time conversion counts.
func (s *Service) AdminAnalyticsCohorts(ctx context.Context, req *pb.AdminAnalyticsCohortsRequest) (*pb.AdminAnalyticsCohortsResponse, error) {
	if err := s.requireStaff(ctx); err != nil {
		return nil, err
	}
	if s.adminInsights == nil {
		return nil, analyticsInternal("cohorts", errStoreNotWired)
	}
	r, err := resolveAnalyticsRange(req.GetFrom(), req.GetTo(), time.Now())
	if err != nil {
		return nil, err
	}
	accts, err := s.adminInsights.SignupAccounts(ctx, r.from, r.end())
	if err != nil {
		return nil, analyticsInternal("signup accounts", err)
	}
	return buildCohorts(r, accts), nil
}

// weekStart returns the Monday (UTC) of t's ISO week — the same bucket
// Postgres date_trunc('week', …) uses.
func weekStart(t time.Time) time.Time {
	d := utcDay(t)
	offset := (int(d.Weekday()) + 6) % 7 // Monday = 0
	return d.AddDate(0, 0, -offset)
}

// normalizeSource folds the free-text "how did you hear about us" answer
// only by case and surrounding whitespace — no guessing that "friend" and
// "it was my friend" are the same answer.
func normalizeSource(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "(none)"
	}
	return s
}

type cohortAcc struct {
	row      *pb.AnalyticsCohortRow
	payDelay []float64
}

func (c *cohortAcc) add(a store.SignupAccount) {
	c.row.Signups++
	if a.FirstServerAt != nil {
		c.row.CreatedServer++
	}
	if a.FirstUsageAt != nil {
		c.row.BilledUsage++
	}
	if a.FirstPaidAt != nil {
		c.row.Paid++
		days := a.FirstPaidAt.Sub(a.CreatedAt).Hours() / 24
		if days < 0 {
			days = 0
		}
		c.payDelay = append(c.payDelay, days)
	}
	c.row.PaidMicros += a.PaidMicros
}

func (c *cohortAcc) finish() *pb.AnalyticsCohortRow {
	if n := len(c.payDelay); n > 0 {
		sort.Float64s(c.payDelay)
		var m float64
		if n%2 == 1 {
			m = c.payDelay[n/2]
		} else {
			m = (c.payDelay[n/2-1] + c.payDelay[n/2]) / 2
		}
		m = float64(int64(m*10+0.5)) / 10 // one decimal
		c.row.MedianDaysToPay = &m
	}
	return c.row
}

func buildCohorts(r analyticsRange, accts []store.SignupAccount) *pb.AdminAnalyticsCohortsResponse {
	out := &pb.AdminAnalyticsCohortsResponse{From: dayString(r.from), To: dayString(r.to)}

	// Weeks: every week the range touches, oldest first, zero rows included
	// so a dead week shows as a 0, not a missing row.
	weeks := map[string]*cohortAcc{}
	var weekKeys []string
	for w := weekStart(r.from); !w.After(r.to); w = w.AddDate(0, 0, 7) {
		k := dayString(w)
		weeks[k] = &cohortAcc{row: &pb.AnalyticsCohortRow{Key: k}}
		weekKeys = append(weekKeys, k)
	}
	sources := map[string]*cohortAcc{}
	utms := map[string]*cohortAcc{}
	group := func(m map[string]*cohortAcc, k string) *cohortAcc {
		c := m[k]
		if c == nil {
			c = &cohortAcc{row: &pb.AnalyticsCohortRow{Key: k}}
			m[k] = c
		}
		return c
	}
	for _, a := range accts {
		if c := weeks[dayString(weekStart(a.CreatedAt))]; c != nil {
			c.add(a)
		}
		group(sources, normalizeSource(a.ReferralSource)).add(a)
		utm := strings.TrimSpace(a.UTMSource)
		if utm == "" {
			utm = "(none)"
		}
		group(utms, utm).add(a)
	}
	for _, k := range weekKeys {
		out.ByWeek = append(out.ByWeek, weeks[k].finish())
	}
	out.BySource = sortedCohorts(sources)
	out.ByUtm = sortedCohorts(utms)
	return out
}

func sortedCohorts(m map[string]*cohortAcc) []*pb.AnalyticsCohortRow {
	rows := make([]*pb.AnalyticsCohortRow, 0, len(m))
	for _, c := range m {
		rows = append(rows, c.finish())
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Signups != rows[j].Signups {
			return rows[i].Signups > rows[j].Signups
		}
		return rows[i].Key < rows[j].Key
	})
	return rows
}
