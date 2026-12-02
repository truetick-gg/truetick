package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"mchost/internal/store"
)

type fakeBilling struct {
	running    []store.Server
	debits     map[string]int64 // serverID -> amount
	lists      map[string]int64 // serverID -> accumulated list amount (ADR-0076)
	balance    int64            // returned new balance after each debit
	getWalletN int              // count of GetWallet calls
	listErr    error            // when set, ListRunningServers fails (cycle aborts early)

	freeIncrCalls []freeIncrCall // records every IncrFreeAwakeAndGet call
	freeTotal     int64          // total returned by IncrFreeAwakeAndGet
	freeIncrErr   error          // when set, IncrFreeAwakeAndGet fails

	spendCap        int64    // returned by SpendCap
	spendCapErr     error    // when set, SpendCap fails
	monthSpend      int64    // returned by MonthSpend
	monthSpendErr   error    // when set, MonthSpend fails
	spendCapCalls   []string // accountIDs passed to SpendCap
	monthSpendCalls []string // accountIDs passed to MonthSpend

	discounts    map[string]int32 // accountID -> bps, returned by ListActiveDiscounts
	discountsErr error            // when set, ListActiveDiscounts fails (tick aborts)
}

type freeIncrCall struct {
	accountID string
	monthKey  string
	delta     int64
}

func (f *fakeBilling) ListRunningServers(context.Context) ([]store.Server, error) {
	return f.running, f.listErr
}
func (f *fakeBilling) DebitAndLog(_ context.Context, _, serverID string, amt, list int64) (int64, error) {
	if f.debits == nil {
		f.debits = map[string]int64{}
		f.lists = map[string]int64{}
	}
	f.debits[serverID] += amt
	f.lists[serverID] += list
	return f.balance, nil
}
func (f *fakeBilling) GetWallet(_ context.Context, accountID string) (store.Wallet, error) {
	f.getWalletN++
	return store.Wallet{AccountID: accountID, BalanceMicros: f.balance}, nil
}
func (f *fakeBilling) IncrFreeAwakeAndGet(_ context.Context, accountID, monthKey string, deltaSeconds int64) (int64, error) {
	f.freeIncrCalls = append(f.freeIncrCalls, freeIncrCall{accountID, monthKey, deltaSeconds})
	if f.freeIncrErr != nil {
		return 0, f.freeIncrErr
	}
	return f.freeTotal, nil
}
func (f *fakeBilling) SpendCap(_ context.Context, accountID string) (int64, error) {
	f.spendCapCalls = append(f.spendCapCalls, accountID)
	if f.spendCapErr != nil {
		return 0, f.spendCapErr
	}
	return f.spendCap, nil
}
func (f *fakeBilling) MonthSpend(_ context.Context, accountID string) (int64, error) {
	f.monthSpendCalls = append(f.monthSpendCalls, accountID)
	if f.monthSpendErr != nil {
		return 0, f.monthSpendErr
	}
	return f.monthSpend, nil
}
func (f *fakeBilling) ListActiveDiscounts(_ context.Context, _ time.Time) (map[string]int32, error) {
	return f.discounts, f.discountsErr
}

type fakeHib struct{ slept []string }

func (h *fakeHib) Hibernate(_ context.Context, id string) error {
	h.slept = append(h.slept, id)
	return nil
}

// $0.012/GB-hour = 12000 µ$/GB-hour (ADR-0012).
const rate12 = int64(12_000)

func TestMeterAccruesAndEnforces(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "default", RamMB: 4096}},
		balance: -100, // already below zero after debit -> must hibernate
	}
	fh := &fakeHib{}
	// 4GB, 60s tick at 12000 µ$/GB-hr: 4096*60*12000/(1024*3600) = 800 µ$.
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.tick(context.Background())

	if got := fb.debits["s1"]; got != 800 {
		t.Fatalf("debit = %d, want 800", got)
	}
	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("expected s1 hibernated, got %v", fh.slept)
	}
}

// Regression for the rate-truncation bug: a 4GB server billed for a full
// GB-hour must charge exactly $0.048 (48000 µ$), not the ~$0.0432 the old
// truncated µ$/GB-sec rate produced.
func TestMeterChargeIsExactForOneGbHour(t *testing.T) {
	fb := &fakeBilling{running: []store.Server{{ID: "s1", AccountID: "default", RamMB: 4096}}, balance: 1}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: 3600 * time.Second, RateMicrosPerGBHour: rate12})
	m.tick(context.Background())
	if got := fb.debits["s1"]; got != 48_000 {
		t.Fatalf("1 GB-hour charge = %d µ$, want 48000 ($0.048)", got)
	}
}

// Flat-plan servers pay a daily rate via the FlatBiller; the meter must not
// also accrue GB-hour debits for them (double billing).
func TestMeterSkipsFlatServers(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "f1", AccountID: "default", RamMB: 4096, Plan: "flat"},
			{ID: "m1", AccountID: "default", RamMB: 4096, Plan: "metered"},
		},
		balance: 500_000,
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.tick(context.Background())

	if got, ok := fb.debits["f1"]; ok {
		t.Fatalf("flat server got accrual debit %d µ$, want none", got)
	}
	if got := fb.debits["m1"]; got != 800 {
		t.Fatalf("metered server debit = %d, want 800 (regression)", got)
	}
}

// A positive post-debit balance with a short runway must fire the Notify hook
// once with the server's account id. LowBalanceMicros > 0 only switches the
// warning on; the runway decides (TestMeterRunwayThreshold).
func TestMeterFiresLowBalanceNotify(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 1024, Plan: "metered"}},
		balance: 100, // tiny post-debit balance: seconds of runway at 1 GB
	}
	var notified []string
	m := New(fb, &fakeHib{}, MeterConfig{
		Interval:            time.Minute,
		RateMicrosPerGBHour: rate12,
		LowBalanceMicros:    1_000_000, // > 0: the warning is on
	})
	m.SetNotify(func(_ context.Context, n LowBalanceNotice) {
		notified = append(notified, n.AccountID)
	})
	m.tick(context.Background())
	if len(notified) != 1 || notified[0] != "a1" {
		t.Fatalf("notified = %v, want [a1]", notified)
	}
}

// When the post-debit balance goes non-positive the meter stops the server,
// and that stop has its own notice (onEnforceStop → server_stopped_no_balance;
// a billing stop sends no server_slept DM). The meter must NOT also fire the
// low-balance warning for the same tick — otherwise the owner gets two
// notices for one event. The warning is reserved for a positive balance with
// a short runway.
func TestTickDoesNotLowBalanceNotifyWhenHibernating(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 1024, Plan: "metered"}},
		balance: -100, // non-positive after debit -> hibernates
	}
	fh := &fakeHib{}
	var notified []string
	m := New(fb, fh, MeterConfig{
		Interval:            time.Minute,
		RateMicrosPerGBHour: rate12,
		LowBalanceMicros:    1_000_000, // > 0: the warning is on
	})
	m.SetNotify(func(_ context.Context, n LowBalanceNotice) {
		notified = append(notified, n.AccountID)
	})
	m.tick(context.Background())

	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("expected s1 hibernated, got %v", fh.slept)
	}
	if len(notified) != 0 {
		t.Fatalf("low-balance notify must not fire while hibernating, got %v", notified)
	}
}

// When cost() rounds below 1 µ$ for a tick (tiny RAM tier / short interval),
// the meter must NOT charge (house eats the sub-µ$ fraction) but must STILL
// read the balance and enforce — otherwise a non-positive wallet rides free.
func TestTickEnforcesWhenCostRoundsToZero(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 1, Plan: "metered"}},
		balance: -1, // non-positive wallet
	}
	fh := &fakeHib{}
	// 1 MB, 1s tick at 1 µ$/GB-hr: 1*1*1/(1024*3600) = 0.
	m := New(fb, fh, MeterConfig{Interval: time.Second, RateMicrosPerGBHour: 1})
	if c := m.cost(1); c != 0 {
		t.Fatalf("precondition: cost = %d, want 0", c)
	}
	m.tick(context.Background())

	if len(fb.debits) != 0 {
		t.Fatalf("expected no debit when cost rounds to 0, got %v", fb.debits)
	}
	if fb.getWalletN != 1 {
		t.Fatalf("expected balance read once, got %d GetWallet calls", fb.getWalletN)
	}
	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("expected s1 hibernated (enforcement ran), got %v", fh.slept)
	}
}

// The dead-man-switch ping (OnTick) must fire after a successful sweep so a
// Healthchecks monitor knows the meter loop is alive AND working.
func TestMeterOnTickFiresAfterSuccess(t *testing.T) {
	fb := &fakeBilling{running: []store.Server{{ID: "s1", AccountID: "a", RamMB: 1024, Plan: "metered"}}, balance: 500_000}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: time.Minute, RateMicrosPerGBHour: rate12})
	pinged := 0
	m.SetOnTick(func() { pinged++ })
	m.tick(context.Background())
	if pinged != 1 {
		t.Fatalf("OnTick fired %d times, want 1", pinged)
	}
}

// A failed cycle (DB unreachable) must NOT ping — a stalled/erroring loop should
// trip the monitor's grace period rather than report itself healthy.
func TestMeterOnTickSkippedOnListError(t *testing.T) {
	fb := &fakeBilling{listErr: errors.New("db down")}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: time.Minute, RateMicrosPerGBHour: rate12})
	pinged := 0
	m.SetOnTick(func() { pinged++ })
	m.tick(context.Background())
	if pinged != 0 {
		t.Fatalf("OnTick must not fire on an aborted cycle, fired %d", pinged)
	}
}

// The enforce-stop hook must fire exactly once, with the account+server id,
// when a running server's post-debit balance goes non-positive and the meter
// hibernates it. This is distinct from idle sleep (handled elsewhere, not in
// this file) so email notifications can tell "ran out of money" apart from
// routine scale-to-zero.
func TestMeterFiresEnforceStopOnZeroBalance(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096}},
		balance: -100, // already below zero after debit -> must hibernate
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	var stopped []string
	var stoppedAccounts []string
	m.SetOnEnforceStop(func(_ context.Context, accountID, serverID string) {
		stoppedAccounts = append(stoppedAccounts, accountID)
		stopped = append(stopped, serverID)
	})
	m.tick(context.Background())

	if len(stopped) != 1 || stopped[0] != "s1" {
		t.Fatalf("enforce-stop fired for %v, want [s1]", stopped)
	}
	if len(stoppedAccounts) != 1 || stoppedAccounts[0] != "a1" {
		t.Fatalf("enforce-stop account = %v, want [a1]", stoppedAccounts)
	}
}

func TestMeterNoHibernateWhenPositive(t *testing.T) {
	fb := &fakeBilling{running: []store.Server{{ID: "s1", AccountID: "default", RamMB: 1024}}, balance: 500000}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.tick(context.Background())
	if len(fh.slept) != 0 {
		t.Fatalf("should not hibernate when balance positive: %v", fh.slept)
	}
}

// TestMeterSkipsNodeDownServers verifies that a running server on a node that
// is considered down is not debited AND not hibernated — honest billing: we
// can't verify unverifiable uptime, so we don't charge or try to stop the
// server through a dead agent.
func TestMeterSkipsNodeDownServers(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			// s1 is on a down node — must be skipped entirely.
			{ID: "s1", AccountID: "a1", RamMB: 4096, NodeID: "eu-1"},
			// s2 is on a healthy node — must still be debited/enforced.
			{ID: "s2", AccountID: "a2", RamMB: 4096, NodeID: "na-1"},
		},
		balance: -1, // post-debit balance triggers hibernate for non-skipped servers
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{
		Interval:            60 * time.Second,
		RateMicrosPerGBHour: rate12,
		NodeDown: func(nodeID string) bool {
			return nodeID == "eu-1" // eu-1 is considered down
		},
	})
	m.tick(context.Background())

	// s1 (eu-1, down) must have received no debit.
	if _, debited := fb.debits["s1"]; debited {
		t.Fatalf("s1 on down node must not be debited, got %v", fb.debits["s1"])
	}
	// s1 must not have been hibernated.
	for _, id := range fh.slept {
		if id == "s1" {
			t.Fatalf("s1 on down node must not be hibernated")
		}
	}
	// s2 (na-1, healthy) must have been debited.
	if _, debited := fb.debits["s2"]; !debited {
		t.Fatal("s2 on healthy node must be debited")
	}
	// s2 balance is -1 → must be hibernated.
	found := false
	for _, id := range fh.slept {
		if id == "s2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("s2 on healthy node with negative balance must be hibernated, slept=%v", fh.slept)
	}
}

// TestMeterNodeDownNilPredicate verifies zero regression: when NodeDown is nil
// (single-node or non-cluster deployments), the meter behaves identically to
// before — servers are debited and hibernated as usual.
func TestMeterNodeDownNilPredicate(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096, NodeID: "na-1"}},
		balance: -1,
	}
	fh := &fakeHib{}
	// NodeDown is nil (zero value).
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.tick(context.Background())

	if _, debited := fb.debits["s1"]; !debited {
		t.Fatal("nil NodeDown: s1 must still be debited")
	}
	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("nil NodeDown: s1 must still be hibernated, slept=%v", fh.slept)
	}
}

// fixedNow pins the meter's clock for free-tier month-key assertions.
var fixedNow = time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)

// A running free-plan server must accrue against the monthly grant counter
// (IncrFreeAwakeAndGet) with the tick's interval-seconds, NEVER touch the
// wallet (no DebitAndLog), and must not hibernate while under the grant.
func TestMeterFreeServerIncrementsGrantNoWalletTouch(t *testing.T) {
	fb := &fakeBilling{
		running:   []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 2048, Plan: "free"}},
		freeTotal: 60, // well under the grant
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 1200})
	m.now = func() time.Time { return fixedNow }
	m.tick(context.Background())

	if len(fb.freeIncrCalls) != 1 {
		t.Fatalf("IncrFreeAwakeAndGet calls = %d, want 1", len(fb.freeIncrCalls))
	}
	call := fb.freeIncrCalls[0]
	if call.accountID != "acc1" || call.monthKey != "2026-07" || call.delta != 60 {
		t.Fatalf("free incr call = %+v, want {acc1 2026-07 60}", call)
	}
	if _, debited := fb.debits["s1"]; debited {
		t.Fatalf("free server must not be debited, got %v", fb.debits)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("free server under grant must not hibernate, got %v", fh.slept)
	}
}

// When the free-tier running total reaches or exceeds the monthly grant, the
// meter must hibernate the server AND fire onGrantExhausted with the account
// and server ids, plus the SAME monthKey used for this iteration's
// IncrFreeAwakeAndGet call — provable consistency between the counter and
// the dedup key built from it (Task 6 notification hook, review round 1).
func TestMeterFreeServerExhaustionHibernatesAndFiresHook(t *testing.T) {
	fb := &fakeBilling{
		running:   []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 2048, Plan: "free"}},
		freeTotal: 1200, // == grant
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 1200})
	m.now = func() time.Time { return fixedNow }
	var exhaustedAcc, exhaustedSrv, exhaustedMonthKey string
	exhaustedN := 0
	m.SetOnGrantExhausted(func(_ context.Context, accountID, serverID, monthKey string) {
		exhaustedN++
		exhaustedAcc, exhaustedSrv, exhaustedMonthKey = accountID, serverID, monthKey
	})
	m.tick(context.Background())

	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("expected s1 hibernated at grant exhaustion, got %v", fh.slept)
	}
	if exhaustedN != 1 || exhaustedAcc != "acc1" || exhaustedSrv != "s1" {
		t.Fatalf("onGrantExhausted fired %d times with (%q,%q), want 1 with (acc1,s1)", exhaustedN, exhaustedAcc, exhaustedSrv)
	}
	if len(fb.freeIncrCalls) != 1 || exhaustedMonthKey != fb.freeIncrCalls[0].monthKey {
		t.Fatalf("onGrantExhausted monthKey = %q, want it to equal the IncrFreeAwakeAndGet call's monthKey %+v",
			exhaustedMonthKey, fb.freeIncrCalls)
	}
	if exhaustedMonthKey != "2026-07" {
		t.Fatalf("onGrantExhausted monthKey = %q, want %q", exhaustedMonthKey, "2026-07")
	}
}

// Below-grant totals must neither hibernate nor fire the exhaustion hook.
func TestMeterFreeServerBelowGrantNoEnforce(t *testing.T) {
	fb := &fakeBilling{
		running:   []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 2048, Plan: "free"}},
		freeTotal: 1199, // just under grant
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 1200})
	m.now = func() time.Time { return fixedNow }
	exhaustedN := 0
	m.SetOnGrantExhausted(func(context.Context, string, string, string) { exhaustedN++ })
	m.tick(context.Background())

	if len(fh.slept) != 0 {
		t.Fatalf("below-grant free server must not hibernate, got %v", fh.slept)
	}
	if exhaustedN != 0 {
		t.Fatalf("onGrantExhausted must not fire below grant, fired %d", exhaustedN)
	}
}

// Metered and flat servers must never touch the free-tier grant counter.
func TestMeterMeteredAndFlatDoNotCallFreeIncr(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat"},
			{ID: "m1", AccountID: "acc1", RamMB: 4096, Plan: "metered"},
		},
		balance: 500_000,
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 1200})
	m.tick(context.Background())

	if len(fb.freeIncrCalls) != 0 {
		t.Fatalf("metered/flat servers must not call IncrFreeAwakeAndGet, got %v", fb.freeIncrCalls)
	}
}

// A free-plan server on a down node must be skipped entirely — no grant
// increment, no debit, no hibernate — mirroring the metered/flat node-down
// behaviour (we cannot verify or act on unreachable-node uptime).
func TestMeterFreeServerNodeDownSkipped(t *testing.T) {
	fb := &fakeBilling{
		running:   []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 2048, Plan: "free", NodeID: "eu-1"}},
		freeTotal: 99999, // would exhaust if reached
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{
		Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 1200,
		NodeDown: func(nodeID string) bool { return nodeID == "eu-1" },
	})
	m.tick(context.Background())

	if len(fb.freeIncrCalls) != 0 {
		t.Fatalf("free server on down node must not call IncrFreeAwakeAndGet, got %v", fb.freeIncrCalls)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("free server on down node must not hibernate, got %v", fh.slept)
	}
}

// A failing IncrFreeAwakeAndGet must fail open: the tick logs and continues to
// the next server (rather than aborting the whole sweep), and OnTick still
// fires at the end of a completed (not list-errored) sweep.
func TestMeterFreeIncrErrorFailsOpenAndTickContinues(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "s1", AccountID: "acc1", RamMB: 2048, Plan: "free"},
			{ID: "m1", AccountID: "acc2", RamMB: 4096, Plan: "metered"},
		},
		balance:     500_000,
		freeIncrErr: errors.New("db down"),
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 1200})
	pinged := 0
	m.SetOnTick(func() { pinged++ })
	m.tick(context.Background())

	if got := fb.debits["m1"]; got != 800 {
		t.Fatalf("metered server after a free-incr error must still be debited, debit = %d, want 800", got)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("free server with incr error must not hibernate, got %v", fh.slept)
	}
	if pinged != 1 {
		t.Fatalf("OnTick must still fire after a per-server incr error, fired %d", pinged)
	}
}

// FreeGrantSeconds == 0 is a defensive guard only (NOT the feature kill
// switch — that's dataPlane.freePoolCores=0 at create-gate/admission;
// validateLoaded defaults FreeGrantHours 0->20 so this should not be reached
// in normal operation). When it is zero, free servers must be skipped
// entirely: no grant increment, no debit, no hibernate.
func TestMeterFreeGrantSecondsZeroSkipsFreeBranch(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 2048, Plan: "free"}},
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12}) // FreeGrantSeconds unset -> 0
	m.tick(context.Background())

	if len(fb.freeIncrCalls) != 0 {
		t.Fatalf("FreeGrantSeconds=0 must skip the free branch entirely, got incr calls %v", fb.freeIncrCalls)
	}
	if _, debited := fb.debits["s1"]; debited {
		t.Fatalf("FreeGrantSeconds=0 must not debit the free server, got %v", fb.debits)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("FreeGrantSeconds=0 must not hibernate the free server, got %v", fh.slept)
	}
}

func TestMonthKeyUTC(t *testing.T) {
	if got := monthKeyUTC(fixedNow); got != "2026-07" {
		t.Fatalf("monthKeyUTC(%v) = %q, want %q", fixedNow, got, "2026-07")
	}
	// A non-UTC input must be normalized to UTC before formatting.
	inTZ := time.Date(2026, 7, 1, 1, 0, 0, 0, time.FixedZone("test+3", 3*3600)) // 2026-06-30 22:00 UTC
	if got := monthKeyUTC(inTZ); got != "2026-06" {
		t.Fatalf("monthKeyUTC(%v) = %q, want %q (UTC-normalized)", inTZ, got, "2026-06")
	}
}

// When a metered server's account MonthSpend has reached or exceeded its
// SpendCap, the meter must hibernate the server AND fire onSpendCapReached
// with the account/server ids plus the SAME monthKey used elsewhere this
// tick (monthKeyUTC(m.now())) — dedup-provable, same pattern as the
// free-tier grant-exhaustion hook.
func TestMeterSpendCapReachedHibernatesAndFiresHook(t *testing.T) {
	fb := &fakeBilling{
		running:    []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"}},
		balance:    500_000, // stays well positive -> balance-enforcement does not fire
		spendCap:   20_000_000,
		monthSpend: 20_000_000, // == cap
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.now = func() time.Time { return fixedNow }
	var reachedAcc, reachedSrv, reachedMonthKey string
	reachedN := 0
	m.SetOnSpendCapReached(func(_ context.Context, accountID, serverID, monthKey string) {
		reachedN++
		reachedAcc, reachedSrv, reachedMonthKey = accountID, serverID, monthKey
	})
	m.tick(context.Background())

	if len(fh.slept) != 1 || fh.slept[0] != "s1" {
		t.Fatalf("expected s1 hibernated at spend-cap reached, got %v", fh.slept)
	}
	if reachedN != 1 || reachedAcc != "acc1" || reachedSrv != "s1" {
		t.Fatalf("onSpendCapReached fired %d times with (%q,%q), want 1 with (acc1,s1)", reachedN, reachedAcc, reachedSrv)
	}
	if reachedMonthKey != "2026-07" {
		t.Fatalf("onSpendCapReached monthKey = %q, want %q", reachedMonthKey, "2026-07")
	}
}

// Below-cap month spend must neither hibernate nor fire the hook.
func TestMeterSpendCapBelowCapNoEnforce(t *testing.T) {
	fb := &fakeBilling{
		running:    []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"}},
		balance:    500_000,
		spendCap:   20_000_000,
		monthSpend: 19_000_000, // just under cap
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	reachedN := 0
	m.SetOnSpendCapReached(func(context.Context, string, string, string) { reachedN++ })
	m.tick(context.Background())

	if len(fh.slept) != 0 {
		t.Fatalf("below spend-cap must not hibernate, got %v", fh.slept)
	}
	if reachedN != 0 {
		t.Fatalf("onSpendCapReached must not fire below cap, fired %d", reachedN)
	}
}

// SpendCap == 0 (disabled) must skip the whole spend-cap branch — cheap-first:
// SpendCap is read but MonthSpend must NOT be called since there is nothing
// to compare it against.
func TestMeterSpendCapZeroSkipsBeforeMonthSpend(t *testing.T) {
	fb := &fakeBilling{
		running:  []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"}},
		balance:  500_000,
		spendCap: 0, // disabled
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetOnSpendCapReached(func(context.Context, string, string, string) {
		t.Fatal("onSpendCapReached must not fire when cap is disabled")
	})
	m.tick(context.Background())

	if len(fb.monthSpendCalls) != 0 {
		t.Fatalf("SpendCap=0 must skip MonthSpend read entirely, got calls %v", fb.monthSpendCalls)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("SpendCap=0 must not hibernate, got %v", fh.slept)
	}
}

// The spend-cap branch must not execute at all when onSpendCapReached is nil
// (unwired — feature not enabled in this binary/mode). No SpendCap read, no
// MonthSpend read, no hibernate.
func TestMeterSpendCapNotWiredSkipsEntirely(t *testing.T) {
	fb := &fakeBilling{
		running:    []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"}},
		balance:    500_000,
		spendCap:   20_000_000,
		monthSpend: 20_000_000, // would trigger if wired
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	// SetOnSpendCapReached deliberately not called.
	m.tick(context.Background())

	if len(fb.spendCapCalls) != 0 {
		t.Fatalf("unwired spend-cap hook must not read SpendCap, got calls %v", fb.spendCapCalls)
	}
	if len(fb.monthSpendCalls) != 0 {
		t.Fatalf("unwired spend-cap hook must not read MonthSpend, got calls %v", fb.monthSpendCalls)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("unwired spend-cap hook must not hibernate, got %v", fh.slept)
	}
}

// Flat and free-plan servers already `continue` before the metered path, so
// the spend-cap branch must never execute for them even when the hook is
// wired and would otherwise trigger.
func TestMeterSpendCapDoesNotAffectFlatOrFree(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "f1", AccountID: "acc1", RamMB: 4096, Plan: "flat"},
			{ID: "free1", AccountID: "acc1", RamMB: 2048, Plan: "free"},
		},
		balance:    500_000,
		spendCap:   20_000_000,
		monthSpend: 20_000_000, // would trigger for a metered server
		freeTotal:  60,
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 1200})
	m.SetOnSpendCapReached(func(context.Context, string, string, string) {
		t.Fatal("onSpendCapReached must not fire for flat/free servers")
	})
	m.tick(context.Background())

	if len(fb.spendCapCalls) != 0 {
		t.Fatalf("flat/free servers must not read SpendCap, got calls %v", fb.spendCapCalls)
	}
	if len(fh.slept) != 0 {
		t.Fatalf("flat/free servers must not hibernate via spend-cap, got %v", fh.slept)
	}
}

// A SpendCap read error must fail OPEN: log and leave the server running
// (the deliberate opposite of the free-tier grant path's fail-open-on-incr,
// but the SAME fail-open direction — a cap is a convenience limit, not a
// security gate, so a read error must never punish the user by sleeping
// their server). The tick must continue to the next server and OnTick must
// still fire.
func TestMeterSpendCapReadErrorFailsOpen(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"},
			{ID: "s2", AccountID: "acc2", RamMB: 4096, Plan: "metered"},
		},
		balance:     500_000, // positive -> balance-enforcement does not fire either
		spendCapErr: errors.New("db down"),
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetOnSpendCapReached(func(context.Context, string, string, string) {
		t.Fatal("onSpendCapReached must not fire when SpendCap read errors")
	})
	pinged := 0
	m.SetOnTick(func() { pinged++ })
	m.tick(context.Background())

	if len(fh.slept) != 0 {
		t.Fatalf("SpendCap read error must fail open (no hibernate), got %v", fh.slept)
	}
	if got := fb.debits["s1"]; got != 800 || fb.debits["s2"] != 800 {
		t.Fatalf("both servers must still be debited despite the spend-cap read error, got %v", fb.debits)
	}
	if pinged != 1 {
		t.Fatalf("OnTick must still fire after a spend-cap read error, fired %d", pinged)
	}
}

// A MonthSpend read error (SpendCap itself readable and >0) must also fail
// open: log, leave the server running, tick continues, OnTick fires.
func TestMeterMonthSpendReadErrorFailsOpen(t *testing.T) {
	fb := &fakeBilling{
		running:       []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"}},
		balance:       500_000,
		spendCap:      20_000_000,
		monthSpendErr: errors.New("db down"),
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetOnSpendCapReached(func(context.Context, string, string, string) {
		t.Fatal("onSpendCapReached must not fire when MonthSpend read errors")
	})
	pinged := 0
	m.SetOnTick(func() { pinged++ })
	m.tick(context.Background())

	if len(fh.slept) != 0 {
		t.Fatalf("MonthSpend read error must fail open (no hibernate), got %v", fh.slept)
	}
	if pinged != 1 {
		t.Fatalf("OnTick must still fire after a month-spend read error, fired %d", pinged)
	}
}

// Balance-enforcement (bal<=0) and spend-cap-enforcement are independent
// triggers: both can fire for the same server in the same tick, and
// hibernate must be safely idempotent (called twice, no error surfaced).
func TestMeterBalanceAndSpendCapBothFireIndependently(t *testing.T) {
	fb := &fakeBilling{
		running:    []store.Server{{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"}},
		balance:    -100, // triggers balance-enforcement too
		spendCap:   20_000_000,
		monthSpend: 20_000_000, // == cap -> triggers spend-cap too
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	var stopped, reached int
	m.SetOnEnforceStop(func(context.Context, string, string) { stopped++ })
	m.SetOnSpendCapReached(func(context.Context, string, string, string) { reached++ })
	m.tick(context.Background())

	if stopped != 1 {
		t.Fatalf("onEnforceStop must fire once, fired %d", stopped)
	}
	if reached != 1 {
		t.Fatalf("onSpendCapReached must fire once, fired %d", reached)
	}
	if len(fh.slept) != 2 {
		t.Fatalf("Hibernate called twice (once per trigger, idempotent), got %d calls: %v", len(fh.slept), fh.slept)
	}
}

// An operator-frozen account gets no service, so it must get no charge. The
// FlatBiller has honoured this since admin-ops shipped ("suspended account: no
// service, no charge (honesty)"); the meter never learned about it, so the two
// billers gave opposite answers to the same honesty question (audit 2026-08-27).
//
// It matters because freezing hibernates servers best-effort: if the stop does
// not land (docker hiccup, server locked mid-start), a metered server keeps
// running AND keeps being charged, while a flat one in the same state runs free.
func TestMeterSkipsFrozenAccounts(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "frozen1", AccountID: "cold", RamMB: 4096, Plan: "metered"},
			{ID: "ok1", AccountID: "warm", RamMB: 4096, Plan: "metered"},
		},
		balance: 500_000,
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetFrozen(func(_ context.Context, accountID string) bool { return accountID == "cold" })
	m.tick(context.Background())

	if got, ok := fb.debits["frozen1"]; ok {
		t.Errorf("frozen account was charged %d µ$ for a service it is not receiving", got)
	}
	if got := fb.debits["ok1"]; got != 800 {
		t.Errorf("unfrozen server debit = %d, want 800", got)
	}
}

// A store error inside the predicate must fail OPEN (charge), matching the
// FlatBiller: a transient read failure must not hand out free compute.
func TestMeterFrozenPredicateFailsOpen(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096, Plan: "metered"}},
		balance: 500_000,
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetFrozen(func(context.Context, string) bool { return false }) // predicate's own fail-open value
	m.tick(context.Background())

	if got := fb.debits["s1"]; got != 800 {
		t.Errorf("debit = %d, want 800 — an unreadable frozen flag must not stop billing", got)
	}
}

// No predicate wired (single-node/dev) must behave exactly as before.
func TestMeterWithoutFrozenPredicateChargesNormally(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096, Plan: "metered"}},
		balance: 500_000,
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.tick(context.Background())
	if got := fb.debits["s1"]; got != 800 {
		t.Errorf("debit = %d, want 800", got)
	}
}

func TestMeterAppliesPartnerDiscount(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "p1", AccountID: "partner", Plan: "metered", RamMB: 1024},
			{ID: "n1", AccountID: "nobody", Plan: "metered", RamMB: 1024},
		},
		balance:   1_000_000,
		discounts: map[string]int32{"partner": 5000},
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: 12_000})
	m.tick(context.Background())
	if fb.debits["p1"] != 100 || fb.lists["p1"] != 200 {
		t.Errorf("partner: debit %d list %d, want 100 / 200", fb.debits["p1"], fb.lists["p1"])
	}
	if fb.debits["n1"] != 200 || fb.lists["n1"] != 200 {
		t.Errorf("non-partner: debit %d list %d, want 200 / 200", fb.debits["n1"], fb.lists["n1"])
	}
}

func TestMeterSweepAbortsWhenDiscountLookupFails(t *testing.T) {
	fb := &fakeBilling{
		running:      []store.Server{{ID: "p1", AccountID: "partner", Plan: "metered", RamMB: 1024}},
		balance:      1_000_000,
		discountsErr: errors.New("db down"),
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: 12_000})
	ticked := false
	m.SetOnTick(func() { ticked = true })
	m.tick(context.Background())
	if len(fb.debits) != 0 || ticked {
		t.Fatalf("debits=%v ticked=%v, want none / false", fb.debits, ticked)
	}
}

// lowNotices records every low-balance notice a biller emits.
type lowNotices []LowBalanceNotice

func (l *lowNotices) hook(_ context.Context, n LowBalanceNotice) { *l = append(*l, n) }

// The low-balance warning goes by runway, not by a fixed amount. One 16 GB
// metered server spends 16384 × 12000 / 1024 = 192 000 µ$/h:
//   - $5.00 lasts 26 h 02 min 30 s — outside the 24 h window, no warning;
//   - $3.00 lasts 15 h 37 min 30 s — the 24 h tier (the old fixed $0.50
//     threshold stayed silent here, leaving ~2.6 h of warning);
//   - $0.30 lasts 1 h 33 min 45 s — the 2 h tier.
func TestMeterRunwayThreshold(t *testing.T) {
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		balance    int64
		wantNotice bool
		wantRunway time.Duration
		wantTier   time.Duration
	}{
		{5_000_000, false, 0, 0},
		{3_000_000, true, 15*time.Hour + 37*time.Minute + 30*time.Second, 24 * time.Hour},
		{300_000, true, time.Hour + 33*time.Minute + 45*time.Second, 2 * time.Hour},
	} {
		fb := &fakeBilling{
			running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 16384, Plan: "metered"}},
			balance: tc.balance,
		}
		m := New(fb, &fakeHib{}, MeterConfig{Interval: time.Minute, RateMicrosPerGBHour: rate12, LowBalanceMicros: 500_000})
		m.now = func() time.Time { return now }
		var got lowNotices
		m.SetNotify(got.hook)
		m.tick(context.Background())

		if !tc.wantNotice {
			if len(got) != 0 {
				t.Errorf("balance %d: notices = %+v, want none (runway past 24h)", tc.balance, got)
			}
			continue
		}
		if len(got) != 1 {
			t.Fatalf("balance %d: notices = %+v, want exactly 1", tc.balance, got)
		}
		n := got[0]
		if n.AccountID != "a1" || n.ServerID != "s1" || n.BalanceMicros != tc.balance {
			t.Errorf("balance %d: notice routed %+v, want account a1 server s1 balance %d", tc.balance, n, tc.balance)
		}
		if n.Runway != tc.wantRunway || n.Tier != tc.wantTier {
			t.Errorf("balance %d: runway %v tier %v, want %v / %v", tc.balance, n.Runway, n.Tier, tc.wantRunway, tc.wantTier)
		}
		if !n.At.Equal(now) {
			t.Errorf("balance %d: notice At = %v, want the meter clock %v", tc.balance, n.At, now)
		}
	}
}

// An account with a running flat server is left to the flat biller. The
// meter cannot tell whether that server's charge for today has landed yet —
// it hasn't from 00:00 UTC until the flat biller's first sweep of the day,
// nor after a flat server starts mid-day — and an estimate that skips a
// pending day charge would promise hours the account does not have. The flat
// biller estimates such accounts right after charging them, metered spend
// included (TestFlatLowBalanceCountsTheAccountsMeteredServers).
func TestMeterLeavesAccountsWithFlatServersToTheFlatBiller(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "m1", AccountID: "mixed", RamMB: 4096, Plan: "metered"},
			{ID: "f1", AccountID: "mixed", RamMB: 16384, Plan: "flat"},
			{ID: "m2", AccountID: "metered-only", RamMB: 4096, Plan: "metered"},
		},
		balance: 100_000, // minutes of runway for either account
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: time.Minute, RateMicrosPerGBHour: rate12, LowBalanceMicros: 500_000})
	var got lowNotices
	m.SetNotify(got.hook)
	m.tick(context.Background())

	if len(got) != 1 || got[0].AccountID != "metered-only" {
		t.Fatalf("notices = %+v, want exactly one, for metered-only", got)
	}
}

// One account, two metered servers: one runway check per account per sweep,
// not one notice per server.
func TestMeterRunwayNoticeOncePerAccountPerTick(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "s1", AccountID: "a1", RamMB: 4096, Plan: "metered"},
			{ID: "s2", AccountID: "a1", RamMB: 4096, Plan: "metered"},
			{ID: "s3", AccountID: "a2", RamMB: 4096, Plan: "metered"},
		},
		balance: 100_000,
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: time.Minute, RateMicrosPerGBHour: rate12, LowBalanceMicros: 500_000})
	var got lowNotices
	m.SetNotify(got.hook)
	m.tick(context.Background())

	perAccount := map[string]int{}
	for _, n := range got {
		perAccount[n.AccountID]++
	}
	if perAccount["a1"] != 1 || perAccount["a2"] != 1 || len(got) != 2 {
		t.Fatalf("notices per account = %v (all: %+v), want a1:1 a2:1", perAccount, got)
	}
}

// lowBalanceMicros: -1 in the config is the documented off switch; it must
// still silence the warning now that the trigger is the runway.
func TestMeterRunwayWarningOffWhenDisabled(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 16384, Plan: "metered"}},
		balance: 100, // runs out within seconds
	}
	m := New(fb, &fakeHib{}, MeterConfig{Interval: time.Minute, RateMicrosPerGBHour: rate12, LowBalanceMicros: -1})
	var got lowNotices
	m.SetNotify(got.hook)
	m.tick(context.Background())
	if len(got) != 0 {
		t.Fatalf("notices = %+v, want none with the warning switched off", got)
	}
}

// capWarnings records every spend-cap warning the meter emits.
type capWarnings []SpendCapWarning

func (c *capWarnings) hook(_ context.Context, w SpendCapWarning) { *c = append(*c, w) }

// At 80% of the monthly cap the owner is warned — once per account per
// sweep, with the real spend and cap — and nothing is stopped. Under 80% no
// warning; at the cap it is the reached path, not a warning.
func TestSpendCapWarnsAt80(t *testing.T) {
	for _, tc := range []struct {
		spent      int64
		wantWarn   bool
		wantReach  bool
		wantAsleep bool
	}{
		{7_999_999, false, false, false},
		{8_000_000, true, false, false},
		{9_999_999, true, false, false},
		{10_000_000, false, true, true},
	} {
		fb := &fakeBilling{
			running: []store.Server{
				{ID: "s1", AccountID: "acc1", RamMB: 4096, Plan: "metered"},
				{ID: "s2", AccountID: "acc1", RamMB: 4096, Plan: "metered"},
			},
			balance:    50_000_000,
			spendCap:   10_000_000,
			monthSpend: tc.spent,
		}
		fh := &fakeHib{}
		m := New(fb, fh, MeterConfig{Interval: time.Minute, RateMicrosPerGBHour: rate12})
		m.now = func() time.Time { return fixedNow }
		var warned capWarnings
		reached := 0
		m.SetOnSpendCapWarning(warned.hook)
		m.SetOnSpendCapReached(func(context.Context, string, string, string) { reached++ })
		m.tick(context.Background())

		if tc.wantWarn {
			if len(warned) != 1 {
				t.Fatalf("spent %d: warnings = %+v, want exactly 1 for the account", tc.spent, warned)
			}
			w := warned[0]
			if w.AccountID != "acc1" || w.ServerID != "s1" || w.MonthKey != "2026-07" || w.SpentMicros != tc.spent || w.CapMicros != 10_000_000 {
				t.Errorf("spent %d: warning = %+v, want acc1/s1/2026-07 spent %d cap 10000000", tc.spent, w, tc.spent)
			}
		} else if len(warned) != 0 {
			t.Errorf("spent %d: warnings = %+v, want none", tc.spent, warned)
		}
		if gotReach := reached > 0; gotReach != tc.wantReach {
			t.Errorf("spent %d: reached fired %d times, want fired=%v", tc.spent, reached, tc.wantReach)
		}
		if gotAsleep := len(fh.slept) > 0; gotAsleep != tc.wantAsleep {
			t.Errorf("spent %d: slept %v, want asleep=%v", tc.spent, fh.slept, tc.wantAsleep)
		}
	}
}

// A comped account (100 %, store.CompBps) is neither charged nor stopped, even
// at a negative balance; a non-comped account at the same balance still is.
func TestMeterCompSkipsChargeAndStop(t *testing.T) {
	fb := &fakeBilling{
		running: []store.Server{
			{ID: "c1", AccountID: "comped", Plan: "metered", RamMB: 32768},
			{ID: "n1", AccountID: "nobody", Plan: "metered", RamMB: 1024},
		},
		balance:   -5_000_000,
		discounts: map[string]int32{"comped": store.CompBps},
	}
	fh := &fakeHib{}
	m := New(fb, fh, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: 12_000})
	m.tick(context.Background())
	if _, ok := fb.debits["c1"]; ok {
		t.Errorf("comped server charged: %d", fb.debits["c1"])
	}
	for _, id := range fh.slept {
		if id == "c1" {
			t.Fatalf("comped server stopped at a negative balance: %v", fh.slept)
		}
	}
	if len(fh.slept) != 1 || fh.slept[0] != "n1" {
		t.Fatalf("slept = %v, want only n1", fh.slept)
	}
}
