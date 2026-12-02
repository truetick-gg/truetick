package store

import (
	"context"
	"errors"
	"testing"
)

// seedResizeServer creates an account with balanceMicros and one flat server
// at 4096 MB, returning (accountID, serverID).
func seedResizeServer(t *testing.T, s *Store, balanceMicros int64) (string, string) {
	t.Helper()
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "resize-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if balanceMicros > 0 {
		if _, err := s.TopUp(ctx, acc, balanceMicros); err != nil {
			t.Fatal(err)
		}
	}
	id := "resize-" + randID()
	srv, err := s.CreateServer(ctx, Server{
		ID: id, Hostname: id + ".host", Container: "mc_" + id, Addr: "127.0.0.1:25575",
		AccountID: acc, RamMB: 4096, Type: "PAPER", Version: "1.21", Plan: "flat", NodeID: "na-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return acc, srv.ID
}

func TestResizeServerWithChargeHappyPath(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, srvID := seedResizeServer(t, s, 1_000_000)

	r, err := s.ResizeServerWithCharge(ctx, "flat-resize:"+srvID+":1", "flat-resize:"+srvID+":1 resize 4096→8192 MB", acc, srvID, 200_000, 200_000, 8192)
	if err != nil {
		t.Fatalf("ResizeServerWithCharge: %v", err)
	}
	if r.RamMB != 8192 {
		t.Errorf("RamMB = %d, want 8192", r.RamMB)
	}
	w, err := s.GetWallet(ctx, acc)
	if err != nil || w.BalanceMicros != 800_000 {
		t.Fatalf("balance = %d (err %v), want 800000", w.BalanceMicros, err)
	}
	entries, err := s.ListLedger(ctx, acc, 10)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range entries {
		if e.Kind == "flat" && e.AmountMicros == -200_000 && e.ServerID == srvID {
			found = true
			if e.Note == "" {
				t.Errorf("resize ledger entry has empty note")
			}
		}
	}
	if !found {
		t.Fatalf("no flat resize ledger entry: %+v", entries)
	}
}

func TestResizeServerWithChargeInsufficientBalanceIsAtomic(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, srvID := seedResizeServer(t, s, 100_000) // less than the 200000 charge

	_, err := s.ResizeServerWithCharge(ctx, "flat-resize:"+srvID+":2", "n", acc, srvID, 200_000, 200_000, 8192)
	if !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("err = %v, want ErrInsufficientBalance", err)
	}
	// Nothing written: ram unchanged, no ledger entry, event not burned.
	srv, err := s.GetServer(ctx, srvID)
	if err != nil || srv.RamMB != 4096 {
		t.Fatalf("ram after refusal = %d (err=%v), want 4096", srv.RamMB, err)
	}
	exists, err := s.WebhookEventExists(ctx, "flat-resize:"+srvID+":2")
	if err != nil || exists {
		t.Fatalf("event burned by a rolled-back charge (exists=%v err=%v)", exists, err)
	}
	// Retry after top-up succeeds with the SAME eventID (not poisoned).
	if _, err := s.TopUp(ctx, acc, 500_000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResizeServerWithCharge(ctx, "flat-resize:"+srvID+":2", "n", acc, srvID, 200_000, 200_000, 8192); err != nil {
		t.Fatalf("retry after topup: %v", err)
	}
}

func TestResizeServerWithChargeDuplicateEventSkipsCharge(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, srvID := seedResizeServer(t, s, 1_000_000)

	if _, err := s.ResizeServerWithCharge(ctx, "flat-resize:"+srvID+":3", "n", acc, srvID, 200_000, 200_000, 8192); err != nil {
		t.Fatal(err)
	}
	// Same eventID again (double-submit in the same second): ram applies, no second debit.
	if _, err := s.ResizeServerWithCharge(ctx, "flat-resize:"+srvID+":3", "n", acc, srvID, 200_000, 200_000, 16384); err != nil {
		t.Fatal(err)
	}
	w, _ := s.GetWallet(ctx, acc)
	if w.BalanceMicros != 800_000 {
		t.Errorf("balance = %d, want 800000 (single charge)", w.BalanceMicros)
	}
	srv, _ := s.GetServer(ctx, srvID)
	if srv.RamMB != 16384 {
		t.Errorf("RamMB = %d, want 16384", srv.RamMB)
	}
}

func TestResizeServerWithChargeZeroMicrosJustResizes(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, srvID := seedResizeServer(t, s, 0) // empty wallet is fine for a free resize

	r, err := s.ResizeServerWithCharge(ctx, "", "", acc, srvID, 0, 0, 2048)
	if err != nil || r.RamMB != 2048 {
		t.Fatalf("zero-charge resize: ram=%d err=%v", r.RamMB, err)
	}
	entries, _ := s.ListLedger(ctx, acc, 10)
	for _, e := range entries {
		if e.Kind == "flat" {
			t.Errorf("unexpected flat ledger entry on zero-charge resize: %+v", e)
		}
	}
}

// TestResizeServerWithChargeExactBalanceBoundaryThenInsufficient covers the
// debit-then-check boundary that guards against the balance check→debit race
// (two concurrent charges with different eventIDs must never both pass a
// stale-read check and drive the balance negative). This test is sequential,
// not concurrent — it doesn't reproduce the race itself (that needs two
// transactions interleaved between SELECT and UPDATE), but it pins the
// externally-observable contract the fix must preserve: a charge landing
// exactly on the remaining balance succeeds and ends at 0, and the very next
// charge (a different eventID, so not a dedup no-op) against that now-zero
// balance is refused with the balance and ram left untouched.
func TestResizeServerWithChargeExactBalanceBoundaryThenInsufficient(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, srvID := seedResizeServer(t, s, 200_000) // exactly the first charge amount

	r, err := s.ResizeServerWithCharge(ctx, "flat-resize:"+srvID+":boundary-1", "n", acc, srvID, 200_000, 200_000, 8192)
	if err != nil {
		t.Fatalf("exact-balance charge should succeed: %v", err)
	}
	if r.RamMB != 8192 {
		t.Errorf("RamMB = %d, want 8192", r.RamMB)
	}
	w, err := s.GetWallet(ctx, acc)
	if err != nil || w.BalanceMicros != 0 {
		t.Fatalf("balance = %d (err %v), want 0", w.BalanceMicros, err)
	}

	// Distinct eventID (not a dedup no-op) against the now-zero balance.
	_, err = s.ResizeServerWithCharge(ctx, "flat-resize:"+srvID+":boundary-2", "n", acc, srvID, 1, 1, 16384)
	if !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("err = %v, want ErrInsufficientBalance", err)
	}
	w2, err := s.GetWallet(ctx, acc)
	if err != nil || w2.BalanceMicros != 0 {
		t.Fatalf("balance after refusal = %d (err %v), want unchanged 0", w2.BalanceMicros, err)
	}
	srv, err := s.GetServer(ctx, srvID)
	if err != nil || srv.RamMB != 8192 {
		t.Fatalf("ram after refusal = %d (err=%v), want unchanged 8192", srv.RamMB, err)
	}
}

func TestWebhookEventExists(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, srvID := seedResizeServer(t, s, 1_000_000)
	if exists, err := s.WebhookEventExists(ctx, "flat-day:"+srvID+":2026-07-13"); err != nil || exists {
		t.Fatalf("pre: exists=%v err=%v", exists, err)
	}
	if _, _, err := s.ProcessFlatCharge(ctx, "flat-day:"+srvID+":2026-07-13", acc, srvID, 400_000, 400_000); err != nil {
		t.Fatal(err)
	}
	if exists, err := s.WebhookEventExists(ctx, "flat-day:"+srvID+":2026-07-13"); err != nil || !exists {
		t.Fatalf("post: exists=%v err=%v", exists, err)
	}
}
