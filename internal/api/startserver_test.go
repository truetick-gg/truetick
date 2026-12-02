package api

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// refuseOnce makes the fake router refuse serverID's FIRST StartAsync call
// with err, then succeed on every call after — simulating a real admission
// refusal (task 13: lifecycle.ErrNodeAtCapacity) followed by a successful
// retry once the reactive migration has run.
func refuseOnce(t *testing.T, s *Service, serverID string, err error) {
	t.Helper()
	fr := routerOf(t, s)
	if fr.startErrOnceByID == nil {
		fr.startErrOnceByID = map[string]error{}
	}
	fr.startErrOnceByID[serverID] = err
}

// seedWorld adds server id to s's fake cache as a hibernated, never-started
// server on na-1/acc-1 (mirroring newTestService's s1 fixture) whose live
// data dir measures sizeMB — at or above
// reactiveMigrationSizeThresholdMB, this is real world data, NOT eligible
// for task 13's synchronous zero-data migration.
func seedWorld(t *testing.T, s *Service, id string, sizeMB int64) {
	t.Helper()
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("seedWorld: s.cache is %T, not *fakeCache", s.cache)
	}
	fc.m[id] = store.Server{ID: id, State: "hibernated", AccountID: "acc-1", NodeID: "na-1", RamMB: 2048, Plan: "metered"}
	fr := routerOf(t, s)
	if fr.dirSizeMB == nil {
		fr.dirSizeMB = map[string]int64{}
	}
	fr.dirSizeMB[id] = sizeMB
}

// noTargets configures s so no node qualifies as a reactive-migration
// target (every migrateCapacityGate check refuses, by making the router
// unable to answer CapacityForNode at all — the same knob
// TestMigrateServerRefusesWhenTargetCapacityUnavailable uses), and wires a
// Mover that fails the test if it is ever invoked — proving a migration
// attempt never reaches the mover when no target qualifies.
func noTargets(t *testing.T, s *Service) {
	t.Helper()
	routerOf(t, s).capacityOK = false
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("no qualifying target: the mover must not be called")
		return nil
	}))
}

// Incident 2026-07-28: a server was created, never started, and its node
// filled up with other servers waking before its own first start ran. There
// is no world data to protect — the migration is instant, and the client
// must never see the refusal.
//
// Also pins WHERE it gets migrated to (review Important 1): newTestService's
// registry has na-3 cordoned (same region) and eu-2 active (cross-region) —
// only na-2 is a legal target. The fake router's CapacityForNode ignores its
// node-id argument and answers the same generous snapshot for every node, so
// this is the ONLY thing in this test suite that would notice
// pickReactiveMigrationTarget's region/state filter going missing (sorted
// candidate order would otherwise hand back "eu-2", silently crossing
// regions).
func TestStartMigratesNeverStartedServerOnCapacityRefusal(t *testing.T) {
	s := newTestService(t)
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	var moved bool
	var gotID, gotFrom, gotTo string
	s.SetMover(moverFunc(func(_ context.Context, id, from, to string) error {
		moved = true
		gotID, gotFrom, gotTo = id, from, to
		return nil
	}))
	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start must succeed after the migration retry: %v", err)
	}
	if !moved {
		t.Fatal("a never-started server must be migrated instead of refused")
	}
	if gotID != "s1" || gotFrom != "na-1" || gotTo != "na-2" {
		t.Fatalf("want migrate s1 na-1 -> na-2 (the only same-region, active, non-current node), got %s %s -> %s", gotID, gotFrom, gotTo)
	}
}

// A server that has EVER completed a start (LastActiveAt set) is excluded
// categorically from the reactive rescue, even though its data dir measures
// small right now (review Important 2) — LastActiveAt is the one signal here
// that is unambiguous; a small measured size alone is not (it can also mean
// "world was just reset", not "never ran").
func TestStartDoesNotMigrateAlreadyStartedServer(t *testing.T) {
	s := newTestService(t)
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("s.cache is %T, not *fakeCache", s.cache)
	}
	srv := fc.m["s1"]
	last := time.Now().Add(-time.Hour)
	srv.LastActiveAt = &last
	fc.m["s1"] = srv

	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("a server that has ever started must not be migrated synchronously")
		return nil
	}))
	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err == nil {
		t.Fatal("want an honest capacity refusal")
	}
}

// DirSizeMB reporting exists=false (no live data dir measured at all) must
// NOT be read as "confirmed empty, go ahead" (review minor 4): a real
// CreateServer always creates the data dir synchronously, so a genuine
// exists=false for a server that's in the cache means something is actually
// wrong (routing gap, node down, ...), not a safe zero — and a Move attempt
// against a directory that isn't there can't complete anyway. The rescue
// must decline rather than spend its one retry on a move that cannot land.
func TestStartFallsBackToRefusalWhenSizeUnmeasured(t *testing.T) {
	s := newTestService(t)
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("s.cache is %T, not *fakeCache", s.cache)
	}
	// s3 mirrors s1's fixture but is deliberately NOT seeded into
	// fr.dirSizeMB, so DirSizeMB reports (0, false, nil) — "not measured".
	fc.m["s3"] = store.Server{ID: "s3", State: "hibernated", AccountID: "acc-1", NodeID: "na-1", RamMB: 2048, Plan: "metered"}

	refuseOnce(t, s, "s3", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("a server with no live size measurement must not be migrated synchronously")
		return nil
	}))
	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s3"}); err == nil {
		t.Fatal("want an honest capacity refusal")
	}
}

// A server with a real world stays an honest refusal: dragging gigabytes
// while the player sits in "connecting" is not an improvement.
func TestStartDoesNotMigrateServerWithWorldData(t *testing.T) {
	s := newTestService(t)
	seedWorld(t, s, "s2", 4096 /* MB */)
	refuseOnce(t, s, "s2", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("a server with world data must not be migrated synchronously")
		return nil
	}))
	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s2"}); err == nil {
		t.Fatal("want an honest capacity refusal")
	}
}

// No free target → the same honest refusal, not endless retries.
func TestStartFallsBackToRefusalWhenNoTarget(t *testing.T) {
	s := newTestService(t)
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	noTargets(t, s)
	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err == nil {
		t.Fatal("want the capacity refusal to surface unchanged")
	}
}

// A real pipeline failure inside the rescue (the mover itself erroring) must
// fall back to the ORIGINAL capacity refusal (ResourceExhausted), never
// surface as a different, less honest error — task-13-brief resolution #3.
func TestStartFallsBackToOriginalRefusalWhenMoveFails(t *testing.T) {
	s := newTestService(t)
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		return status.Error(codes.Unknown, "disk full on target node")
	}))
	_, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want the original capacity refusal (ResourceExhausted), got %v", err)
	}
}

// The retried start failing again (a NEW admission gate on the target node,
// or any other transient failure) must also fall back to the ORIGINAL
// capacity refusal, not the new error — task-13-brief resolution #3's third
// named case ("повторный старт упал").
func TestStartFallsBackToOriginalRefusalWhenRetryStartFails(t *testing.T) {
	s := newTestService(t)
	fr := routerOf(t, s)
	fr.startErrOnceByID = map[string]error{"s1": lifecycle.ErrNodeAtCapacity}
	fr.startErr = lifecycle.ErrOverQuota // every call AFTER the one-shot refusal fails differently
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	_, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want the original capacity refusal (ResourceExhausted), got %v", err)
	}
}

// TestStartDoesNotReactivelyMigrateToAnIPLessNodeForAServerWithAliases is the
// final fix wave's IMPORTANT 2 on the reactive path — a LIVE regression this
// branch introduced, not a theoretical one.
//
// Task 2 made newMoveDNSRepointer FAIL the move when the target node has no
// public_ip and the server carries legacy aliases. That step runs AFTER the
// node flip, so the failure leaves an uncleaned source directory, a
// server.reactive_migrate_incomplete row telling the owner their address may
// be stale, node_moved_at unstamped, and Start still refusing. CreateServer
// writes a hostname_aliases entry for EVERY server, and na-1 is a real active
// production node with no public_ip — so a brand-new server on na-2 hitting a
// capacity refusal on its first Start (exactly what this rescue exists for)
// could pick na-1 and land in that state. Before this branch that move
// completed.
//
// The owner path already declined to offer such a node (moveTargetEligible);
// pickReactiveMigrationTarget passed nil and got every active same-region
// node. Path criterion: the server is never-started, small and unblocked, so
// it clears every OTHER reactive-rescue gate and reaches target selection —
// the mover fails the test if selection hands back the ineligible node.
func TestStartDoesNotReactivelyMigrateToAnIPLessNodeForAServerWithAliases(t *testing.T) {
	s := newTestService(t)
	setAliases(t, s, "s1", "s1.na1.example.com")
	setNodePublicIP(s, "na-2", "") // the only legal same-region target
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("a node that cannot carry this server's legacy aliases must never be picked: the DNS step runs after the flip and fails the move there")
		return nil
	}))

	_, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("code = %v, want the honest capacity refusal the rescue falls back to", status.Code(err))
	}
}

// Control: give that same node a public_ip and the aliases are carryable, so
// the reactive rescue runs exactly as it did before — proving the test above
// pins the public_ip predicate and not merely "aliases disable the rescue".
func TestStartReactivelyMigratesWithAliasesWhenTheTargetHasAnIP(t *testing.T) {
	s := newTestService(t)
	setAliases(t, s, "s1", "s1.na1.example.com")
	setNodePublicIP(s, "na-2", "203.0.113.7")
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	var gotTo string
	s.SetMover(moverFunc(func(_ context.Context, _, _, to string) error {
		gotTo = to
		return nil
	}))

	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("start must succeed after the migration retry: %v", err)
	}
	if gotTo != "na-2" {
		t.Fatalf("target = %q, want na-2 — a node with a public_ip can carry the aliases", gotTo)
	}
}
