package store

import (
	"context"
	"testing"
	"time"
)

// seedDiscordAccount cleans the discord link tables and returns an account id
// that satisfies the FK (the 'default' account seeded by migration 0002).
func seedDiscordAccount(t *testing.T, s *Store) string {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "TRUNCATE discord_links, discord_link_codes"); err != nil {
		t.Fatalf("truncate discord tables: %v", err)
	}
	return "default"
}

func TestDiscordLinkRedeemAndResolve(t *testing.T) {
	s := freshStore(t) // skips if TEST_DATABASE_URL unset
	ctx := context.Background()
	acc := seedDiscordAccount(t, s)

	if err := s.CreateDiscordLinkCode(ctx, "ABCD-2345", acc, time.Now().Add(10*time.Minute)); err != nil {
		t.Fatalf("create code: %v", err)
	}
	// wrong code -> ErrInvalidLinkCode
	if _, err := s.RedeemDiscordLinkCode(ctx, "user1", "WRONG-CODE"); err == nil {
		t.Fatal("want error for wrong code")
	}
	// correct code -> binds, returns account
	got, err := s.RedeemDiscordLinkCode(ctx, "user1", "ABCD-2345")
	if err != nil || got != acc {
		t.Fatalf("redeem: got %q err %v, want %q", got, err, acc)
	}
	// code is single-use
	if _, err := s.RedeemDiscordLinkCode(ctx, "user1", "ABCD-2345"); err == nil {
		t.Fatal("want error redeeming used code")
	}
	// resolve
	ra, err := s.ResolveDiscordAccount(ctx, "user1")
	if err != nil || ra != acc {
		t.Fatalf("resolve: got %q err %v, want %q", ra, err, acc)
	}
	// link status by account
	link, err := s.GetDiscordLinkByAccount(ctx, acc)
	if err != nil || link.DiscordUserID != "user1" || link.AccountID != acc {
		t.Fatalf("link by account: %+v err %v", link, err)
	}
	if link.CreatedAt.IsZero() {
		t.Fatal("link CreatedAt must be set")
	}
	// unlink
	n, err := s.DeleteDiscordLink(ctx, acc)
	if err != nil || n != 1 {
		t.Fatalf("unlink: n=%d err=%v", n, err)
	}
	if _, err := s.ResolveDiscordAccount(ctx, "user1"); err == nil {
		t.Fatal("want not-found after unlink")
	}
}

func TestDiscordLinkExpiredCode(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedDiscordAccount(t, s)
	if err := s.CreateDiscordLinkCode(ctx, "EXPR-2345", acc, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.RedeemDiscordLinkCode(ctx, "u2", "EXPR-2345"); err == nil {
		t.Fatal("want error for expired code")
	}
	// expired, never-redeemed codes are pruned without error
	if err := s.DeleteExpiredLinkCodes(ctx); err != nil {
		t.Fatalf("prune expired: %v", err)
	}
}
