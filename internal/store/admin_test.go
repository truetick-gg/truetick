package store

import (
	"context"
	"testing"
)

// Integration: needs TEST_DATABASE_URL (compose Postgres). Mirrors store_test.go skip pattern.
// Email is randomized: freshStore's reset does not truncate users/accounts.
func TestAdjustWalletWritesLedger(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	email := "adm-" + randID()[:12] + "@x.com"
	acc, _, _, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	bal, err := s.AdjustWallet(ctx, acc, 5_000_000, "admin:root@x.com: compensation")
	if err != nil || bal != 5_000_000 {
		t.Fatalf("credit: bal=%d err=%v", bal, err)
	}
	bal, err = s.AdjustWallet(ctx, acc, -2_000_000, "admin:root@x.com: correction")
	if err != nil || bal != 3_000_000 {
		t.Fatalf("debit: bal=%d err=%v", bal, err)
	}
	entries, err := s.ListLedger(ctx, acc, 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("ledger: %d %v", len(entries), err)
	}
	for _, e := range entries {
		if e.Kind != "admin_adjust" {
			t.Fatalf("kind = %q, want admin_adjust", e.Kind)
		}
	}
	if entries[0].AmountMicros != -2_000_000 || entries[1].AmountMicros != 5_000_000 {
		t.Fatalf("amounts: %d %d", entries[0].AmountMicros, entries[1].AmountMicros)
	}
	if entries[1].Note != "admin:root@x.com: compensation" {
		t.Fatalf("note = %q", entries[1].Note)
	}
}
