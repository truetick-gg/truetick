package store

import (
	"context"
	"testing"
	"time"
)

// Integration: needs TEST_DATABASE_URL (compose Postgres). Mirrors flat_test.go.
func TestAccountDiscountRoundtripAndEffective(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "disc-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	until := now.Add(90 * 24 * time.Hour)

	d, err := s.AccountDiscount(ctx, acc)
	if err != nil || d.Bps != 0 || d.Until != nil || d.Note != "" {
		t.Fatalf("fresh account: %+v err=%v, want zero discount", d, err)
	}
	if err := s.SetAccountDiscount(ctx, acc, 5000, &until, "partner: test"); err != nil {
		t.Fatal(err)
	}
	d, err = s.AccountDiscount(ctx, acc)
	if err != nil || d.Bps != 5000 || d.Until == nil || !d.Until.Equal(until) || d.Note != "partner: test" {
		t.Fatalf("after set: %+v err=%v", d, err)
	}

	active, err := s.ListActiveDiscounts(ctx, now)
	if err != nil || active[acc] != 5000 {
		t.Fatalf("active at now: %v err=%v, want %s=5000", active, err, acc)
	}
	// Boundary: exactly at `until` the discount is no longer active (until > now is false).
	active, err = s.ListActiveDiscounts(ctx, until)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := active[acc]; ok {
		t.Fatalf("discount must not be active at its own until instant")
	}
	if got := EffectiveDiscountBps(5000, &until, until); got != 0 {
		t.Fatalf("EffectiveDiscountBps at until = %d, want 0", got)
	}
	if got := EffectiveDiscountBps(5000, &until, now); got != 5000 {
		t.Fatalf("EffectiveDiscountBps before until = %d, want 5000", got)
	}
	if got := EffectiveDiscountBps(5000, nil, now); got != 5000 {
		t.Fatalf("EffectiveDiscountBps with nil until = %d, want 5000", got)
	}

	// bps 0 clears until and note (the RPC passes nil/"" — the store must store what it's told).
	if err := s.SetAccountDiscount(ctx, acc, 0, nil, ""); err != nil {
		t.Fatal(err)
	}
	d, _ = s.AccountDiscount(ctx, acc)
	if d.Bps != 0 || d.Until != nil || d.Note != "" {
		t.Fatalf("after clear: %+v", d)
	}
}

// has finds the row for accountID among rows, or nil. Kept assertions
// readable when a query can legitimately also return rows this test didn't
// create (see TestListDiscountsExpiringBetween).
func has(rows []ExpiringDiscount, accountID string) *ExpiringDiscount {
	for i := range rows {
		if rows[i].AccountID == accountID {
			return &rows[i]
		}
	}
	return nil
}

// TestListDiscountsExpiringBetween asserts on the three accounts it creates,
// not on the full row count: freshStore()'s reset doesn't truncate accounts
// (see internal/store/store_test.go), so running this test more than once
// against the same live Postgres — no wipe in between — leaves prior runs'
// accounts in the table with discount_until at the same fixed-`now`-relative
// offsets. A row-count assertion would then fail on the 2nd+ run even though
// nothing is broken; filtering by this run's own account ids keeps the test
// idempotent while still using a deterministic literal `now`.
func TestListDiscountsExpiringBetween(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	now := time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)
	mk := func(days int) string {
		acc, _, _, err := s.CreateUserAccount(ctx, "exp-"+randID()+"@x.com", "hash", 0, "", "", 0)
		if err != nil {
			t.Fatal(err)
		}
		u := now.Add(time.Duration(days) * 24 * time.Hour)
		if err := s.SetAccountDiscount(ctx, acc, 5000, &u, "n"); err != nil {
			t.Fatal(err)
		}
		return acc
	}
	soon := mk(5)
	far := mk(20)
	past := mk(-2)

	warnRows, err := s.ListDiscountsExpiringBetween(ctx, now, now.Add(14*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	r := has(warnRows, soon)
	if r == nil {
		t.Fatalf("warn window (now, now+14d] missing %s", soon)
	}
	if r.Bps != 5000 || r.Note != "n" {
		t.Fatalf("warn window row for %s = %+v, want Bps=5000 Note=n", soon, r)
	}
	if has(warnRows, far) != nil {
		t.Fatalf("warn window (now, now+14d] must not contain far-future %s", far)
	}
	if has(warnRows, past) != nil {
		t.Fatalf("warn window (now, now+14d] must not contain past %s", past)
	}

	endedRows, err := s.ListDiscountsExpiringBetween(ctx, now.Add(-7*24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if has(endedRows, past) == nil {
		t.Fatalf("ended window (now-7d, now] missing %s", past)
	}
	if has(endedRows, soon) != nil {
		t.Fatalf("ended window (now-7d, now] must not contain %s", soon)
	}
	if has(endedRows, far) != nil {
		t.Fatalf("ended window (now-7d, now] must not contain %s", far)
	}
}

func TestClaimEventOnce(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	ok, err := s.ClaimEvent(ctx, "discount-expiring:acc:1")
	if err != nil || !ok {
		t.Fatalf("first claim: ok=%v err=%v", ok, err)
	}
	ok, err = s.ClaimEvent(ctx, "discount-expiring:acc:1")
	if err != nil || ok {
		t.Fatalf("second claim: ok=%v err=%v, want false", ok, err)
	}
}

// Integration: AccountFunded = positive wallet OR an active comp; a lapsed comp,
// a partner discount and an empty wallet are all unfunded.
func TestAccountFundedComp(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "comp-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	check := func(label string, wantFunded, wantComped bool) {
		t.Helper()
		f, err := s.AccountFunded(ctx, acc)
		if err != nil || f != wantFunded {
			t.Fatalf("%s: funded=%v err=%v, want %v", label, f, err, wantFunded)
		}
		c, err := s.AccountComped(ctx, acc)
		if err != nil || c != wantComped {
			t.Fatalf("%s: comped=%v err=%v, want %v", label, c, err, wantComped)
		}
	}
	check("empty wallet, no discount", false, false)

	future := time.Now().Add(24 * time.Hour)
	if err := s.SetAccountDiscount(ctx, acc, 5000, &future, "partner"); err != nil {
		t.Fatal(err)
	}
	check("partner 50%", false, false)

	if err := s.SetAccountDiscount(ctx, acc, CompBps, &future, "comp"); err != nil {
		t.Fatal(err)
	}
	check("active comp, empty wallet", true, true)

	if _, err := s.AdjustWallet(ctx, acc, -1_000_000, "test debit"); err != nil {
		t.Fatal(err)
	}
	check("active comp, negative wallet", true, true)

	past := time.Now().Add(-time.Hour)
	if err := s.SetAccountDiscount(ctx, acc, CompBps, &past, "comp"); err != nil {
		t.Fatal(err)
	}
	check("lapsed comp, negative wallet", false, false)

	if _, err := s.AdjustWallet(ctx, acc, 2_000_000, "test credit"); err != nil {
		t.Fatal(err)
	}
	check("lapsed comp, positive wallet", true, false)
}
