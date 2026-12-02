package store

import (
	"context"
	"testing"
	"time"
)

// insertLedgerRow is the exotic-kind fixture helper the brief calls for: the
// store's own helpers (AdjustWallet, ProcessTopUp, CreateUserAccount's
// signup-credit path, ...) only ever write ONE specific kind each, so a test
// that must seed all 7+ ledger kinds against a single account owns its rows
// directly. note may be "" to mean SQL NULL (dev/no-note topups).
func insertLedgerRow(t *testing.T, s *Store, accountID string, amountMicros int64, kind, note string) {
	t.Helper()
	var err error
	if note == "" {
		_, err = s.pool.Exec(context.Background(),
			`INSERT INTO ledger (account_id, amount_micros, kind, note) VALUES ($1, $2, $3, NULL)`,
			accountID, amountMicros, kind)
	} else {
		_, err = s.pool.Exec(context.Background(),
			`INSERT INTO ledger (account_id, amount_micros, kind, note) VALUES ($1, $2, $3, $4)`,
			accountID, amountMicros, kind, note)
	}
	if err != nil {
		t.Fatalf("insertLedgerRow(kind=%s): %v", kind, err)
	}
}

func sumMicros(rows []DayMicros) int64 {
	var total int64
	for _, r := range rows {
		total += r.Micros
	}
	return total
}

// TestAnalyticsClassificationRevenueVsCharges is the load-bearing test for
// this whole slice: it seeds every ledger kind the platform actually writes
// against one account and proves RevenueByDay/ChargesByDay only ever see
// real money in and real usage out. kind alone lies -- 'topup' covers both
// paddle purchases AND promo/signup/referral credit, which are NOT revenue;
// only the 'paddle:' note prefix (plus 'refund', which is always real money
// going back out) tells them apart.
func TestAnalyticsClassificationRevenueVsCharges(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acct := seedAccount(t, s)

	// Real money: paddle topup + a refund against it. Net = 10M - 2M = 8M.
	insertLedgerRow(t, s, acct, 10_000_000, "topup", "paddle:evt1")
	insertLedgerRow(t, s, acct, -2_000_000, "refund", "paddle:evt2")

	// NOT money, despite sharing kind='topup' with the paddle row or looking
	// like income: promo credit, admin adjustment, signup trial credit,
	// referral reward. Every one of these must be invisible to RevenueByDay.
	insertLedgerRow(t, s, acct, 5_000_000, "topup", "promo:X:acct")
	insertLedgerRow(t, s, acct, 100_000_000, "admin_adjust", "admin:root@x.com: bonus")
	insertLedgerRow(t, s, acct, 250_000, "signup_credit", "welcome trial credit")
	insertLedgerRow(t, s, acct, 3_000_000, "referral_reward", "referral bonus")
	// A topup with no note at all (dev/manual credit path) must not be
	// mistaken for paddle money either -- NULL LIKE 'paddle:%' must stay false,
	// not error or (worse) match.
	insertLedgerRow(t, s, acct, 7_000_000, "topup", "")

	// Real usage: metered accrual + daily flat charge. Both write negative
	// amounts; ChargesByDay must report the positive total actually spent.
	insertLedgerRow(t, s, acct, -1_000_000, "accrual", "meter tick")
	insertLedgerRow(t, s, acct, -500_000, "flat", "daily flat charge")

	revenue, err := s.RevenueByDay(ctx, 30)
	if err != nil {
		t.Fatalf("RevenueByDay: %v", err)
	}
	if got := sumMicros(revenue); got != 8_000_000 {
		t.Fatalf("revenue total = %d, want 8_000_000 (10M paddle - 2M refund; nothing else may leak in); rows=%+v", got, revenue)
	}
	if len(revenue) != 1 {
		t.Fatalf("revenue day-buckets = %d, want 1 (all fixtures land today): %+v", len(revenue), revenue)
	}

	charges, err := s.ChargesByDay(ctx, 30)
	if err != nil {
		t.Fatalf("ChargesByDay: %v", err)
	}
	if got := sumMicros(charges); got != 1_500_000 {
		t.Fatalf("charges total = %d, want 1_500_000 (accrual 1M + flat 0.5M, positive)", got)
	}
	if len(charges) != 1 {
		t.Fatalf("charges day-buckets = %d, want 1: %+v", len(charges), charges)
	}
}

// TestAnalyticsRevenueByDayWindowBoundary proves the days-window cutoff
// actually excludes old rows (not just that the SQL parses): a row backdated
// to one day inside a 7-day window is counted, one day outside is not, and
// the surviving row is grouped under its own (backdated) day.
func TestAnalyticsRevenueByDayWindowBoundary(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acct := seedAccount(t, s)

	insertLedgerRow(t, s, acct, 1_000_000, "topup", "paddle:win-in")
	insertLedgerRow(t, s, acct, 2_000_000, "topup", "paddle:win-out")

	if _, err := s.pool.Exec(ctx, `UPDATE ledger SET ts = now() - interval '6 days' WHERE note = $1`, "paddle:win-in"); err != nil {
		t.Fatalf("backdate in-window row: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE ledger SET ts = now() - interval '8 days' WHERE note = $1`, "paddle:win-out"); err != nil {
		t.Fatalf("backdate out-of-window row: %v", err)
	}

	rows, err := s.RevenueByDay(ctx, 7)
	if err != nil {
		t.Fatalf("RevenueByDay: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("day-buckets = %d, want 1 (the 8-days-old row must be excluded): %+v", len(rows), rows)
	}
	if rows[0].Micros != 1_000_000 {
		t.Fatalf("micros = %d, want 1_000_000 (only the 6-days-old row counts)", rows[0].Micros)
	}
	wantDay := time.Now().UTC().AddDate(0, 0, -6).Format("2006-01-02")
	if gotDay := rows[0].Day.Format("2006-01-02"); gotDay != wantDay {
		t.Fatalf("day = %s, want %s (grouped under the backdated day)", gotDay, wantDay)
	}
}

// TestAnalyticsRevenueByDayCalendarAlignedBoundary proves the series windows
// are aligned to the UTC CALENDAR day boundary the panel actually draws
// (start of UTC today minus (days-1) days), not a rolling now()-N-days cut.
// A rolling cut fetches a partial oldest bucket the panel never renders (up
// to ~24h of real revenue silently invisible); the calendar cut is exactly
// the N days the chart shows, so nothing fetched goes undrawn. One row just
// after the calendar boundary is counted, one row just before is not --
// both anchored to the same boundary the SQL itself computes, so this holds
// regardless of what hour the test happens to run.
func TestAnalyticsRevenueByDayCalendarAlignedBoundary(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acct := seedAccount(t, s)
	const days = 7

	today0 := time.Now().UTC().Truncate(24 * time.Hour)
	boundary := today0.AddDate(0, 0, -(days - 1))
	included := boundary.Add(1 * time.Hour)
	excluded := boundary.Add(-2 * time.Hour)

	insertLedgerRow(t, s, acct, 1_000_000, "topup", "paddle:cal-in")
	insertLedgerRow(t, s, acct, 2_000_000, "topup", "paddle:cal-out")
	if _, err := s.pool.Exec(ctx, `UPDATE ledger SET ts = $1 WHERE note = $2`, included, "paddle:cal-in"); err != nil {
		t.Fatalf("set included ts: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE ledger SET ts = $1 WHERE note = $2`, excluded, "paddle:cal-out"); err != nil {
		t.Fatalf("set excluded ts: %v", err)
	}

	rows, err := s.RevenueByDay(ctx, days)
	if err != nil {
		t.Fatalf("RevenueByDay: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("day-buckets = %d, want 1 (the pre-boundary row must be excluded): %+v", len(rows), rows)
	}
	if rows[0].Micros != 1_000_000 {
		t.Fatalf("micros = %d, want 1_000_000 (only the post-boundary row counts)", rows[0].Micros)
	}
	wantDay := boundary.Format("2006-01-02")
	if gotDay := rows[0].Day.Format("2006-01-02"); gotDay != wantDay {
		t.Fatalf("day = %s, want %s (grouped under the calendar boundary day)", gotDay, wantDay)
	}
}

// TestAnalyticsPayingAccountsPredicate covers all four corners of the
// "paying" predicate: real money >= threshold AND real usage in-window.
// Money in with no usage isn't paying (never actually ran anything); usage
// below the money threshold isn't paying; promo credit never satisfies the
// money side no matter how large, because it was never real money.
func TestAnalyticsPayingAccountsPredicate(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	const threshold = 5_000_000

	acctA := seedAccount(t, s) // paddle 6M + a charge -> paying
	insertLedgerRow(t, s, acctA, 6_000_000, "topup", "paddle:a1")
	insertLedgerRow(t, s, acctA, -1, "accrual", "a-charge")

	acctB := seedAccount(t, s) // paddle 6M, no charges -> NOT paying (never used the service)
	insertLedgerRow(t, s, acctB, 6_000_000, "topup", "paddle:b1")

	acctC := seedAccount(t, s) // paddle 4M (below threshold) + charges -> NOT paying
	insertLedgerRow(t, s, acctC, 4_000_000, "topup", "paddle:c1")
	insertLedgerRow(t, s, acctC, -1_000_000, "accrual", "c-charge")

	acctD := seedAccount(t, s) // promo 6M (not money) + charges -> NOT paying
	insertLedgerRow(t, s, acctD, 6_000_000, "topup", "promo:d1")
	insertLedgerRow(t, s, acctD, -1_000_000, "accrual", "d-charge")

	// acctE: paddle 6M fully refunded (net 0) + a real charge -> NOT paying.
	// Roster must be NET of refunds, not gross -- a fully-refunded top-up is
	// not "paying" no matter how large the original charge was.
	acctE := seedAccount(t, s)
	insertLedgerRow(t, s, acctE, 6_000_000, "topup", "paddle:e1")
	insertLedgerRow(t, s, acctE, -6_000_000, "refund", "paddle:e-refund")
	insertLedgerRow(t, s, acctE, -1_000_000, "accrual", "e-charge")

	// acctF: paddle 6M, partial 0.5M refund (net 5.5M, still >= threshold) +
	// a real charge -> paying, with TopupMicros reported NET (5_500_000, not
	// the gross 6_000_000).
	acctF := seedAccount(t, s)
	insertLedgerRow(t, s, acctF, 6_000_000, "topup", "paddle:f1")
	insertLedgerRow(t, s, acctF, -500_000, "refund", "paddle:f-refund")
	insertLedgerRow(t, s, acctF, -1_000_000, "accrual", "f-charge")

	paying, err := s.PayingAccounts(ctx, 30, threshold)
	if err != nil {
		t.Fatalf("PayingAccounts: %v", err)
	}
	byID := map[string]PayingAccount{}
	for _, p := range paying {
		byID[p.AccountID] = p
	}

	got, ok := byID[acctA]
	if !ok {
		t.Fatalf("account A (real money + real usage) must be in the paying set; got %+v", paying)
	}
	if got.TopupMicros != 6_000_000 || got.SpendMicros != 1 {
		t.Fatalf("A topup/spend = %d/%d, want 6_000_000/1", got.TopupMicros, got.SpendMicros)
	}
	if _, ok := byID[acctB]; ok {
		t.Fatalf("account B (money, zero usage) must NOT be paying")
	}
	if _, ok := byID[acctC]; ok {
		t.Fatalf("account C (below money threshold) must NOT be paying")
	}
	if _, ok := byID[acctD]; ok {
		t.Fatalf("account D (promo credit, not real money) must NOT be paying")
	}
	if _, ok := byID[acctE]; ok {
		t.Fatalf("account E (paddle 6M fully refunded, net 0) must NOT be paying -- roster must be NET of refunds")
	}
	gotF, ok := byID[acctF]
	if !ok {
		t.Fatalf("account F (paddle 6M, 0.5M refund, net 5.5M >= threshold, real usage) must be in the paying set; got %+v", paying)
	}
	if gotF.TopupMicros != 5_500_000 {
		t.Fatalf("F topup = %d, want 5_500_000 (net of the 0.5M refund, not gross 6_000_000)", gotF.TopupMicros)
	}
}

// TestAnalyticsTopSpendersOrdersBySpendAndCapsRows covers the ranking query:
// highest real usage first, limited to the requested row count, and always
// reports topup_micros=0 (it ranks by spend only -- callers wanting the
// money side combine with PayingAccounts).
func TestAnalyticsTopSpendersOrdersBySpendAndCapsRows(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	small := seedAccount(t, s)
	insertLedgerRow(t, s, small, -100_000, "accrual", "small-charge")

	big := seedAccount(t, s)
	insertLedgerRow(t, s, big, -9_000_000, "accrual", "big-charge")

	mid := seedAccount(t, s)
	insertLedgerRow(t, s, mid, -2_000_000, "flat", "mid-charge")

	top, err := s.TopSpenders(ctx, 30, 2)
	if err != nil {
		t.Fatalf("TopSpenders: %v", err)
	}
	if len(top) != 2 {
		t.Fatalf("len(top) = %d, want 2 (limit)", len(top))
	}
	if top[0].AccountID != big || top[0].SpendMicros != 9_000_000 {
		t.Fatalf("top[0] = %+v, want big/9_000_000", top[0])
	}
	if top[1].AccountID != mid || top[1].SpendMicros != 2_000_000 {
		t.Fatalf("top[1] = %+v, want mid/2_000_000", top[1])
	}
	for _, p := range top {
		if p.TopupMicros != 0 {
			t.Fatalf("TopupMicros = %d, want 0 (TopSpenders ranks by spend only)", p.TopupMicros)
		}
	}
}

// TestAnalyticsSignupsByDayCountsOnIsolatedDay backdates two fresh accounts
// to a fixed day and checks a before/after DELTA on that day's bucket,
// rather than an absolute count. A calendar day is not actually exclusive
// across repeated test runs: accounts/users are never truncated by
// freshStore, and the dev Postgres volume persists across separate `go test`
// invocations -- two runs on the same real-world day both backdate to the
// exact same target date, so a prior run's rows are still sitting in that
// bucket (caught live: a second invocation saw count=8, not 2). The delta
// is immune to however many times this has run before.
func TestAnalyticsSignupsByDayCountsOnIsolatedDay(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	wantDay := time.Now().UTC().AddDate(0, 0, -15).Format("2006-01-02")

	countOnDay := func() int64 {
		days, err := s.SignupsByDay(ctx, 30)
		if err != nil {
			t.Fatalf("SignupsByDay: %v", err)
		}
		for _, d := range days {
			if d.Day.Format("2006-01-02") == wantDay {
				return d.Count
			}
		}
		return 0
	}
	before := countOnDay()

	emailA := "an-siba-" + randID() + "@example.test"
	emailB := "an-sibb-" + randID() + "@example.test"
	accA, _, _, err := s.CreateUserAccount(ctx, emailA, "hash", 0, "reddit", "", 0)
	if err != nil {
		t.Fatalf("create A: %v", err)
	}
	accB, _, _, err := s.CreateUserAccount(ctx, emailB, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create B: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE accounts SET created_at = now() - interval '15 days' WHERE id IN ($1, $2)`, accA, accB); err != nil {
		t.Fatalf("backdate: %v", err)
	}

	after := countOnDay()
	if after != before+2 {
		t.Fatalf("signups on %s = %d, want %d (before=%d + our 2 new accounts)", wantDay, after, before+2, before)
	}
}

// TestAnalyticsSignupsByDayExcludesDefaultAccount proves the systemAccountID
// exclusion (internal/api/admin.go's "default" boot-time account, never a
// real signup) by cross-checking SignupsByDay's total against a raw count
// over the same predicate minus exactly one row for 'default'. A 3650-day
// window comfortably covers 'default's actual creation time regardless of
// when this test DB was first migrated.
func TestAnalyticsSignupsByDayExcludesDefaultAccount(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	var rawTotal int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE created_at >= now() - make_interval(days => 3650)`).Scan(&rawTotal); err != nil {
		t.Fatalf("raw count: %v", err)
	}
	if rawTotal < 1 {
		t.Fatal("precondition: 'default' account must exist in this window for this test to mean anything")
	}

	days, err := s.SignupsByDay(ctx, 3650)
	if err != nil {
		t.Fatalf("SignupsByDay: %v", err)
	}
	var got int64
	for _, d := range days {
		got += d.Count
	}
	if got != rawTotal-1 {
		t.Fatalf("SignupsByDay total = %d, want %d (raw %d minus the excluded 'default' row)", got, rawTotal-1, rawTotal)
	}
}

// TestAnalyticsSignupSourcesBucketsNullAndExcludesDefault uses a random,
// per-run-unique source label so the exact-count assertion is immune to
// every OTHER test's accounts sharing the same non-truncated `accounts`
// table; the NULL-source side is checked as a before/after delta on the
// "(none)" bucket for the same reason.
func TestAnalyticsSignupSourcesBucketsNullAndExcludesDefault(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	uniqueSource := "an-src-" + randID()

	noneCountOf := func(rows []SourceCount) int64 {
		for _, r := range rows {
			if r.Source == "(none)" {
				return r.Count
			}
		}
		return 0
	}
	before, err := s.SignupSources(ctx, 30)
	if err != nil {
		t.Fatalf("SignupSources before: %v", err)
	}
	noneBefore := noneCountOf(before)

	emailA := "an-src-a-" + randID() + "@example.test"
	emailB := "an-src-b-" + randID() + "@example.test"
	if _, _, _, err := s.CreateUserAccount(ctx, emailA, "hash", 0, uniqueSource, "", 0); err != nil {
		t.Fatalf("create A: %v", err)
	}
	if _, _, _, err := s.CreateUserAccount(ctx, emailB, "hash", 0, "", "", 0); err != nil { // NULL referral_source
		t.Fatalf("create B: %v", err)
	}

	after, err := s.SignupSources(ctx, 30)
	if err != nil {
		t.Fatalf("SignupSources after: %v", err)
	}
	var uniqueCount int64 = -1
	for _, r := range after {
		if r.Source == uniqueSource {
			uniqueCount = r.Count
		}
	}
	if uniqueCount != 1 {
		t.Fatalf("source %q count = %d, want 1", uniqueSource, uniqueCount)
	}
	if noneAfter := noneCountOf(after); noneAfter != noneBefore+1 {
		t.Fatalf("'(none)' bucket = %d, want %d (NULL-source account must be coalesced there)", noneAfter, noneBefore+1)
	}

	// 'default' must never surface as its own source bucket entry keyed by
	// its account id (it has no referral_source of its own to leak as, but
	// confirm the exclusion holds by making sure the account row itself
	// never contributes under any label -- covered structurally by the
	// `id <> 'default'` predicate and by the SignupsByDay total-count test
	// above; this comment documents the shared invariant instead of
	// duplicating that arithmetic here).
}

// TestSumPaddleTopupsSinceExcludesPromoCredit proves SumPaddleTopupsSince
// (the Overview-card honesty fix, Task 2) matches the SAME classification
// RevenueByDay already proves: paddle-noted topups plus refunds, net -- promo/
// admin/signup/referral credit sharing kind='topup' must not leak in, and a
// NULL-note topup must not be mistaken for paddle money either.
func TestSumPaddleTopupsSinceExcludesPromoCredit(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acct := seedAccount(t, s)

	insertLedgerRow(t, s, acct, 10_000_000, "topup", "paddle:evt1")
	insertLedgerRow(t, s, acct, -2_000_000, "refund", "paddle:evt2")
	insertLedgerRow(t, s, acct, 5_000_000, "topup", "promo:X:acct")
	insertLedgerRow(t, s, acct, 100_000_000, "admin_adjust", "admin:root@x.com: bonus")
	insertLedgerRow(t, s, acct, 250_000, "signup_credit", "welcome trial credit")
	insertLedgerRow(t, s, acct, 3_000_000, "referral_reward", "referral bonus")
	insertLedgerRow(t, s, acct, 7_000_000, "topup", "") // NULL note, dev/manual credit

	got, err := s.SumPaddleTopupsSince(ctx, 30)
	if err != nil {
		t.Fatalf("SumPaddleTopupsSince: %v", err)
	}
	if got != 8_000_000 {
		t.Fatalf("SumPaddleTopupsSince = %d, want 8_000_000 (10M paddle - 2M refund; promo/admin/signup/referral/no-note must not leak in)", got)
	}
}

// TestAnalyticsFreeFunnel proves each of the three honest-scarcity counters
// in isolation via before/after deltas (free_waitlist is NOT truncated by
// freshStore -- other tests' rows can linger -- so an exact absolute
// assertion would be flaky under a full suite run; deltas sidestep that).
func TestAnalyticsFreeFunnel(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	activeBefore, waitingBefore, usedBefore, err := s.FreeFunnel(ctx)
	if err != nil {
		t.Fatalf("FreeFunnel before: %v", err)
	}

	freeAcct := seedAccount(t, s)
	if _, err := s.CreateServer(ctx, Server{
		ID: "an-free-" + randID(), Hostname: "an-free-" + randID() + ".host",
		Container: "mc_an_free", AccountID: freeAcct, Plan: "free",
	}); err != nil {
		t.Fatalf("create free server: %v", err)
	}

	waitAcct := seedAccount(t, s)
	claimedAcct := seedAccount(t, s)
	if _, err := s.InsertWaitlist(ctx, waitAcct, "na"); err != nil {
		t.Fatalf("insert waitlist: %v", err)
	}
	if _, err := s.InsertWaitlist(ctx, claimedAcct, "na"); err != nil {
		t.Fatalf("insert waitlist (to be claimed): %v", err)
	}
	if err := s.MarkWaitlistClaimed(ctx, claimedAcct); err != nil {
		t.Fatalf("mark claimed: %v", err)
	}

	convertedAcct := seedAccount(t, s) // free-tier usage AND real paddle money -> converted
	if _, err := s.IncrFreeAwakeAndGet(ctx, convertedAcct, "2026-07", 3600); err != nil {
		t.Fatalf("incr free awake (converted): %v", err)
	}
	if _, err := s.ProcessTopUp(ctx, "paddle:conv1", convertedAcct, 5_000_000, 0, 0, 20); err != nil {
		t.Fatalf("topup converted: %v", err)
	}

	stillFreeAcct := seedAccount(t, s) // free-tier usage, NO paddle money -> must NOT count as converted
	if _, err := s.IncrFreeAwakeAndGet(ctx, stillFreeAcct, "2026-07", 1800); err != nil {
		t.Fatalf("incr free awake (still-free): %v", err)
	}

	activeAfter, waitingAfter, usedAfter, err := s.FreeFunnel(ctx)
	if err != nil {
		t.Fatalf("FreeFunnel after: %v", err)
	}
	if activeAfter != activeBefore+1 {
		t.Fatalf("free_active = %d, want %d", activeAfter, activeBefore+1)
	}
	if waitingAfter != waitingBefore+1 {
		t.Fatalf("free_waiting = %d, want %d (the claimed entry must not count)", waitingAfter, waitingBefore+1)
	}
	if usedAfter != usedBefore+1 {
		t.Fatalf("free_used_now_paying = %d, want %d (the still-free account must not count)", usedAfter, usedBefore+1)
	}
}
