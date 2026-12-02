package store

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestProcessTopUpIdempotentGuard is a behavior guard for the creditTopUpTx
// refactor: duplicate eventID must be a no-op (returns false, nil).
func TestProcessTopUpIdempotentGuard(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	_, _ = s.pool.Exec(ctx, "TRUNCATE webhook_events")
	acc := "default" // freshStore resets wallets but keeps the default row

	first, err := s.ProcessTopUp(ctx, "evt-guard-1", acc, 5_000_000, 0, 0, 20)
	if err != nil || !first {
		t.Fatalf("first top-up: credited=%v err=%v", first, err)
	}
	dup, err := s.ProcessTopUp(ctx, "evt-guard-1", acc, 5_000_000, 0, 0, 20)
	if err != nil || dup {
		t.Fatalf("duplicate top-up: credited=%v err=%v (want false,nil)", dup, err)
	}
}

// TestConcurrentDebitsNotLost proves parallel DebitAndLog calls on one wallet
// are serialized by Postgres row locks — no debit is lost (spec §9).
func TestConcurrentDebitsNotLost(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.TopUp(ctx, "default", 1_000_000); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = s.DebitAndLog(ctx, "default", "s1", 100_000, 100_000) }()
	}
	wg.Wait()
	w, err := s.GetWallet(ctx, "default")
	if err != nil || w.BalanceMicros != 800_000 {
		t.Fatalf("balance = %d, want 800000 (%v)", w.BalanceMicros, err)
	}
	entries, _ := s.ListLedger(ctx, "default", 10)
	if len(entries) != 2 { // 1 topup + 1 rolled-up accrual (same day, same server)
		t.Fatalf("ledger entries = %d, want 2", len(entries))
	}
	// the single accrual row carries both debits accumulated in place
	for _, e := range entries {
		if e.Kind == "accrual" && e.AmountMicros != -200_000 {
			t.Fatalf("rolled-up accrual = %d, want -200000", e.AmountMicros)
		}
	}
}

func TestDebitAndLogRollsUpPerDay(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.TopUp(ctx, "default", 1_000_000); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 6, 13, 12, 0, 0, 0, time.UTC)
	// two ticks, same UTC day, same server
	if _, err := s.debitAndLogAt(ctx, "default", "s1", 300_000, 300_000, day); err != nil {
		t.Fatal(err)
	}
	if _, err := s.debitAndLogAt(ctx, "default", "s1", 200_000, 200_000, day.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// next day, same server
	if _, err := s.debitAndLogAt(ctx, "default", "s1", 100_000, 100_000, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	entries, err := s.ListLedger(ctx, "default", 50)
	if err != nil {
		t.Fatal(err)
	}
	var accruals []LedgerEntry
	for _, e := range entries {
		if e.Kind == "accrual" {
			accruals = append(accruals, e)
		}
	}
	if len(accruals) != 2 {
		t.Fatalf("accrual rows = %d, want 2 (one per day)", len(accruals))
	}
	var day1 int64
	for _, e := range accruals {
		if e.Note == "accrual-day:s1:2026-06-13" {
			day1 = e.AmountMicros
		}
	}
	if day1 != -500_000 {
		t.Fatalf("day1 accrual = %d, want -500000", day1)
	}
	w, _ := s.GetWallet(ctx, "default")
	if w.BalanceMicros != 400_000 { // 1_000_000 - (300k+200k+100k)
		t.Fatalf("balance = %d, want 400000", w.BalanceMicros)
	}
}

func TestWalletTopUpDebitLedger(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t) // from store_test.go; truncates servers
	// Reset billing tables for a clean state.
	if _, err := s.pool.Exec(ctx, "TRUNCATE ledger; UPDATE wallets SET balance_micros=0 WHERE account_id='default'"); err != nil {
		t.Fatal(err)
	}

	w, err := s.TopUp(ctx, "default", 1_000_000) // +$1.00
	if err != nil || w.BalanceMicros != 1_000_000 {
		t.Fatalf("topup: %+v %v", w, err)
	}
	bal, err := s.DebitAndLog(ctx, "default", "s1", 300_000, 300_000) // -$0.30
	if err != nil || bal != 700_000 {
		t.Fatalf("debit: bal=%d %v", bal, err)
	}
	entries, err := s.ListLedger(ctx, "default", 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("ledger: %d entries, err=%v", len(entries), err)
	}
	// newest first: accrual -300000 then topup +1000000
	if entries[0].AmountMicros != -300_000 || entries[0].Kind != "accrual" {
		t.Fatalf("entry0 = %+v", entries[0])
	}
}

func TestListRunningServers(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "r1", Hostname: "r.host", Container: "mc_r1", Addr: "127.0.0.1:25575", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetServerState(ctx, "r1", "running"); err != nil {
		t.Fatal(err)
	}
	run, err := s.ListRunningServers(ctx)
	if err != nil || len(run) != 1 || run[0].RamMB != 2048 || run[0].AccountID != "default" {
		t.Fatalf("running: %+v %v", run, err)
	}
}

// FlatBiller charges exactly the servers this query returns, so the panel's
// flat copy — "a day it stays stopped isn't charged" (web/lib/plan.ts,
// HibernatedHero) — is only true while a stopped flat server stays out of
// it. Pin that: a hibernated flat server is not listed next to a running one.
func TestListRunningServersLeavesStoppedFlatServersOut(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	for _, srv := range []Server{
		{ID: "flat-on", Hostname: "flat-on.host", Container: "mc_flat-on", Addr: "127.0.0.1:25577", AccountID: "default", RamMB: 4096, Plan: "flat"},
		{ID: "flat-off", Hostname: "flat-off.host", Container: "mc_flat-off", Addr: "127.0.0.1:25578", AccountID: "default", RamMB: 4096, Plan: "flat"},
	} {
		if _, err := s.CreateServer(ctx, srv); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SetServerState(ctx, "flat-on", "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetServerState(ctx, "flat-off", "hibernated"); err != nil {
		t.Fatal(err)
	}
	run, err := s.ListRunningServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range run {
		got = append(got, r.ID+"/"+r.Plan+"/"+r.State)
	}
	if len(run) != 1 || run[0].ID != "flat-on" || run[0].Plan != "flat" {
		t.Fatalf("running = %v, want only flat-on/flat/running (flat-off is hibernated and must not be billed)", got)
	}
}
