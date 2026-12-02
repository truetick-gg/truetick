package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// seedAccount creates a real account+wallet and returns its accountID.
func seedAccount(t *testing.T, s *Store) string {
	t.Helper()
	ctx := context.Background()
	email := "promo-" + randID() + "@e.com"
	accountID, _, _, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("seedAccount: %v", err)
	}
	return accountID
}

func TestRedeemPromoLifecycle(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Clean promo tables before and after (freshStore doesn't truncate them).
	cleanPromos := func() {
		_, _ = s.pool.Exec(ctx, "TRUNCATE promo_redemptions, promo_codes CASCADE")
	}
	cleanPromos()
	t.Cleanup(cleanPromos)

	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)

	if err := s.CreatePromo(ctx, "REDDIT5", 5_000_000, "reddit", 2, nil); err != nil {
		t.Fatalf("CreatePromo: %v", err)
	}
	// duplicate code rejected
	if err := s.CreatePromo(ctx, "REDDIT5", 1, "x", 1, nil); !errors.Is(err, ErrPromoCodeExists) {
		t.Fatalf("dup code: want ErrPromoCodeExists, got %v", err)
	}
	// redeem credits exact amount
	got, err := s.RedeemPromo(ctx, a1, "REDDIT5")
	if err != nil || got != 5_000_000 {
		t.Fatalf("redeem a1: got=%d err=%v", got, err)
	}
	// verify referral_source was set by SetReferralIfEmpty
	var ref string
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(referral_source,'') FROM accounts WHERE id=$1`, a1).Scan(&ref); err != nil {
		t.Fatalf("read referral: %v", err)
	}
	if ref != "reddit" {
		t.Fatalf("a1 referral_source = %q, want reddit (SetReferralIfEmpty not applied)", ref)
	}
	// same account can't reuse
	if _, err := s.RedeemPromo(ctx, a1, "REDDIT5"); !errors.Is(err, ErrPromoAlreadyUsed) {
		t.Fatalf("a1 reuse: want ErrPromoAlreadyUsed, got %v", err)
	}
	// second account consumes the last use
	if _, err := s.RedeemPromo(ctx, a2, "REDDIT5"); err != nil {
		t.Fatalf("redeem a2: %v", err)
	}
	// max_uses=2 now exhausted (a fresh third account)
	a3 := seedAccount(t, s)
	if _, err := s.RedeemPromo(ctx, a3, "REDDIT5"); !errors.Is(err, ErrPromoExhausted) {
		t.Fatalf("exhausted: want ErrPromoExhausted, got %v", err)
	}
	// unknown / expired → NotFound
	if _, err := s.RedeemPromo(ctx, a3, "NOPE"); !errors.Is(err, ErrPromoNotFound) {
		t.Fatalf("unknown: want ErrPromoNotFound, got %v", err)
	}
	past := time.Now().Add(-time.Hour)
	if err := s.CreatePromo(ctx, "OLD", 1_000_000, "x", 1, &past); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemPromo(ctx, a3, "OLD"); !errors.Is(err, ErrPromoNotFound) {
		t.Fatalf("expired: want ErrPromoNotFound, got %v", err)
	}
	// ListPromos usage count
	list, err := s.ListPromos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Code == "REDDIT5" && p.Used != 2 {
			t.Fatalf("REDDIT5 used = %d, want 2", p.Used)
		}
	}
}

func TestPromoDisableAndDelete(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	cleanPromos := func() { _, _ = s.pool.Exec(ctx, "TRUNCATE promo_redemptions, promo_codes CASCADE") }
	cleanPromos()
	t.Cleanup(cleanPromos)

	// --- disable ---
	if err := s.CreatePromo(ctx, "DIS5", 5_000_000, "web", 5, nil); err != nil {
		t.Fatalf("CreatePromo DIS5: %v", err)
	}
	if err := s.DisablePromo(ctx, "DIS5"); err != nil {
		t.Fatalf("DisablePromo: %v", err)
	}
	// a disabled code can no longer be redeemed → reads as not-found
	a1 := seedAccount(t, s)
	if _, err := s.RedeemPromo(ctx, a1, "DIS5"); !errors.Is(err, ErrPromoNotFound) {
		t.Fatalf("redeem disabled: want ErrPromoNotFound, got %v", err)
	}
	// disable is idempotent
	if err := s.DisablePromo(ctx, "DIS5"); err != nil {
		t.Fatalf("DisablePromo (idempotent): %v", err)
	}
	// unknown code → not found
	if err := s.DisablePromo(ctx, "NOPE"); !errors.Is(err, ErrPromoNotFound) {
		t.Fatalf("disable unknown: want ErrPromoNotFound, got %v", err)
	}
	// list reflects disabled state
	list, err := s.ListPromos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var sawDisabled bool
	for _, p := range list {
		if p.Code == "DIS5" {
			sawDisabled = p.Disabled
		}
	}
	if !sawDisabled {
		t.Fatalf("DIS5 should be Disabled in ListPromos")
	}

	// --- delete (unused) ---
	if err := s.CreatePromo(ctx, "DEL5", 5_000_000, "web", 5, nil); err != nil {
		t.Fatalf("CreatePromo DEL5: %v", err)
	}
	if err := s.DeletePromo(ctx, "DEL5"); err != nil {
		t.Fatalf("DeletePromo DEL5: %v", err)
	}
	list, err = s.ListPromos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Code == "DEL5" {
			t.Fatalf("DEL5 should be gone after delete")
		}
	}

	// --- delete (used) is refused, code preserved ---
	if err := s.CreatePromo(ctx, "USED5", 5_000_000, "web", 3, nil); err != nil {
		t.Fatalf("CreatePromo USED5: %v", err)
	}
	a2 := seedAccount(t, s)
	if _, err := s.RedeemPromo(ctx, a2, "USED5"); err != nil {
		t.Fatalf("redeem USED5: %v", err)
	}
	if err := s.DeletePromo(ctx, "USED5"); !errors.Is(err, ErrPromoHasRedemptions) {
		t.Fatalf("delete used: want ErrPromoHasRedemptions, got %v", err)
	}
	// still present
	if ok, err := s.q.PromoExists(ctx, "USED5"); err != nil || !ok {
		t.Fatalf("USED5 should still exist after refused delete (ok=%v err=%v)", ok, err)
	}
	// delete unknown → not found
	if err := s.DeletePromo(ctx, "NOPE"); !errors.Is(err, ErrPromoNotFound) {
		t.Fatalf("delete unknown: want ErrPromoNotFound, got %v", err)
	}
}
