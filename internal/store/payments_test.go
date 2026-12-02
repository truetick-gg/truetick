package store

import (
	"context"
	"errors"
	"testing"
)

func TestProcessTopUpIdempotent(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t) // resets ledger + wallet; webhook_events truncated below
	_, _ = s.pool.Exec(ctx, "TRUNCATE webhook_events")

	// first delivery credits (eventID carries its source prefix)
	credited, err := s.ProcessTopUp(ctx, "paddle:evt_1", "default", 10_000_000, 0, 0, 20) // $10
	if err != nil || !credited {
		t.Fatalf("first: credited=%v err=%v", credited, err)
	}
	w, _ := s.GetWallet(ctx, "default")
	if w.BalanceMicros != 10_000_000 {
		t.Fatalf("balance = %d, want 10000000", w.BalanceMicros)
	}
	// duplicate delivery is a no-op
	credited, err = s.ProcessTopUp(ctx, "paddle:evt_1", "default", 10_000_000, 0, 0, 20)
	if err != nil || credited {
		t.Fatalf("dup: credited=%v err=%v (want false,nil)", credited, err)
	}
	w, _ = s.GetWallet(ctx, "default")
	if w.BalanceMicros != 10_000_000 {
		t.Fatalf("balance after dup = %d, want 10000000 (no double credit)", w.BalanceMicros)
	}
	entries, _ := s.ListLedger(ctx, "default", 10)
	if len(entries) != 1 || entries[0].Kind != "topup" || entries[0].Note != "paddle:evt_1" {
		t.Fatalf("ledger = %+v", entries)
	}
}

// TestProcessReversalClawsBack: a refund/chargeback DEBITS the wallet and writes
// a "refund" ledger row, idempotently per eventID (M-1).
func TestProcessReversalClawsBack(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "TRUNCATE webhook_events")

	if _, err := s.ProcessTopUp(ctx, "paddle:t1", "default", 10_000_000, 0, 0, 20); err != nil { // +$10
		t.Fatal(err)
	}
	reversed, err := s.ProcessReversal(ctx, "paddle:adj1", "default", 4_000_000) // -$4
	if err != nil || !reversed {
		t.Fatalf("reversal: reversed=%v err=%v", reversed, err)
	}
	w, _ := s.GetWallet(ctx, "default")
	if w.BalanceMicros != 6_000_000 {
		t.Fatalf("balance = %d, want 6000000", w.BalanceMicros)
	}
	// duplicate reversal is a no-op (idempotent by eventID)
	reversed, err = s.ProcessReversal(ctx, "paddle:adj1", "default", 4_000_000)
	if err != nil || reversed {
		t.Fatalf("dup reversal: reversed=%v err=%v (want false,nil)", reversed, err)
	}
	w, _ = s.GetWallet(ctx, "default")
	if w.BalanceMicros != 6_000_000 {
		t.Fatalf("balance after dup = %d, want 6000000 (no double debit)", w.BalanceMicros)
	}
	entries, _ := s.ListLedger(ctx, "default", 10) // newest first
	if len(entries) != 2 || entries[0].Kind != "refund" || entries[0].AmountMicros != -4_000_000 || entries[0].Note != "paddle:adj1" {
		t.Fatalf("ledger = %+v", entries)
	}
}

// A clawback may push the balance negative (the credit was already spent); the
// ≤0 enforcement gate handles it, exactly as for metered overspend.
func TestProcessReversalMayGoNegative(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "TRUNCATE webhook_events")
	if _, err := s.ProcessTopUp(ctx, "paddle:t2", "default", 5_000_000, 0, 0, 20); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProcessReversal(ctx, "paddle:adj2", "default", 8_000_000); err != nil {
		t.Fatal(err)
	}
	w, _ := s.GetWallet(ctx, "default")
	if w.BalanceMicros != -3_000_000 {
		t.Fatalf("balance = %d, want -3000000 (clawback exceeds remaining credit)", w.BalanceMicros)
	}
}

// An unknown-account reversal returns ErrUnknownAccount and persists no dedup row.
func TestProcessReversalUnknownAccount(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "TRUNCATE webhook_events")
	reversed, err := s.ProcessReversal(ctx, "paddle:adj_ghost", "ghost", 1_000_000)
	if reversed || !errors.Is(err, ErrUnknownAccount) {
		t.Fatalf("ghost: reversed=%v err=%v (want false, ErrUnknownAccount)", reversed, err)
	}
}

// TestProcessTopUpUnknownAccount: crediting a non-existent account returns the
// ErrUnknownAccount sentinel and persists NO dedup row — so once the account
// exists, a later delivery with the same event id can still credit.
func TestProcessTopUpUnknownAccount(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "TRUNCATE webhook_events")

	// no wallet for "ghost" -> ErrUnknownAccount
	credited, err := s.ProcessTopUp(ctx, "paddle:evt_ghost", "ghost", 5_000_000, 0, 0, 20)
	if credited || !errors.Is(err, ErrUnknownAccount) {
		t.Fatalf("ghost: credited=%v err=%v (want false, ErrUnknownAccount)", credited, err)
	}

	// dedup row must have been rolled back: a corrected delivery (same event id,
	// now a real account) still credits.
	credited, err = s.ProcessTopUp(ctx, "paddle:evt_ghost", "default", 5_000_000, 0, 0, 20)
	if err != nil || !credited {
		t.Fatalf("corrected: credited=%v err=%v (want true, nil — dedup row must not persist)", credited, err)
	}
	w, _ := s.GetWallet(ctx, "default")
	if w.BalanceMicros != 5_000_000 {
		t.Fatalf("balance = %d, want 5000000", w.BalanceMicros)
	}
}

// TestProcessTopUpDistinctEventsCredit proves distinct prefixed event ids each
// credit independently, while a repeat of a prefixed id dedupes (Paddle is the
// sole rail; the source prefix on the event id is part of the dedup key).
func TestProcessTopUpDistinctEventsCredit(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "TRUNCATE webhook_events")

	// distinct event ids -> two distinct credits (no dedup collision)
	if _, err := s.ProcessTopUp(ctx, "paddle:evt1", "default", 1_000_000, 0, 0, 20); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProcessTopUp(ctx, "paddle:evt2", "default", 2_000_000, 0, 0, 20); err != nil {
		t.Fatal(err)
	}
	w, _ := s.GetWallet(ctx, "default")
	if w.BalanceMicros != 3_000_000 {
		t.Fatalf("distinct events should both credit: balance=%d", w.BalanceMicros)
	}
	// repeat of the same prefixed id -> deduped (no extra credit)
	if _, err := s.ProcessTopUp(ctx, "paddle:evt1", "default", 1_000_000, 0, 0, 20); err != nil {
		t.Fatal(err)
	}
	w2, _ := s.GetWallet(ctx, "default")
	if w2.BalanceMicros != 3_000_000 {
		t.Fatalf("dedup failed: balance=%d", w2.BalanceMicros)
	}
}
