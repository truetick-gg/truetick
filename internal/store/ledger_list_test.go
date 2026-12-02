package store

import (
	"context"
	"testing"
	"time"
)

// Integration: needs TEST_DATABASE_URL. The ledger keeps the list price next
// to the charged amount (spec §4.1) so the statement and the snapshot SQL can
// show what a discount cost without re-deriving a rate.
func TestProcessFlatChargeStoresListAmount(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "list-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopUp(ctx, acc, 1_000_000); err != nil {
		t.Fatal(err)
	}
	charged, bal, err := s.ProcessFlatCharge(ctx, "flat-day:srvL:2026-09-02", acc, "srvL", 200_000, 400_000)
	if err != nil || !charged || bal != 800_000 {
		t.Fatalf("charge: charged=%v bal=%d err=%v", charged, bal, err)
	}
	entries, err := s.ListLedger(ctx, acc, 10)
	if err != nil {
		t.Fatal(err)
	}
	var flat, topup *LedgerEntry
	for i := range entries {
		switch entries[i].Kind {
		case "flat":
			flat = &entries[i]
		case "topup":
			topup = &entries[i]
		}
	}
	if flat == nil || flat.AmountMicros != -200_000 || flat.ListAmountMicros == nil || *flat.ListAmountMicros != -400_000 {
		t.Fatalf("flat row = %+v, want amount -200000 list -400000", flat)
	}
	if topup == nil || topup.ListAmountMicros != nil {
		t.Fatalf("topup row must carry no list amount: %+v", topup)
	}
}

func TestDebitAndLogAccumulatesListAmount(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "acc-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopUp(ctx, acc, 1_000_000); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 9, 2, 10, 0, 0, 0, time.UTC)
	// Two ticks in one UTC day: 100 charged of 200 list, then 200 of 200
	// (discount changed mid-day) — both sums must add up independently.
	if _, err := s.debitAndLogAt(ctx, acc, "srvA", 100, 200, day); err != nil {
		t.Fatal(err)
	}
	if _, err := s.debitAndLogAt(ctx, acc, "srvA", 200, 200, day.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	entries, err := s.ListLedger(ctx, acc, 10)
	if err != nil {
		t.Fatal(err)
	}
	var accruals int
	for _, e := range entries {
		if e.Kind != "accrual" {
			continue
		}
		accruals++
		if e.AmountMicros != -300 || e.ListAmountMicros == nil || *e.ListAmountMicros != -400 {
			t.Fatalf("accrual row = amount %d list %v, want -300 / -400", e.AmountMicros, e.ListAmountMicros)
		}
	}
	if accruals != 1 {
		t.Fatalf("accrual rows = %d, want 1 (rolled up per day)", accruals)
	}
}

// A row that accumulated before migration 0073 (list NULL) must seed its list
// side from what was actually charged — no discount existed then, so charged
// == list — instead of from 0, which would caption a non-partner's day with
// a list price smaller than what they paid.
func TestDebitAndLogSeedsLegacyAccrualListFromCharged(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "legacy-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopUp(ctx, acc, 1_000_000); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 9, 2, 10, 0, 0, 0, time.UTC)
	note := "accrual-day:srvL:2026-09-02"
	// Simulate a pre-0073 row: accrual with NULL list_amount_micros.
	if _, err := s.pool.Exec(ctx, `INSERT INTO ledger (account_id, amount_micros, kind, server_id, note) VALUES ($1, -300000, 'accrual', 'srvL', $2)`, acc, note); err != nil {
		t.Fatal(err)
	}
	if _, err := s.debitAndLogAt(ctx, acc, "srvL", 200, 200, day); err != nil {
		t.Fatal(err)
	}
	entries, err := s.ListLedger(ctx, acc, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind != "accrual" {
			continue
		}
		if e.AmountMicros != -300_200 || e.ListAmountMicros == nil || *e.ListAmountMicros != -300_200 {
			t.Fatalf("legacy accrual after tick = amount %d list %v, want -300200 / -300200", e.AmountMicros, e.ListAmountMicros)
		}
		return
	}
	t.Fatalf("no accrual row found")
}
