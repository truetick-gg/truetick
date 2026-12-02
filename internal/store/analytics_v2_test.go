package store

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"
)

func insertLedgerAt(t *testing.T, s *Store, acct string, amount int64, kind, note, serverID string, ts time.Time) {
	t.Helper()
	var srv any
	if serverID != "" {
		srv = serverID
	}
	if _, err := s.pool.Exec(context.Background(),
		`INSERT INTO ledger (account_id, amount_micros, kind, note, server_id, ts) VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6)`,
		acct, amount, kind, note, srv, ts); err != nil {
		t.Fatalf("insert ledger %s: %v", kind, err)
	}
}

func insertAuditAt(t *testing.T, s *Store, id, acct, serverID, action string, ts time.Time) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(),
		`INSERT INTO server_audit (id, server_id, account_id, action, created_at) VALUES ($1, $2, $3, $4, $5)`,
		id, serverID, acct, action, ts); err != nil {
		t.Fatalf("insert audit: %v", err)
	}
}

func insertEventAt(t *testing.T, s *Store, id, acct, serverID, kind string, ts time.Time) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(),
		`INSERT INTO server_events (id, server_id, account_id, kind, detail, created_at) VALUES ($1, $2, $3, $4, 'd', $5)`,
		id, serverID, acct, kind, ts); err != nil {
		t.Fatalf("insert event: %v", err)
	}
}

func setAccountCreated(t *testing.T, s *Store, acct string, ts time.Time) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `UPDATE accounts SET created_at = $2 WHERE id = $1`, acct, ts); err != nil {
		t.Fatal(err)
	}
}

// TestAnalyticsV2EndToEnd seeds every ledger kind plus audit/event rows on
// both sides of a range boundary and checks that the overview buckets, the
// distinct counts, the roster, the activity feed and its chip counts all
// classify and window them the same way.
func TestAnalyticsV2EndToEnd(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Range: one full ISO week (Monday to Monday), picked at random from
	// every third week since 1983. freshStore does not truncate accounts or
	// the ledger, so a fixed week would collect this test's rows from earlier
	// runs, a week near "now" would collect every other test's accounts, and
	// adjacent weeks would leak each other's boundary rows (hence the stride).
	monday := time.Date(1983, 1, 3, 0, 0, 0, 0, time.UTC)
	from := monday.AddDate(0, 0, 21*rand.IntN(600))
	to := from.AddDate(0, 0, 7)
	in := from.Add(30 * time.Hour)   // Tue 06:00
	in2 := from.Add(100 * time.Hour) // Fri 04:00
	before := from.Add(-time.Second) // Sun 23:59:59, previous week
	atEnd := to                      // exactly the exclusive bound — out

	a := seedAccount(t, s) // pays in range, but paid before too → not a first payer
	b := seedAccount(t, s) // first payment in range
	setAccountCreated(t, s, a, before)
	setAccountCreated(t, s, b, in)

	insertLedgerAt(t, s, a, 7_000_000, "topup", "paddle:old", "", before)
	insertLedgerAt(t, s, a, 10_000_000, "topup", "paddle:evt1", "", in)
	insertLedgerAt(t, s, a, -2_000_000, "refund", "paddle:evt2", "", in2)
	insertLedgerAt(t, s, a, -3_000_000, "flat", "flat-day:2020-03-03", "srv-a", in)
	insertLedgerAt(t, s, a, -500_000, "accrual", "accrual-day:2020-03-03", "srv-a", in)
	insertLedgerAt(t, s, a, 4_000_000, "admin_adjust", "admin:x: grant", "", in)
	insertLedgerAt(t, s, a, -1_000_000, "admin_adjust", "admin:x: clawback", "", in2)
	insertLedgerAt(t, s, a, 5_000_000, "topup", "promo:CODE:"+a, "", in)
	insertLedgerAt(t, s, a, 1_000_000, "referral_bonus", "", "", in)
	insertLedgerAt(t, s, a, 10_000_000, "contribution_reward", "post x", "", in)
	insertLedgerAt(t, s, a, 100_000_000, "topup", "", "", in) // legacy no-note topup: not money, not promo
	insertLedgerAt(t, s, b, 250_000, "signup_credit", "welcome trial credit", "", in)
	insertLedgerAt(t, s, b, 20_000_000, "topup", "paddle:evt3", "", in2)
	insertLedgerAt(t, s, b, -1_000_000, "flat", "flat-day:2020-03-06", "srv-b", in2)
	insertLedgerAt(t, s, b, 99_000_000, "topup", "paddle:late", "", atEnd)

	insertAuditAt(t, s, "au1", b, "srv-b", "server.create", in)
	insertAuditAt(t, s, "au2", a, "srv-a", "server.delete", in2)
	insertAuditAt(t, s, "au3", a, "srv-a", "settings.resize", in2)
	insertAuditAt(t, s, "au4", a, "srv-a", "file.write", in2) // not an analytics action
	insertAuditAt(t, s, "au5", a, "srv-a", "server.create", before)
	insertAuditAt(t, s, "au6", a, "srv-old", "server.reap", in2)
	insertAuditAt(t, s, "au7", b, "srv-b", "server.reactive_migrate", in2)
	insertEventAt(t, s, "ev1", a, "srv-a", "wake.join", in)
	insertEventAt(t, s, "ev2", a, "srv-a", "error.start", in)
	insertEventAt(t, s, "ev3", a, "srv-a", "wake.timeout", in2)
	insertEventAt(t, s, "ev4", a, "srv-a", "state.running", in) // not an analytics kind

	// --- Ledger buckets (day) ---------------------------------------------
	lb, err := s.LedgerBuckets(ctx, from, to, "day")
	if err != nil {
		t.Fatal(err)
	}
	byCat := map[string]int64{}
	for _, r := range lb {
		if r.Bucket.Before(from) || !r.Bucket.Before(to) {
			t.Errorf("bucket %v outside range", r.Bucket)
		}
		byCat[r.Category] += r.Micros
	}
	want := map[string]int64{
		"payment": 30_000_000, "refund": -2_000_000,
		"charge_flat": -4_000_000, "charge_metered": -500_000,
		"credit_admin": 4_000_000, "credit_clawback": -1_000_000,
		"credit_promo": 5_000_000, "credit_referral": 1_000_000, "credit_contribution": 10_000_000,
		"credit_signup": 250_000, "other": 100_000_000,
	}
	for k, v := range want {
		if byCat[k] != v {
			t.Errorf("category %s = %d, want %d", k, byCat[k], v)
		}
	}
	if len(byCat) != len(want) {
		t.Errorf("unexpected categories: %v", byCat)
	}

	// Week buckets collapse to the Monday.
	wb, err := s.LedgerBuckets(ctx, from, to, "week")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range wb {
		if !r.Bucket.Equal(from) {
			t.Errorf("week bucket = %v, want Monday %v", r.Bucket, from)
		}
	}

	// --- Count buckets ----------------------------------------------------
	cb, err := s.CountBuckets(ctx, from, to, "day")
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, r := range cb {
		counts[r.Metric] += r.Count
	}
	wantCounts := map[string]int64{"signup": 1, "server_create": 1, "server_delete": 1, "server_reap": 1, "wake": 1, "start_error": 1, "wake_timeout": 1}
	for k, v := range wantCounts {
		if counts[k] != v {
			t.Errorf("count %s = %d, want %d", k, counts[k], v)
		}
	}
	if len(counts) != len(wantCounts) {
		t.Errorf("unexpected metrics: %v", counts)
	}

	// --- Distinct counts --------------------------------------------------
	dc, err := s.DistinctCounts(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if dc != (DistinctCounts{Payers: 2, FirstPayers: 1, BilledAccounts: 2, BilledServers: 2}) {
		t.Errorf("distinct = %+v", dc)
	}

	// --- Roster -----------------------------------------------------------
	paid, err := s.AccountRoster(ctx, from, to, "paid", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(paid) != 2 || paid[0].AccountID != b || paid[0].PaidMicros != 20_000_000 || paid[1].PaidMicros != 8_000_000 {
		t.Fatalf("paid roster = %+v", paid)
	}
	// a: admin 4 - 1 + promo 5 + referral 1 + contribution 10 + legacy no-note
	// topup 100 = 119 — the roster counts as credit everything the overview does.
	if paid[1].CreditMicros != 119_000_000 || paid[1].SpendMicros != 3_500_000 {
		t.Errorf("roster a = %+v", paid[1])
	}
	if paid[1].FirstPaidAt == nil || !paid[1].FirstPaidAt.Equal(before) {
		t.Errorf("a first paid = %v, want the pre-range payment", paid[1].FirstPaidAt)
	}
	spend, err := s.AccountRoster(ctx, from, to, "spend", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(spend) != 1 || spend[0].AccountID != a {
		t.Errorf("spend roster = %+v", spend)
	}

	// --- Activity feed ----------------------------------------------------
	all, err := s.Activity(ctx, ActivityFilter{From: from, To: to, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	// 13 ledger rows in range (10 for a, 3 for b) + 1 signup + 5 audit + 3 events = 22.
	if len(all) != 22 {
		t.Fatalf("feed rows = %d, want 22", len(all))
	}
	for i := 1; i < len(all); i++ {
		if all[i].TS.After(all[i-1].TS) {
			t.Fatalf("feed not newest-first at %d", i)
		}
	}
	// The feed and the overview classify ledger rows identically.
	feedByType := map[string]int64{}
	for _, e := range all {
		feedByType[e.Type] += e.AmountMicros
	}
	for k, v := range want {
		if feedByType[k] != v {
			t.Errorf("feed %s = %d, overview says %d", k, feedByType[k], v)
		}
	}

	page, err := s.Activity(ctx, ActivityFilter{From: from, To: to, Types: []string{"payment", "server_create"}, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 {
		t.Fatalf("filtered page = %+v", page)
	}
	for _, e := range page {
		if e.Type != "payment" && e.Type != "server_create" {
			t.Errorf("type filter leaked %s", e.Type)
		}
	}

	email, err := s.GetUserByAccount(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	mine, err := s.Activity(ctx, ActivityFilter{From: from, To: to, Query: email.Email[:10], Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 6 { // signup credit, payment, flat, signup, server_create, auto-migrate
		t.Errorf("email-filtered feed = %d rows: %+v", len(mine), mine)
	}
	for _, e := range mine {
		if e.AccountID != b || e.Email == "" {
			t.Errorf("email filter leaked %+v", e)
		}
	}
	// LIKE wildcards in the query are literal: "_" matches no email here.
	wild, err := s.Activity(ctx, ActivityFilter{From: from, To: to, Query: "_", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(wild) != 0 {
		t.Errorf("query \"_\" matched %d rows; wildcards must be literal", len(wild))
	}
	bySrv, err := s.Activity(ctx, ActivityFilter{From: from, To: to, Query: "srv-a", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range bySrv {
		if e.ServerID != "srv-a" {
			t.Errorf("server filter leaked %+v", e)
		}
	}

	tc, err := s.ActivityTypeCounts(ctx, from, to, "")
	if err != nil {
		t.Fatal(err)
	}
	var tcTotal int64
	for _, n := range tc {
		tcTotal += n
	}
	if tcTotal != 22 || tc["payment"] != 2 || tc["server_resize"] != 1 || tc["server_reap"] != 1 || tc["server_auto_migrate"] != 1 {
		t.Errorf("type counts = %v", tc)
	}

	// --- Signup cohort rows -----------------------------------------------
	sa, err := s.SignupAccounts(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(sa) != 1 || sa[0].ID != b {
		t.Fatalf("signup accounts = %+v", sa)
	}
	if sa[0].FirstServerAt == nil || sa[0].FirstUsageAt == nil || sa[0].FirstPaidAt == nil {
		t.Errorf("b milestones = %+v", sa[0])
	}
	// All-time money, including the payment at the range's exclusive end.
	if sa[0].PaidMicros != 119_000_000 {
		t.Errorf("b paid all-time = %d", sa[0].PaidMicros)
	}

	// Coverage is a global minimum (rows from earlier runs may be older),
	// so only check it is set and not later than this test's oldest rows.
	cov, err := s.Coverage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cov.LedgerSince == nil || cov.LedgerSince.After(before) || cov.ServerCreateSince == nil || cov.ServerCreateSince.After(before) {
		t.Errorf("coverage = %+v", cov)
	}
}
