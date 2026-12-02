package store

import (
	"context"
	"testing"
)

func TestSpendCapRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	if c, err := s.SpendCap(ctx, acc); err != nil || c != 0 {
		t.Fatalf("default: cap=%d err=%v, want 0", c, err)
	}
	if err := s.SetSpendCap(ctx, acc, 20_000_000); err != nil {
		t.Fatalf("set: %v", err)
	}
	if c, _ := s.SpendCap(ctx, acc); c != 20_000_000 {
		t.Fatalf("after set: %d", c)
	}
	if err := s.SetSpendCap(ctx, acc, 0); err != nil { // disable
		t.Fatalf("disable: %v", err)
	}
	if c, _ := s.SpendCap(ctx, acc); c != 0 {
		t.Fatalf("after disable: %d", c)
	}
}

// TestMonthSpend seeds ledger rows anchored to date_trunc('month', now() AT TIME
// ZONE 'UTC') rather than "N days ago": day-anchored offsets (1/2 days ago) can
// slide into the previous calendar month when the test runs on the 1st or 2nd of
// a UTC month, making the assertion flaky right at the month boundary. Anchoring
// to the month start plus a fixed offset keeps the two "this-month" rows and the
// one "previous-month" row deterministic regardless of what day the suite runs.
func TestMonthSpend(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	if n, err := s.MonthSpend(ctx, acc); err != nil || n != 0 {
		t.Fatalf("empty: %d err=%v", n, err)
	}
	// Two accrual rows this UTC month (month-start anchored, guaranteed in-window)
	// + one flat row (must NOT count) + one accrual row guaranteed in the
	// previous UTC month.
	seed := func(offset, kind string, micros int64, note string) {
		if _, err := s.pool.Exec(ctx,
			`INSERT INTO ledger (account_id, ts, amount_micros, kind, server_id, note)
			 VALUES ($1, (date_trunc('month', now() AT TIME ZONE 'UTC') + ($2)::interval) AT TIME ZONE 'UTC', $3, $4, 'srv1', $5)`,
			acc, offset, micros, kind, note); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	seed("2 hours", "accrual", -100_000, "a1")
	seed("1 day 2 hours", "accrual", -50_000, "a2")
	seed("2 hours 30 minutes", "flat", -300_000, "f1") // flat не считается
	seed("-5 days", "accrual", -900_000, "old")        // гарантированно прошлый месяц
	n, err := s.MonthSpend(ctx, acc)
	if err != nil || n != 150_000 {
		t.Fatalf("MonthSpend=%d err=%v; want 150000 (accrual this-month only)", n, err)
	}
}
