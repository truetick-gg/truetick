package store

import (
	"context"
	"testing"
)

func TestFreeAwakeCounterAccumulatesPerMonth(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)

	if n, err := s.FreeAwakeSeconds(ctx, acc, "2026-07"); err != nil || n != 0 {
		t.Fatalf("empty month: n=%d err=%v", n, err)
	}
	total, err := s.IncrFreeAwakeAndGet(ctx, acc, "2026-07", 60)
	if err != nil || total != 60 {
		t.Fatalf("first incr: total=%d err=%v", total, err)
	}
	total, err = s.IncrFreeAwakeAndGet(ctx, acc, "2026-07", 90)
	if err != nil || total != 150 {
		t.Fatalf("second incr: total=%d err=%v", total, err)
	}
	// Новый месяц = чистый счётчик; старый не тронут.
	total, err = s.IncrFreeAwakeAndGet(ctx, acc, "2026-08", 10)
	if err != nil || total != 10 {
		t.Fatalf("new month: total=%d err=%v", total, err)
	}
	if n, _ := s.FreeAwakeSeconds(ctx, acc, "2026-07"); n != 150 {
		t.Fatalf("old month clobbered: %d", n)
	}
}

func TestCountServersByAccountAndPlan(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	if n, err := s.CountServersByAccountAndPlan(ctx, acc, "free"); err != nil || n != 0 {
		t.Fatalf("empty: n=%d err=%v", n, err)
	}
	// Raw seed INSERT: servers has several NOT NULL columns without defaults
	// (hostname UNIQUE, container, addr, node_id FK -> nodes) — see 0001/0022.
	// node_id='na-1' is the migration-seeded default node (0022_nodes.sql).
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO servers (id, hostname, container, addr, node_id, account_id, ram_mb, state, plan) VALUES
		 ('fs1', 'fs1.test', 'mc_fs1', '127.0.0.1:25601', 'na-1', $1, 2048, 'hibernated', 'free'),
		 ('ms1', 'ms1.test', 'mc_ms1', '127.0.0.1:25602', 'na-1', $1, 4096, 'hibernated', 'metered')`, acc); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if n, _ := s.CountServersByAccountAndPlan(ctx, acc, "free"); n != 1 {
		t.Fatalf("free count = %d, want 1", n)
	}
	if n, _ := s.CountServersByAccountAndPlan(ctx, acc, "metered"); n != 1 {
		t.Fatalf("metered count = %d, want 1", n)
	}
}

// TestCountFreeServersByRegion: region lives on the node row, not the server
// row (0022_nodes.sql) — this proves the store wrapper joins through node_id
// correctly and only counts plan='free' rows in the requested region.
//
// Servers each belong to a DIFFERENT account: migration 0038's
// servers_one_free_per_account partial unique index allows at most one
// plan='free' server per account_id, so two free servers on the same account
// (as an earlier version of this test seeded) would violate that constraint
// against real Postgres. One free server per account is also the real
// product rule (see TestServersOneFreePerAccountIndexEnforced).
func TestCountFreeServersByRegion(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	accA := seedAccount(t, s) // free server on na-1
	accB := seedAccount(t, s) // free server on eu-1
	accC := seedAccount(t, s) // free server on eu-1 (different account, same region)

	if n, err := s.CountFreeServersByRegion(ctx, "na"); err != nil || n != 0 {
		t.Fatalf("empty: n=%d err=%v", n, err)
	}
	// na-1 is the migration-seeded node (0022_nodes.sql), region 'na'. Seed a
	// second node in 'eu' to prove the join filters by region, not just plan.
	// freshStore's reset TRUNCATEs servers/accounts/etc but not nodes (na-1 is
	// a permanent migration-seeded row), so this test-local node must clean
	// itself up or a second run in the same DB hits nodes_pkey.
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO nodes (id, region, label, kind) VALUES ('eu-1', 'eu', 'EU test', 'local')`); err != nil {
		t.Fatalf("seed eu node: %v", err)
	}
	// Runs before freshStore's own t.Cleanup (LIFO), i.e. before servers gets
	// TRUNCATEd, so drop the referencing rows first or the node_id FK blocks
	// the node delete.
	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = s.pool.Exec(cctx, "DELETE FROM servers WHERE node_id = 'eu-1'")
		_, _ = s.pool.Exec(cctx, "DELETE FROM nodes WHERE id = 'eu-1'")
	})
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO servers (id, hostname, container, addr, node_id, account_id, ram_mb, state, plan) VALUES
		 ('fs1', 'fs1.test', 'mc_fs1', '127.0.0.1:25601', 'na-1', $1, 2048, 'hibernated', 'free'),
		 ('ms1', 'ms1.test', 'mc_ms1', '127.0.0.1:25602', 'na-1', $1, 4096, 'hibernated', 'metered'),
		 ('fs2', 'fs2.test', 'mc_fs2', '127.0.0.1:25603', 'eu-1', $2, 2048, 'hibernated', 'free'),
		 ('fs3', 'fs3.test', 'mc_fs3', '127.0.0.1:25604', 'eu-1', $3, 2048, 'hibernated', 'free')`,
		accA, accB, accC); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if n, err := s.CountFreeServersByRegion(ctx, "na"); err != nil || n != 1 {
		t.Fatalf("na free count = %d, err=%v, want 1", n, err)
	}
	if n, err := s.CountFreeServersByRegion(ctx, "eu"); err != nil || n != 2 {
		t.Fatalf("eu free count = %d, err=%v, want 2", n, err)
	}
	if n, err := s.CountFreeServersByRegion(ctx, "apac"); err != nil || n != 0 {
		t.Fatalf("apac free count = %d, err=%v, want 0 (no such region)", n, err)
	}
}

// TestPerNodeCountAndRamSum: multi-node region spec §2.2/§2.3 — per-node
// counters. Two servers on na-1 (one free, one paid 4096MB) and one free
// server on eu-1: CountFreeServersByNode(na-1)=1, (eu-1)=1;
// SumRamMBByNode(na-1)=2048+4096, (eu-1)=2048; unknown node -> 0 for both.
func TestPerNodeCountAndRamSum(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	accA := seedAccount(t, s) // free + metered on na-1 (same account: only plan='free' is one-per-account)
	accB := seedAccount(t, s) // free on eu-1

	if n, err := s.CountFreeServersByNode(ctx, "na-1"); err != nil || n != 0 {
		t.Fatalf("empty na-1: n=%d err=%v", n, err)
	}
	if n, err := s.SumRamMBByNode(ctx, "na-1"); err != nil || n != 0 {
		t.Fatalf("empty na-1 ram: n=%d err=%v", n, err)
	}

	// na-1 is the migration-seeded node (0022_nodes.sql). Seed a second node
	// in eu to prove per-node scoping, not just per-region.
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO nodes (id, region, label, kind) VALUES ('eu-1', 'eu', 'EU test', 'local')`); err != nil {
		t.Fatalf("seed eu node: %v", err)
	}
	// Runs before freshStore's own t.Cleanup (LIFO), i.e. before servers gets
	// TRUNCATEd, so drop the referencing rows first or the node_id FK blocks
	// the node delete.
	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = s.pool.Exec(cctx, "DELETE FROM servers WHERE node_id = 'eu-1'")
		_, _ = s.pool.Exec(cctx, "DELETE FROM nodes WHERE id = 'eu-1'")
	})
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO servers (id, hostname, container, addr, node_id, account_id, ram_mb, state, plan) VALUES
		 ('fs1', 'fs1.test', 'mc_fs1', '127.0.0.1:25601', 'na-1', $1, 2048, 'hibernated', 'free'),
		 ('ms1', 'ms1.test', 'mc_ms1', '127.0.0.1:25602', 'na-1', $1, 4096, 'hibernated', 'metered'),
		 ('fs2', 'fs2.test', 'mc_fs2', '127.0.0.1:25603', 'eu-1', $2, 2048, 'hibernated', 'free')`,
		accA, accB); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if n, err := s.CountFreeServersByNode(ctx, "na-1"); err != nil || n != 1 {
		t.Fatalf("na-1 free count = %d, err=%v, want 1", n, err)
	}
	if n, err := s.CountFreeServersByNode(ctx, "eu-1"); err != nil || n != 1 {
		t.Fatalf("eu-1 free count = %d, err=%v, want 1", n, err)
	}
	if n, err := s.CountFreeServersByNode(ctx, "no-such-node"); err != nil || n != 0 {
		t.Fatalf("unknown node free count = %d, err=%v, want 0", n, err)
	}

	if n, err := s.SumRamMBByNode(ctx, "na-1"); err != nil || n != 2048+4096 {
		t.Fatalf("na-1 ram sum = %d, err=%v, want %d", n, err, 2048+4096)
	}
	if n, err := s.SumRamMBByNode(ctx, "eu-1"); err != nil || n != 2048 {
		t.Fatalf("eu-1 ram sum = %d, err=%v, want 2048", n, err)
	}
	if n, err := s.SumRamMBByNode(ctx, "no-such-node"); err != nil || n != 0 {
		t.Fatalf("unknown node ram sum = %d, err=%v, want 0", n, err)
	}
}
