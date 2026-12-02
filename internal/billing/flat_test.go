package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"mchost/internal/store"
)

type flatCall struct {
	eventID   string
	accountID string
	serverID  string
	micros    int64
	list      int64
}

// fakeFlatStore records ProcessFlatCharge calls and mimics the store's
// per-eventID dedup: only the first call for a given eventID is "charged".
type fakeFlatStore struct {
	running []store.Server
	calls   []flatCall
	seen    map[string]bool
	balance int64 // balance reported back on every call (charged or not)
	// balances, when set, is reported back call by call instead of balance —
	// the wallet an account's successive charges in one sweep leave behind.
	balances []int64
	listErr  error // when set, ListRunningServers fails (cycle aborts early)

	discounts        map[string]int32
	discountsErr     error
	discountsAskedAt time.Time
}

func (f *fakeFlatStore) ListRunningServers(context.Context) ([]store.Server, error) {
	return f.running, f.listErr
}

func (f *fakeFlatStore) ListActiveDiscounts(_ context.Context, now time.Time) (map[string]int32, error) {
	f.discountsAskedAt = now
	return f.discounts, f.discountsErr
}

// GetWallet reports balance: the wallet a stop's follow-up re-reads.
func (f *fakeFlatStore) GetWallet(_ context.Context, accountID string) (store.Wallet, error) {
	return store.Wallet{AccountID: accountID, BalanceMicros: f.balance}, nil
}

func (f *fakeFlatStore) ProcessFlatCharge(_ context.Context, eventID, accountID, serverID string, micros, listMicros int64) (bool, int64, error) {
	f.calls = append(f.calls, flatCall{eventID, accountID, serverID, micros, listMicros})
	bal := f.balance
	if i := len(f.calls) - 1; i < len(f.balances) {
		bal = f.balances[i]
	}
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	if f.seen[eventID] {
		return false, bal, nil
	}
	f.seen[eventID] = true
	return true, bal, nil
}

// $3/GB-month = 3_000_000 µ$/GB-month (ADR-0012 flat rate).
const flatRate3 = int64(3_000_000)

var fixedDay = time.Date(2026, 6, 11, 13, 37, 0, 0, time.UTC)

func newTestFlatBiller(fs *fakeFlatStore, fh *fakeHib, now time.Time) *FlatBiller {
	f := NewFlatBiller(fs, fh, flatRate3)
	f.now = func() time.Time { return now }
	return f
}

// 4096 MB at $3/GB-month must charge exactly 400_000 µ$/day
// (4096 × 3_000_000 / 30720 = 400_000 — single division, no truncation),
// keyed by the UTC calendar day.
func TestFlatChargeIsExactAndKeyedByUTCDay(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "flat"}},
		balance: 1_000_000,
	}
	f := newTestFlatBiller(fs, &fakeHib{}, fixedDay)
	f.tick(context.Background())

	if len(fs.calls) != 1 {
		t.Fatalf("ProcessFlatCharge calls = %d, want 1", len(fs.calls))
	}
	c := fs.calls[0]
	if c.micros != 400_000 {
		t.Fatalf("daily charge = %d µ$, want exactly 400000", c.micros)
	}
	if want := "flat-day:s1:2026-06-11"; c.eventID != want {
		t.Fatalf("eventID = %q, want %q", c.eventID, want)
	}
	if c.accountID != "acc1" || c.serverID != "s1" {
		t.Fatalf("charge routed to account=%q server=%q", c.accountID, c.serverID)
	}
}

// Two ticks within the same UTC day produce the same deterministic eventID,
// so the store's dedup yields exactly one real charge.
func TestFlatSameDayTicksAreIdempotent(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "flat"}},
		balance: 1_000_000,
	}
	f := newTestFlatBiller(fs, &fakeHib{}, fixedDay)
	f.tick(context.Background())
	// later the same day
	f.now = func() time.Time { return fixedDay.Add(5 * time.Hour) }
	f.tick(context.Background())

	if len(fs.calls) != 2 {
		t.Fatalf("ProcessFlatCharge calls = %d, want 2 (biller always sends)", len(fs.calls))
	}
	if fs.calls[0].eventID != fs.calls[1].eventID {
		t.Fatalf("same-day eventIDs differ: %q vs %q", fs.calls[0].eventID, fs.calls[1].eventID)
	}
	if charged := len(fs.seen); charged != 1 {
		t.Fatalf("real charges = %d, want 1 (store dedup)", charged)
	}
}

// Balance <= 0 must hibernate the flat server — including on the duplicate
// path (charged=false): a flat server woken with an empty wallet must not run
// free just because today's charge already happened.
func TestFlatEnforcesAtZeroEvenWhenAlreadyChargedToday(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "flat"}},
		seen:    map[string]bool{"flat-day:s1:2026-06-11": true}, // today already charged
		balance: 0,
	}
	fh := &fakeHib{}
	f := newTestFlatBiller(fs, fh, fixedDay)
	f.tick(context.Background())

	if len(fs.seen) != 1 {
		t.Fatalf("duplicate path must not add charges, seen=%v", fs.seen)
	}
	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("expected s1 hibernated on charged=false with balance<=0, got %v", fh.slept)
	}
}

func TestFlatEnforcesAtNegativeBalanceAfterCharge(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 2048, Plan: "flat"}},
		balance: -100,
	}
	fh := &fakeHib{}
	f := newTestFlatBiller(fs, fh, fixedDay)
	f.tick(context.Background())

	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("expected s1 hibernated at negative balance, got %v", fh.slept)
	}
}

// TestFlatBillerSkipsNodeDownServers verifies that a flat-plan server on a
// node that is considered down is not charged AND not hibernated — mirroring
// the metered meter's node-down skip for the same honesty invariant.
func TestFlatBillerSkipsNodeDownServers(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			// f1 is on a down node — must be skipped entirely.
			{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat", NodeID: "eu-1"},
			// f2 is on a healthy node — must still be charged/enforced.
			{ID: "f2", AccountID: "acc2", RamMB: 4096, Plan: "flat", NodeID: "na-1"},
		},
		balance: -1, // post-charge balance triggers hibernate for non-skipped servers
	}
	fh := &fakeHib{}
	f := newTestFlatBiller(fs, fh, fixedDay)
	f.SetNodeDown(func(nodeID string) bool {
		return nodeID == "eu-1" // eu-1 is considered down
	})
	f.tick(context.Background())

	// f1 (eu-1, down) must have received no ProcessFlatCharge call at all.
	for _, c := range fs.calls {
		if c.serverID == "f1" {
			t.Fatalf("f1 on down node must not be charged, got call %+v", c)
		}
	}
	// f1 must not have been hibernated.
	for _, id := range fh.slept {
		if id == "f1" {
			t.Fatalf("f1 on down node must not be hibernated")
		}
	}
	// f2 (na-1, healthy) must have been charged.
	charged := false
	for _, c := range fs.calls {
		if c.serverID == "f2" {
			charged = true
		}
	}
	if !charged {
		t.Fatal("f2 on healthy node must be charged")
	}
	// f2 balance is -1 → must be hibernated.
	found := false
	for _, id := range fh.slept {
		if id == "f2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("f2 on healthy node with negative balance must be hibernated, slept=%v", fh.slept)
	}
}

// TestFlatBillerNodeDownNilPredicate verifies zero regression: when nodeDown
// is nil (single-node or non-cluster deployments), the flat biller behaves
// identically to before — servers are charged and hibernated as usual.
func TestFlatBillerNodeDownNilPredicate(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat", NodeID: "na-1"}},
		balance: -1,
	}
	fh := &fakeHib{}
	// nodeDown is nil (default from NewFlatBiller).
	f := newTestFlatBiller(fs, fh, fixedDay)
	f.tick(context.Background())

	if len(fs.calls) != 1 || fs.calls[0].serverID != "f1" {
		t.Fatalf("nil nodeDown: f1 must still be charged, calls=%+v", fs.calls)
	}
	if len(fh.slept) != 1 || fh.slept[0] != "f1" {
		t.Fatalf("nil nodeDown: f1 must still be hibernated, slept=%v", fh.slept)
	}
}

// Dead-man-switch: OnTick fires after a successful flat sweep.
func TestFlatOnTickFiresAfterSuccess(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "flat"}},
		balance: 1_000_000,
	}
	f := newTestFlatBiller(fs, &fakeHib{}, fixedDay)
	pinged := 0
	f.SetOnTick(func() { pinged++ })
	f.tick(context.Background())
	if pinged != 1 {
		t.Fatalf("OnTick fired %d times, want 1", pinged)
	}
}

// A failed cycle (DB unreachable) must NOT ping.
func TestFlatOnTickSkippedOnListError(t *testing.T) {
	fs := &fakeFlatStore{listErr: errors.New("db down")}
	f := newTestFlatBiller(fs, &fakeHib{}, fixedDay)
	pinged := 0
	f.SetOnTick(func() { pinged++ })
	f.tick(context.Background())
	if pinged != 0 {
		t.Fatalf("OnTick must not fire on an aborted cycle, fired %d", pinged)
	}
}

// TestFlatBillerSkipsFrozenAccounts verifies that a flat-plan server whose
// owning account is frozen (admin-ops, slice 3) is not charged AND not
// hibernated — honesty: a suspended account gets no service, so it must not
// be billed for a day it (deliberately) can't run either.
func TestFlatBillerSkipsFrozenAccounts(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			// f1's account is frozen — must be skipped entirely.
			{ID: "f1", AccountID: "acc-frozen", RamMB: 4096, Plan: "flat"},
			// f2's account is not frozen — must still be charged/enforced.
			{ID: "f2", AccountID: "acc-ok", RamMB: 4096, Plan: "flat"},
		},
		balance: -1, // post-charge balance triggers hibernate for non-skipped servers
	}
	fh := &fakeHib{}
	f := newTestFlatBiller(fs, fh, fixedDay)
	f.SetFrozen(func(_ context.Context, accountID string) bool {
		return accountID == "acc-frozen"
	})
	f.tick(context.Background())

	for _, c := range fs.calls {
		if c.serverID == "f1" {
			t.Fatalf("f1 (frozen account) must not be charged, got call %+v", c)
		}
	}
	for _, id := range fh.slept {
		if id == "f1" {
			t.Fatalf("f1 (frozen account) must not be hibernated")
		}
	}
	charged := false
	for _, c := range fs.calls {
		if c.serverID == "f2" {
			charged = true
		}
	}
	if !charged {
		t.Fatal("f2 (unfrozen account) must be charged")
	}
	found := false
	for _, id := range fh.slept {
		if id == "f2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("f2 (unfrozen account) with negative balance must be hibernated, slept=%v", fh.slept)
	}
}

// TestFlatBillerFrozenNilPredicate verifies zero regression: when Frozen is
// nil (the default from NewFlatBiller), servers are charged and hibernated as
// usual — mirrors TestFlatBillerNodeDownNilPredicate.
func TestFlatBillerFrozenNilPredicate(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat"}},
		balance: -1,
	}
	fh := &fakeHib{}
	// frozen is nil (default from NewFlatBiller).
	f := newTestFlatBiller(fs, fh, fixedDay)
	f.tick(context.Background())

	if len(fs.calls) != 1 || fs.calls[0].serverID != "f1" {
		t.Fatalf("nil frozen: f1 must still be charged, calls=%+v", fs.calls)
	}
	if len(fh.slept) != 1 || fh.slept[0] != "f1" {
		t.Fatalf("nil frozen: f1 must still be hibernated, slept=%v", fh.slept)
	}
}

// Metered servers belong to the meter; the flat biller must not touch them.
func TestFlatBillerIgnoresMeteredServers(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			{ID: "m1", AccountID: "acc1", RamMB: 4096, Plan: "metered"},
			{ID: "m2", AccountID: "acc1", RamMB: 4096}, // empty plan = metered too
		},
		balance: -5, // even broke: not the flat biller's job to enforce metered
	}
	fh := &fakeHib{}
	f := newTestFlatBiller(fs, fh, fixedDay)
	f.tick(context.Background())

	if len(fs.calls) != 0 {
		t.Fatalf("flat biller charged metered servers: %+v", fs.calls)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("flat biller hibernated metered servers: %v", fh.slept)
	}
}

func TestFlatChargeAppliesPartnerDiscount(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			{ID: "p1", AccountID: "partner", Plan: "flat", RamMB: 4096},
			{ID: "n1", AccountID: "nobody", Plan: "flat", RamMB: 4096},
		},
		balance:   10_000_000,
		discounts: map[string]int32{"partner": 5000},
	}
	fh := &fakeHib{}
	newTestFlatBiller(fs, fh, fixedDay).tick(context.Background())

	if len(fs.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(fs.calls))
	}
	byServer := map[string]flatCall{}
	for _, c := range fs.calls {
		byServer[c.serverID] = c
	}
	if p := byServer["p1"]; p.micros != 200_000 || p.list != 400_000 {
		t.Errorf("partner: charged %d list %d, want 200000 / 400000", p.micros, p.list)
	}
	if n := byServer["n1"]; n.micros != 400_000 || n.list != 400_000 {
		t.Errorf("non-partner: charged %d list %d, want 400000 / 400000", n.micros, n.list)
	}
	if !fs.discountsAskedAt.Equal(fixedDay) {
		t.Errorf("ListActiveDiscounts asked at %v, want the biller clock %v", fs.discountsAskedAt, fixedDay)
	}
}

// A failed discount lookup must never turn into a list-price charge for a
// partner: the sweep aborts (the hourly loop retries) and the dead-man hook
// stays silent so a persistent failure trips monitoring.
func TestFlatSweepAbortsWhenDiscountLookupFails(t *testing.T) {
	fs := &fakeFlatStore{
		running:      []store.Server{{ID: "p1", AccountID: "partner", Plan: "flat", RamMB: 4096}},
		balance:      10_000_000,
		discountsErr: errors.New("db down"),
	}
	ticked := false
	f := newTestFlatBiller(fs, &fakeHib{}, fixedDay)
	f.SetOnTick(func() { ticked = true })
	f.tick(context.Background())
	if len(fs.calls) != 0 {
		t.Fatalf("calls = %d, want 0 (no charge while discounts are unknown)", len(fs.calls))
	}
	if ticked {
		t.Fatalf("onTick fired on an aborted sweep")
	}
}

// errHib is a Hibernator whose stop never lands (docker hiccup, agent down).
type errHib struct{ calls []string }

func (h *errHib) Hibernate(_ context.Context, id string) error {
	h.calls = append(h.calls, id)
	return errors.New("stop failed")
}

// A flat-only account gets the low-balance warning by runway. Flat spend is
// one charge per UTC day, landing on the biller's first hourly sweep at or
// after 00:00 UTC, so a balance that cannot cover the next charge runs out on
// that sweep. 16 GB flat at $3/GB-month is $1.60/day; sweeping on the hour
// (or half hour):
//   - $1.00 at 20:00 → 4 h (the 00:00 sweep), the 24 h tier;
//   - $1.00 at 22:30 → 2 h (the 00:30 sweep) — not under 2 h yet, 24 h tier;
//   - $1.00 at 23:30 → 1 h, the 2 h tier;
//   - $1.00 at 01:00 → 23 h, the 24 h tier (the day after a charge);
//   - $2.00 at 20:00 covers tonight's charge; tomorrow's is 28 h out — none.
//
// Before this the flat biller had no warning at all: a flat-only account
// learned about its balance when the server went down (review bill-02).
func TestFlatLowBalanceByRunway(t *testing.T) {
	day := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, time.UTC) }
	for _, tc := range []struct {
		now        time.Time
		balance    int64
		wantNotice bool
		wantRunway time.Duration
		wantTier   time.Duration
	}{
		{day(20, 0), 1_000_000, true, 4 * time.Hour, 24 * time.Hour},
		{day(22, 30), 1_000_000, true, 2 * time.Hour, 24 * time.Hour},
		{day(23, 30), 1_000_000, true, time.Hour, 2 * time.Hour},
		{day(1, 0), 1_000_000, true, 23 * time.Hour, 24 * time.Hour},
		{day(20, 0), 2_000_000, false, 0, 0},
	} {
		fs := &fakeFlatStore{
			running: []store.Server{{ID: "f1", AccountID: "acc1", RamMB: 16384, Plan: "flat"}},
			balance: tc.balance,
		}
		fh := &fakeHib{}
		f := newTestFlatBiller(fs, fh, tc.now)
		var got lowNotices
		f.SetNotify(got.hook)
		f.tick(context.Background())

		label := tc.now.Format("15:04")
		if len(fh.slept) != 0 {
			t.Errorf("%s: slept %v, want nothing stopped at a positive balance", label, fh.slept)
		}
		if !tc.wantNotice {
			if len(got) != 0 {
				t.Errorf("%s balance %d: notices = %+v, want none", label, tc.balance, got)
			}
			continue
		}
		if len(got) != 1 {
			t.Fatalf("%s balance %d: notices = %+v, want exactly 1", label, tc.balance, got)
		}
		n := got[0]
		if n.AccountID != "acc1" || n.ServerID != "f1" || n.BalanceMicros != tc.balance {
			t.Errorf("%s: notice routed %+v, want acc1/f1 balance %d", label, n, tc.balance)
		}
		if n.Runway != tc.wantRunway || n.Tier != tc.wantTier || !n.At.Equal(tc.now) {
			t.Errorf("%s: runway %v tier %v at %v, want %v / %v at %v", label, n.Runway, n.Tier, n.At, tc.wantRunway, tc.wantTier, tc.now)
		}
	}
}

// The runway is the account's: a running metered server (priced at the rate
// SetMeteredRate gives the flat biller) drains the balance between flat
// charges. 4 GB metered (48 000 µ$/h) + 16 GB flat with $2.00 at 20:00 runs
// out 8 h 20 min later; the flat server alone would last 28 h (no warning).
func TestFlatLowBalanceCountsTheAccountsMeteredServers(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			{ID: "f1", AccountID: "acc1", RamMB: 16384, Plan: "flat"},
			{ID: "m1", AccountID: "acc1", RamMB: 4096, Plan: "metered"},
		},
		balance: 2_000_000,
	}
	f := newTestFlatBiller(fs, &fakeHib{}, time.Date(2026, 9, 23, 20, 0, 0, 0, time.UTC))
	f.SetMeteredRate(12_000)
	var got lowNotices
	f.SetNotify(got.hook)
	f.tick(context.Background())

	if len(got) != 1 {
		t.Fatalf("notices = %+v, want 1", got)
	}
	if want := 8*time.Hour + 20*time.Minute; got[0].Runway != want {
		t.Fatalf("runway = %v, want %v", got[0].Runway, want)
	}
}

// Two flat servers on one account: one warning per account per sweep.
func TestFlatLowBalanceNoticeOncePerAccountPerTick(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat"},
			{ID: "f2", AccountID: "acc1", RamMB: 4096, Plan: "flat"},
		},
		balance: 100_000,
	}
	f := newTestFlatBiller(fs, &fakeHib{}, fixedDay)
	var got lowNotices
	f.SetNotify(got.hook)
	f.tick(context.Background())
	if len(got) != 1 {
		t.Fatalf("notices = %+v, want exactly 1 for the account", got)
	}
}

// Stopping a flat server at a balance of $0 or below must tell the owner:
// exactly one enforce-stop report per stopped server, with the account and
// server ids, and no low-balance warning on top of it for the same event.
func TestFlatEnforceStopNotifiesOnce(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "f1", AccountID: "acc1", RamMB: 16384, Plan: "flat"}},
		balance: -600_000, // $1.00 minus tonight's $1.60
	}
	fh := &fakeHib{}
	f := newTestFlatBiller(fs, fh, fixedDay)
	type stop struct{ account, server string }
	var stops []stop
	f.SetOnEnforceStop(func(_ context.Context, accountID, serverID string) {
		stops = append(stops, stop{accountID, serverID})
	})
	var warned lowNotices
	f.SetNotify(warned.hook)
	f.tick(context.Background())

	if len(fh.slept) != 1 || fh.slept[0] != "f1" {
		t.Fatalf("slept = %v, want [f1]", fh.slept)
	}
	if len(stops) != 1 || stops[0] != (stop{"acc1", "f1"}) {
		t.Fatalf("enforce-stop reports = %+v, want exactly [{acc1 f1}]", stops)
	}
	if len(warned) != 0 {
		t.Fatalf("low-balance notices = %+v, want none for a server that was just stopped", warned)
	}
}

// A stop that did not land must not be reported as one: the server is still
// running, and the next hourly sweep tries again.
func TestFlatEnforceStopNotReportedWhenTheStopFails(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat"}},
		balance: 0,
	}
	eh := &errHib{}
	f := NewFlatBiller(fs, eh, flatRate3)
	f.now = func() time.Time { return fixedDay }
	reported := 0
	f.SetOnEnforceStop(func(context.Context, string, string) { reported++ })
	f.tick(context.Background())

	if len(eh.calls) != 1 {
		t.Fatalf("stop attempts = %v, want one for f1", eh.calls)
	}
	if reported != 0 {
		t.Fatalf("enforce-stop reported %d times for a stop that failed, want 0", reported)
	}
}

// The flat biller judges an account's runway after charging all of its
// servers in the sweep, not after the first. At the 00:30 sweep two 4 GB flat
// servers ($0.40/day each) take $1.40 to $1.00 and then to $0.60, while a
// 16 GB metered server on the same account spends 192 000 µ$/h: $0.60 lasts
// 600 000 / 192 000 h = 3 h 7 min 30 s. Judged after the first charge the
// account would look like it had 5 h 12 min 30 s.
func TestFlatLowBalanceUsesTheBalanceAfterTheAccountsLastCharge(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat"},
			{ID: "f2", AccountID: "acc1", RamMB: 4096, Plan: "flat"},
			{ID: "m1", AccountID: "acc1", RamMB: 16384, Plan: "metered"},
		},
		balances: []int64{1_000_000, 600_000},
	}
	f := newTestFlatBiller(fs, &fakeHib{}, time.Date(2026, 9, 23, 0, 30, 0, 0, time.UTC))
	f.SetMeteredRate(12_000)
	var got lowNotices
	f.SetNotify(got.hook)
	f.tick(context.Background())

	if len(got) != 1 {
		t.Fatalf("notices = %+v, want 1", got)
	}
	if n := got[0]; n.BalanceMicros != 600_000 || n.Runway != 3*time.Hour+7*time.Minute+30*time.Second || n.Tier != 24*time.Hour {
		t.Fatalf("notice = %+v, want balance 600000, runway 3h7m30s, tier 24h", n)
	}
}

// A comped flat server (100 %, store.CompBps) is neither charged nor stopped at
// a negative balance; a non-comped one at the same balance still is.
func TestFlatCompSkipsChargeAndStop(t *testing.T) {
	fs := &fakeFlatStore{
		running: []store.Server{
			{ID: "c1", AccountID: "comped", Plan: "flat", RamMB: 32768},
			{ID: "n1", AccountID: "nobody", Plan: "flat", RamMB: 4096},
		},
		balance:   -1,
		discounts: map[string]int32{"comped": store.CompBps},
	}
	fh := &fakeHib{}
	newTestFlatBiller(fs, fh, fixedDay).tick(context.Background())
	for _, c := range fs.calls {
		if c.serverID == "c1" {
			t.Fatalf("comped server charged: %+v", c)
		}
	}
	if len(fh.slept) != 1 || fh.slept[0] != "n1" {
		t.Fatalf("slept = %v, want only n1", fh.slept)
	}
}
