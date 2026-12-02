package store

import (
	"context"
	"testing"
)

// A per-account server-cap override starts at 0 (no override — fall back to
// dataPlane.maxServersPerAccount) and reads back whatever ops sets it to.
func TestAccountMaxServersDefaultAndOverride(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	acc := seedAccount(t, s)
	def, err := s.AccountMaxServers(ctx, acc)
	if err != nil || def != 0 {
		t.Fatalf("default max_servers = %d (err %v), want 0", def, err)
	}

	if _, err := s.pool.Exec(ctx, "UPDATE accounts SET max_servers = $1 WHERE id = $2", 8, acc); err != nil {
		t.Fatalf("set override: %v", err)
	}
	got, err := s.AccountMaxServers(ctx, acc)
	if err != nil || got != 8 {
		t.Fatalf("after override: %d (err %v), want 8", got, err)
	}
}

// TestAccountMaxServersSet covers the writer this column had none of before
// the final review (final review #3, 2026-08-16): AccountMaxServers had a
// reader but the only way to set the override was a raw prod UPDATE, which
// hard rule 6 forbids. SetAccountMaxServers mirrors SetAccountMaxRam
// (TestAccountMaxRamDefaultAndSet) exactly.
func TestAccountMaxServersSet(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	acc := seedAccount(t, s)
	if err := s.SetAccountMaxServers(ctx, acc, 8); err != nil {
		t.Fatal(err)
	}
	got, err := s.AccountMaxServers(ctx, acc)
	if err != nil || got != 8 {
		t.Fatalf("after SetAccountMaxServers: %d (err %v), want 8", got, err)
	}

	// 0 clears the override back to "no override" (fall back to the config
	// default), same as AccountMaxServers's own default-state contract above.
	if err := s.SetAccountMaxServers(ctx, acc, 0); err != nil {
		t.Fatal(err)
	}
	got2, err := s.AccountMaxServers(ctx, acc)
	if err != nil || got2 != 0 {
		t.Fatalf("after clearing to 0: %d (err %v), want 0", got2, err)
	}
}
