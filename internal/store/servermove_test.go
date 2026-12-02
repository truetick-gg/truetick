package store

import (
	"context"
	"testing"
)

// TestMarkServerNodeMovedStampsTimestamp covers the rebalancer's move marker
// (migration 0060): a fresh server must have NULL node_moved_at — "never
// moved" is not "moved at epoch" — and MarkServerNodeMoved must stamp it to a
// real, non-nil timestamp that GetServer then reflects too (round-trips
// through the DB, not just the raw write return value).
func TestMarkServerNodeMovedStampsTimestamp(t *testing.T) {
	st := freshStore(t) // skips without TEST_DATABASE_URL
	ctx := context.Background()

	srv, err := st.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if srv.NodeMovedAt != nil {
		t.Fatal("fresh server must have NULL node_moved_at — 'never moved' is not 'moved at epoch'")
	}

	if err := st.MarkServerNodeMoved(ctx, "s1"); err != nil {
		t.Fatalf("MarkServerNodeMoved: %v", err)
	}

	got, err := st.GetServer(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if got.NodeMovedAt == nil {
		t.Fatal("node_moved_at must be set after a move")
	}
}

// TestMarkServerRegionChangedIsIndependentOfNodeMove covers migration 0077.
// The two stamps carry different policies (24h region cooldown vs. the 1h
// rescue-move cooldown, internal/api/ownermove.go), so a single write must
// never move both: sharing one column would let a region change lock out a
// rescue move for a day, and vice versa.
func TestMarkServerRegionChangedIsIndependentOfNodeMove(t *testing.T) {
	st := freshStore(t) // skips without TEST_DATABASE_URL
	ctx := context.Background()

	if _, err := st.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := st.MarkServerRegionChanged(ctx, "s1"); err != nil {
		t.Fatalf("MarkServerRegionChanged: %v", err)
	}
	got, err := st.GetServer(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if got.RegionChangedAt == nil {
		t.Fatal("region_changed_at must be set after a region change")
	}
	if got.NodeMovedAt != nil {
		t.Fatal("a region change must not stamp node_moved_at — the two cooldowns are separate policies")
	}
}
