package store

import (
	"context"
	"os"
	"testing"
)

// testStore opens the integration Postgres (skips without TEST_DATABASE_URL),
// mirroring the existing store integration tests.
func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping store integration test")
	}
	ctx := context.Background()
	if err := RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	st, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// mustAccount returns an account ID suitable for server-creation tests.
// Uses the pre-seeded 'default' account (migration 0002) so no user creation
// is required and tests stay isolated from the users table.
func mustAccount(t *testing.T, _ *Store) string {
	t.Helper()
	return "default"
}

func TestSeedNodeExistsAfterMigration(t *testing.T) {
	st := testStore(t)
	nodes, err := st.ListNodes(context.Background())
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	var found bool
	for _, n := range nodes {
		if n.ID == "na-1" && n.Region == "na" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected seeded node na-1/na, got %+v", nodes)
	}
}

func TestSetNodeStateFlipsState(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	// The seeded na-1 node starts as "active" (migration seed).
	node, err := st.GetNode(ctx, "na-1")
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if node.State != "active" {
		t.Fatalf("precondition: na-1 state = %q, want active", node.State)
	}

	// Flip to "down".
	if err := st.SetNodeState(ctx, "na-1", "down"); err != nil {
		t.Fatalf("SetNodeState down: %v", err)
	}
	node, err = st.GetNode(ctx, "na-1")
	if err != nil {
		t.Fatalf("GetNode after down: %v", err)
	}
	if node.State != "down" {
		t.Fatalf("expected state=down after SetNodeState, got %q", node.State)
	}

	// Flip back to "active".
	if err := st.SetNodeState(ctx, "na-1", "active"); err != nil {
		t.Fatalf("SetNodeState active: %v", err)
	}
	node, err = st.GetNode(ctx, "na-1")
	if err != nil {
		t.Fatalf("GetNode after restore: %v", err)
	}
	if node.State != "active" {
		t.Fatalf("expected state=active after restore, got %q", node.State)
	}
}

// Minor-4 (review fix): free_pool_cores is set out-of-band by an operator
// (raw SQL, migration 0038 comment — not through UpsertNode) so ListNodes and
// GetNode must both round-trip a fractional value through the scan path.
func TestFreePoolCoresRoundTripsThroughListAndGetNode(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	if _, err := st.pool.Exec(ctx, "UPDATE nodes SET free_pool_cores = 1.5 WHERE id = 'na-1'"); err != nil {
		t.Fatalf("seed free_pool_cores: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), "UPDATE nodes SET free_pool_cores = 0 WHERE id = 'na-1'")
	})

	node, err := st.GetNode(ctx, "na-1")
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if node.FreePoolCores != 1.5 {
		t.Fatalf("GetNode FreePoolCores = %v, want 1.5", node.FreePoolCores)
	}

	nodes, err := st.ListNodes(ctx)
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	var found bool
	for _, n := range nodes {
		if n.ID == "na-1" {
			found = true
			if n.FreePoolCores != 1.5 {
				t.Fatalf("ListNodes FreePoolCores = %v, want 1.5", n.FreePoolCores)
			}
		}
	}
	if !found {
		t.Fatal("na-1 not found in ListNodes")
	}
}

// free_existence_factor is set out-of-band by an operator (like
// free_pool_cores above); verify it round-trips through GetNode and ListNodes.
func TestFreeExistenceFactorRoundTripsThroughListAndGetNode(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if _, err := st.pool.Exec(ctx, "UPDATE nodes SET free_existence_factor = 3 WHERE id = 'na-1'"); err != nil {
		t.Fatalf("seed free_existence_factor: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), "UPDATE nodes SET free_existence_factor = 1 WHERE id = 'na-1'")
	})
	node, err := st.GetNode(ctx, "na-1")
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if node.FreeExistenceFactor != 3 {
		t.Fatalf("GetNode FreeExistenceFactor = %d, want 3", node.FreeExistenceFactor)
	}
	nodes, err := st.ListNodes(ctx)
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	for _, n := range nodes {
		if n.ID == "na-1" && n.FreeExistenceFactor != 3 {
			t.Fatalf("ListNodes FreeExistenceFactor = %d, want 3", n.FreeExistenceFactor)
		}
	}
}

func TestCreateServerPersistsNodeID(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	acc := mustAccount(t, st)
	s, err := st.CreateServer(ctx, Server{
		ID:        "srv-node-test",
		Hostname:  "srv-node-test.na.truetick.gg",
		Container: "mc_srv-node-test",
		Addr:      "127.0.0.1:30000",
		State:     "hibernated",
		AccountID: acc,
		NodeID:    "na-1",
		RamMB:     2048,
		Type:      "PAPER",
		Version:   "1.21",
	})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if s.NodeID != "na-1" {
		t.Fatalf("NodeID = %q, want na-1", s.NodeID)
	}
	t.Cleanup(func() { st.DeleteServer(ctx, "srv-node-test") }) //nolint:errcheck
}
