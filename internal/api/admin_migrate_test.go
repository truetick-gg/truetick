package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// newTestService builds a Service wired for MigrateServer tests: server "s1"
// lives hibernated on node "na-1" (region "na", account "acc-1", plan
// "metered", 2048 MB RAM). The node registry carries two active nodes in
// "na" (na-1, na-2), one cordoned na-node (na-3), and two active nodes in
// "eu" (eu-1, eu-2 — eu-1 added for pickMigrationTargetIn's cross-region
// test), so same-region/cross-region/inactive targets all resolve.
// The fake router's capacity snapshot is deliberately generous (16 GiB RAM,
// 8 cores, no free-pool reservation) so every existing happy-path test has
// plenty of headroom; tests exercising migrateCapacityGate itself
// (task-7 review IMPORTANT finding 4) tighten it via routerOf.
//
// The fake billing wallet is seeded positive (task 13's StartServer tests
// reuse this fixture and need to clear StartServer's balance gate to reach
// the router at all) — harmless for the pre-existing MigrateServer tests,
// none of which touch billing.
//
// s1's live dirSizeMB is seeded at 2 MB (task 13's happy-path reactive
// migration): production's CreateServer always creates the data dir
// synchronously (a few tiny seed/config files, internal/provision.Provision)
// before any bake or start, so a real never-started server's live measurement
// is a small REAL number, never "no data dir" (task-13 review minor 4 —
// exists=false is deliberately NOT eligible for the reactive rescue, so the
// happy-path fixture must report a genuine small size instead of relying on
// the fake's zero-value "not measured" default).
//
// adminCtx()/platformCtx() (admin_test.go) are the existing package helpers
// for an authenticated admin/non-admin caller — this helper only wires the
// Service+fixtures those calls act on. ownerCtx() (ownership_test.go) is a
// DIFFERENT shape — an asserted account with no acting user — and the
// platform gates refuse it outright regardless of role, so it is not a
// "non-admin" caller for MigrateServer/Admin* purposes here.
func newTestService(t *testing.T) *Service {
	t.Helper()
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin"}}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", State: "hibernated", AccountID: "acc-1", NodeID: "na-1", RamMB: 2048, Plan: "metered"},
	}}
	fr := &fakeRouter{
		capacityOK: true,
		capacitySnapshot: lifecycle.CapacitySnapshot{
			RAMUsableMB:   16384,
			RAMUsedMB:     0,
			CoresUsable:   8,
			PaidCoresUsed: 0,
			FreeCoresUsed: 0,
			FreePoolCores: 0,
			CpusPerServer: 1,
		},
		dirSizeMB: map[string]int64{"s1": 2},
	}
	members := membersMirroringRoles(fa)
	// mods is a non-nil, empty *fakeMods (task 7, ListServerMoveRegions): that
	// RPC's per-region verdict runs regionCapabilityRefusal for every OTHER
	// region, which calls serverUsesCurseForge, which fails CLOSED on a nil
	// mods store ("mod store not configured") — not the honest "no CF here"
	// this fixture's plain servers actually have. Before this RPC existed
	// nothing built through newTestService ever reached that call, so nil was
	// harmless; it no longer is. An empty mod list is the correct answer for
	// s1 (no ModpackPlatform, no mod rows) and matches newRegionTestService's
	// own default (regioncapability_test.go).
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "na-2", Region: "na", State: "active"},
		{ID: "na-3", Region: "na", State: "cordoned"},
		{ID: "eu-1", Region: "eu", State: "active"},
		{ID: "eu-2", Region: "eu", State: "active"},
	})
	svc.SetAuditStore(&fakeAuditStore{})
	// The managed-database store is one of the four hard move exclusions
	// (moveBlockers): production always wires it (main.go's "Ф4: always wire
	// the database store"), and the blocker check fails CLOSED without it, so
	// the fixture wires an empty one. Tests that need s1 to HAVE a database
	// seed it through dbStoreOf (moveblockers_test.go).
	svc.SetDatabaseStore(newFakeDatabaseStore())
	// ChangeServerRegion's cooldown stamp (task 8): wired by default like the
	// audit/database stores above so its happy-path test can assert on it via
	// regionMoveStoreOf without every other test needing to know it exists.
	svc.SetRegionMoveStore(&fakeRegionMoveStore{})
	return svc
}

// setState overwrites server id's State directly in the Service's underlying
// fakeCache (white-box — this file is `package api`).
func setState(t *testing.T, s *Service, id, state string) {
	t.Helper()
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("setState: s.cache is %T, not *fakeCache", s.cache)
	}
	srv, ok := fc.m[id]
	if !ok {
		t.Fatalf("setState: server %q not seeded", id)
	}
	srv.State = state
	fc.m[id] = srv
}

// setPlan overwrites server id's Plan directly in the Service's underlying
// fakeCache (mirrors setState) — used to exercise migrateCapacityGate's
// free-plan branch.
func setPlan(t *testing.T, s *Service, id, plan string) {
	t.Helper()
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("setPlan: s.cache is %T, not *fakeCache", s.cache)
	}
	srv, ok := fc.m[id]
	if !ok {
		t.Fatalf("setPlan: server %q not seeded", id)
	}
	srv.Plan = plan
	fc.m[id] = srv
}

// setServerForTest mutates server id's record in the Service's underlying
// fakeCache via fn — the general form of setState/setPlan for a test that
// needs to change a field neither of those two covers (task 7,
// ListServerMoveRegions: NetworkID, for the "cannot move at all" blocker
// test). White-box, like its siblings above — this file is `package api`.
func (s *Service) setServerForTest(t *testing.T, id string, fn func(*store.Server)) {
	t.Helper()
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("setServerForTest: s.cache is %T, not *fakeCache", s.cache)
	}
	srv, ok := fc.m[id]
	if !ok {
		t.Fatalf("setServerForTest: server %q not seeded", id)
	}
	fn(&srv)
	fc.m[id] = srv
}

// routerOf returns the *fakeRouter newTestService wired, for tests that need
// to tighten its capacity snapshot (white-box — this file is `package api`).
func routerOf(t *testing.T, s *Service) *fakeRouter {
	t.Helper()
	fr, ok := s.router.(*fakeRouter)
	if !ok {
		t.Fatalf("routerOf: s.router is %T, not *fakeRouter", s.router)
	}
	return fr
}

// auditOf returns the *fakeAuditStore newTestService wired, for tests that
// assert on the audit trail (white-box — this file is `package api`).
func auditOf(t *testing.T, s *Service) *fakeAuditStore {
	t.Helper()
	as, ok := s.auditStore.(*fakeAuditStore)
	if !ok {
		t.Fatalf("auditOf: s.auditStore is %T, not *fakeAuditStore", s.auditStore)
	}
	return as
}

// moverFunc is the test adapter for the Mover port (task-7-brief interfaces).
type moverFunc func(ctx context.Context, serverID, fromNode, toNode string) error

func (f moverFunc) Move(ctx context.Context, id, from, to string) error { return f(ctx, id, from, to) }

func TestMigrateServerRequiresAdmin(t *testing.T) {
	s := newTestService(t)
	_, err := s.MigrateServer(platformCtx("acc-1"), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin must be denied, got %v", err)
	}
}

// TestMigrateServerAllowsCrossRegion: the same-region refusal is gone
// (ADR-0079). An operator must be able to do by hand exactly what the owner
// does by button — a standing admin prohibition on a customer-facing action is
// how runbooks drift away from the product.
func TestMigrateServerAllowsCrossRegion(t *testing.T) {
	s := newTestService(t)
	var moved bool
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { moved = true; return nil }))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "eu-1"}); err != nil {
		t.Fatalf("cross-region migrate must be allowed: %v", err)
	}
	if !moved {
		t.Fatal("want the move to happen")
	}
}

// TestMigrateServerRefusesTargetThatCannotHostTheSpec: the admin path gets the
// SAME pre-flight as the owner path. Provision runs after the node flip, so a
// CurseForge server sent to a keyless node would land with no container — an
// operator's hand on the lever does not make that outcome acceptable.
func TestMigrateServerRefusesTargetThatCannotHostTheSpec(t *testing.T) {
	s := newTestService(t)
	s.setNodeCapabilityForTest(t, "eu-1", false)
	s.setServerForTest(t, "s1", func(srv *store.Server) {
		srv.ModpackPlatform = "CURSEFORGE"
		srv.ModpackRef = "pack"
		srv.ModpackVersion = "1"
	})
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("the target cannot host this server's spec — the mover must not be reached")
		return nil
	}))

	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "eu-1"})

	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
}

func TestMigrateServerRefusesRunningServer(t *testing.T) {
	s := newTestService(t)
	setState(t, s, "s1", "running")
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("a running server must be refused (live migration is out of scope), got %v", err)
	}
}

func TestMigrateServerRefusesUnknownTargetNode(t *testing.T) {
	s := newTestService(t)
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-nonexistent"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unknown target node must be NotFound, got %v", err)
	}
}

func TestMigrateServerRefusesInactiveTargetNode(t *testing.T) {
	s := newTestService(t)
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-3"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("a cordoned target node must be refused, got %v", err)
	}
}

func TestMigrateServerRefusesUnknownServer(t *testing.T) {
	s := newTestService(t)
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "no-such-server", TargetNode: "na-2"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unknown server must be NotFound, got %v", err)
	}
}

func TestMigrateServerRefusesSameNodeTarget(t *testing.T) {
	s := newTestService(t)
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-1"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("target == current node must be InvalidArgument, got %v", err)
	}
}

func TestMigrateServerCallsMover(t *testing.T) {
	var got [3]string
	s := newTestService(t)
	s.SetMover(moverFunc(func(_ context.Context, id, from, to string) error {
		got = [3]string{id, from, to}
		return nil
	}))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
		t.Fatal(err)
	}
	if got != [3]string{"s1", "na-1", "na-2"} {
		t.Fatalf("mover called with %v", got)
	}
}

// TestMigrateServerMapsMoverFailureToInternal proves a real pipeline failure
// is surfaced honestly (Internal, with the underlying text) rather than
// swallowed or reported as a fabricated success.
func TestMigrateServerMapsMoverFailureToInternal(t *testing.T) {
	s := newTestService(t)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		return status.Error(codes.Unknown, "disk full on target node")
	}))
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("mover failure must map to Internal, got %v", err)
	}
}

// TestMigrateServerUnconfiguredMoverFails proves a Service with no Mover
// wired (SetMover never called — the zero value) fails closed instead of
// silently no-oping or panicking.
func TestMigrateServerUnconfiguredMoverFails(t *testing.T) {
	s := newTestService(t)
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("unconfigured mover must fail Internal, got %v", err)
	}
}

// TestMigrateServerRefusesInsufficientTargetRAM is task-7 review IMPORTANT
// finding 4: a migrated server is hibernated (holds no reservation anywhere
// right now), but the target must still have room for it to wake there — an
// admin action must not be able to strand a server on a node it can never
// restart on.
func TestMigrateServerRefusesInsufficientTargetRAM(t *testing.T) {
	s := newTestService(t)
	fr := routerOf(t, s)
	fr.capacitySnapshot.RAMUsedMB = fr.capacitySnapshot.RAMUsableMB - 1024 // only 1024 MB free; s1 needs 2048
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("insufficient target RAM must be FailedPrecondition, got %v", err)
	}
}

// TestMigrateServerRefusesInsufficientTargetCPU proves the paid-budget cores
// check (Cores-Headroom-FreePoolCores, mirroring lifecycle.controller.admit's
// own paid ceiling) refuses a migration when the target's paid cores are
// nearly exhausted, even with plenty of free RAM.
func TestMigrateServerRefusesInsufficientTargetCPU(t *testing.T) {
	s := newTestService(t)
	fr := routerOf(t, s)
	// Paid ceiling = CoresUsable - FreePoolCores = 8 - 0 = 8; leave only 0.5 free.
	fr.capacitySnapshot.PaidCoresUsed = 7.5
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("insufficient target CPU budget must be FailedPrecondition, got %v", err)
	}
}

// TestMigrateServerFreePlanUsesFreePoolBudget proves a free-plan server is
// checked against FreePoolCores/FreeCoresUsed, NOT the paid budget — task-7
// review IMPORTANT finding 4's "для free-плана — свой пул": the free pool
// alone is exhausted here even though the paid budget has plenty of room,
// and the migration must still be refused.
func TestMigrateServerFreePlanUsesFreePoolBudget(t *testing.T) {
	s := newTestService(t)
	setPlan(t, s, "s1", "free")
	fr := routerOf(t, s)
	fr.capacitySnapshot.FreePoolCores = 1
	fr.capacitySnapshot.FreeCoresUsed = 1 // free pool fully used
	fr.capacitySnapshot.PaidCoresUsed = 0 // paid budget wide open
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("exhausted free pool must refuse a free-plan migration even with the paid budget free, got %v", err)
	}
}

// TestMigrateServerRefusesWhenTargetCapacityUnavailable proves a router that
// cannot answer CapacityForNode at all (ok=false) is treated as a refusal,
// not a silent pass-through.
func TestMigrateServerRefusesWhenTargetCapacityUnavailable(t *testing.T) {
	s := newTestService(t)
	routerOf(t, s).capacityOK = false
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unavailable target capacity must be FailedPrecondition, got %v", err)
	}
}

// TestMigrateServerRecordsAuditOnRefusal is task-7 review "мелочи": a
// refused migration of someone else's server must leave a trace in the
// per-server audit log — the exact place an operator checks first after a
// failed live smoke.
func TestMigrateServerRecordsAuditOnRefusal(t *testing.T) {
	s := newTestService(t)
	setState(t, s, "s1", "running")
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err == nil {
		t.Fatal("want error")
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != "admin.migrate_refused" || entries[0].ServerID != "s1" {
		t.Fatalf("want one admin.migrate_refused entry for s1, got %+v", entries)
	}
}

// TestMigrateServerRecordsAuditOnMoverFailure proves a genuine pipeline
// failure (not just a precondition refusal) also leaves an audit trace.
func TestMigrateServerRecordsAuditOnMoverFailure(t *testing.T) {
	s := newTestService(t)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		return errors.New("disk full")
	}))
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("want Internal, got %v", err)
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != "admin.migrate_failed" {
		t.Fatalf("want one admin.migrate_failed entry, got %+v", entries)
	}
}

// TestMigrateServerRecordsAuditOnSuccess closes the taxonomy: success already
// called recordAuditFor before this review round, but nothing asserted it.
func TestMigrateServerRecordsAuditOnSuccess(t *testing.T) {
	s := newTestService(t)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
		t.Fatal(err)
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != "admin.migrate" {
		t.Fatalf("want one admin.migrate entry, got %+v", entries)
	}
}

// setNodeCapacity gives ONE node its own capacity snapshot in the fake
// router, leaving every other node on the generous default. Until the
// whole-branch review, fakeRouter.CapacityForNode ignored its node-id
// argument entirely and answered the same snapshot for every node — so no
// capacity test in this package could have caught the gate reading the wrong
// node's snapshot.
func setNodeCapacity(t *testing.T, s *Service, nodeID string, snap lifecycle.CapacitySnapshot) {
	t.Helper()
	fr := routerOf(t, s)
	if fr.capacityByNode == nil {
		fr.capacityByNode = map[string]lifecycle.CapacitySnapshot{}
	}
	fr.capacityByNode[nodeID] = snap
}

// setNodeCapabilityForTest gives nodeID an explicit CurseForge capability
// (nodeCanHost, task 4) while leaving every other capacity number at the
// package's generous default (mirrors roomyNode/fullNode) — so a test
// exercising the capability pre-flight through MigrateServer isn't also at
// the mercy of the RAM/CPU gates.
func (s *Service) setNodeCapabilityForTest(t *testing.T, nodeID string, curseForgeEnabled bool) {
	t.Helper()
	fr := routerOf(t, s)
	if fr.capacityByNode == nil {
		fr.capacityByNode = map[string]lifecycle.CapacitySnapshot{}
	}
	snap := fr.capacitySnapshot
	snap.CurseForgeEnabled = curseForgeEnabled
	fr.capacityByNode[nodeID] = snap
}

// fullNode gives nodeID a capacity snapshot with zero free RAM, so
// migrateCapacityGate refuses ANY server on it — independent of that
// server's own RamMB — the same "node X has no room" fact ownerMoveTarget's
// own-node check and the rescue's candidate loop both read live from
// s.router.CapacityForNode. Reuses fakeRouter's per-node override
// (fr.capacityByNode) rather than a second capacity knob — the same fake
// every existing MigrateServer capacity test (setNodeCapacity) already
// exercises. No *testing.T: ownermove_test.go and later task fixtures call
// this from table-driven setup as well as from t.Run bodies, and a bad
// s.router type here is a fixture bug that should panic loudly, not a
// per-test assertion.
func fullNode(s *Service, nodeID string) {
	fr := s.router.(*fakeRouter)
	if fr.capacityByNode == nil {
		fr.capacityByNode = map[string]lifecycle.CapacitySnapshot{}
	}
	snap := fr.capacitySnapshot
	snap.RAMUsedMB = snap.RAMUsableMB // no free RAM at all
	fr.capacityByNode[nodeID] = snap
}

// roomyNode gives nodeID an explicit per-node capacity snapshot equal to
// newTestService's generous package default (16 GiB RAM, 8 cores, nothing
// used) rather than relying on fakeRouter.CapacityForNode's implicit
// fallback to that same default for any node with no override — so a test
// reads correctly regardless of what that default happens to be, and so
// roomyNode can also be used to CLEAR a node a prior fullNode call in the
// same test made full.
func roomyNode(s *Service, nodeID string) {
	fr := s.router.(*fakeRouter)
	if fr.capacityByNode == nil {
		fr.capacityByNode = map[string]lifecycle.CapacitySnapshot{}
	}
	fr.capacityByNode[nodeID] = fr.capacitySnapshot
}

// unreadableNode makes nodeID's capacity UNREADABLE — cluster.Router's
// CapacityForNode returns ok=false for a node that is not in its map at all,
// which in production is an agent box that has not (re)connected. This is a
// different fact from "the node is full" (fullNode above), and the whole of
// the final fix wave's CRITICAL 1a is that the rescue-move gate used to
// collapse the two.
func unreadableNode(s *Service, nodeID string) {
	fr := s.router.(*fakeRouter)
	if fr.capacityUnknownByNode == nil {
		fr.capacityUnknownByNode = map[string]bool{}
	}
	fr.capacityUnknownByNode[nodeID] = true
}

// silentNode makes nodeID answer with an ALL-ZERO capacity snapshot while
// still reporting ok=true — the shape a REGISTERED BUT UNREACHABLE agent box
// used to produce, and the half of the unreadable-node case unreadableNode
// above does NOT cover. nodereg keeps a node wired when it flips to "down"
// (internal/nodereg/registry.go), and cluster.remoteNode.CapacitySnapshot
// used to swallow a failed GetCapacity into the zero value, so the router
// answered ok=true with zeros rather than ok=false. The router now reports
// that read as ok=false (cluster.Router.CapacityForNode); this shape stays as
// a guard. Read literally it is "no RAM, no cores" — a full node — which is
// exactly the false claim the rescue gate must not make.
func silentNode(s *Service, nodeID string) {
	fr := s.router.(*fakeRouter)
	if fr.capacityByNode == nil {
		fr.capacityByNode = map[string]lifecycle.CapacitySnapshot{}
	}
	fr.capacityByNode[nodeID] = lifecycle.CapacitySnapshot{}
}

// setNodePublicIP rewrites nodeID's PublicIP in the Service's node registry
// (white-box — this file is `package api`), under s.nodeMu like every other
// nodeByID mutation in this package. Used by tests exercising
// ownerMoveTarget's "a node with no public_ip cannot carry this server's
// legacy hostname aliases" exclusion.
func setNodePublicIP(s *Service, nodeID, ip string) {
	s.nodeMu.Lock()
	n := s.nodeByID[nodeID]
	n.PublicIP = ip
	s.nodeByID[nodeID] = n
	s.nodeMu.Unlock()
}

// testServer returns a COPY of server id's current row out of the Service's
// underlying fakeCache (white-box, mirrors setState/setPlan's lookup).
// Because it is a copy, a caller is free to tweak fields (State, NetworkID,
// HostnameAliases, NodeMovedAt, ...) on the returned value — e.g. srv :=
// testServer(s, "s1"); srv.State = "running" — before passing it to a
// method that takes a store.Server by value, without that mutation leaking
// back into the fixture for later calls in the same test.
func testServer(s *Service, id string) store.Server {
	fc := s.cache.(*fakeCache)
	return fc.m[id]
}

// TestMigrateCapacityGateReadsTheTargetNode pins WHICH node's snapshot the
// gate consults: na-2 (the target) is out of RAM while na-1 (the source, and
// the default snapshot) has plenty. Reading the wrong node would strand the
// server on a node it can never wake on — the exact thing migrateCapacityGate
// exists to prevent.
func TestMigrateCapacityGateReadsTheTargetNode(t *testing.T) {
	s := newTestService(t)
	tight := routerOf(t, s).capacitySnapshot
	tight.RAMUsedMB = tight.RAMUsableMB - 1024 // s1 needs 2048 MB
	setNodeCapacity(t, s, "na-2", tight)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("the target node has no room — the mover must not be called")
		return nil
	}))
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition from the TARGET node's snapshot, got %v", err)
	}
}

// TestMigrateServerRefusesOnStaleNodeCapacityShape is the whole-branch
// review's IMPORTANT 7. PaidCoresUsed/FreeCoresUsed came off the wire in the
// 2026-07-24 split; an agent on an older build sends proto3 zeros for both
// while still reporting a real CoresUsed. Read verbatim, the paid budget then
// computes as the ENTIRE pool and the gate passes on a saturated node — a
// capacity check that degrades to fully permissive exactly when it is talking
// to a node it understands least.
func TestMigrateServerRefusesOnStaleNodeCapacityShape(t *testing.T) {
	s := newTestService(t)
	stale := routerOf(t, s).capacitySnapshot
	stale.CoresUsed = 7.5   // the node really is nearly full
	stale.PaidCoresUsed = 0 // proto3 zero from a pre-split agent
	stale.FreeCoresUsed = 0 // same
	setNodeCapacity(t, s, "na-2", stale)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("a saturated node reporting a stale capacity shape must not accept a migration")
		return nil
	}))
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
}

// Control: a node that is genuinely idle still reports the stale shape
// (CoresUsed == 0 too), and that is NOT stale — it is an empty node. It must
// still accept a migration.
func TestMigrateServerAcceptsIdleNodeWithZeroSplitCounters(t *testing.T) {
	s := newTestService(t)
	idle := routerOf(t, s).capacitySnapshot
	idle.CoresUsed, idle.PaidCoresUsed, idle.FreeCoresUsed = 0, 0, 0
	setNodeCapacity(t, s, "na-2", idle)
	moved := false
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { moved = true; return nil }))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
		t.Fatalf("an idle node must still accept a migration: %v", err)
	}
	if !moved {
		t.Fatal("want the move to happen")
	}
}

// setAliases rewrites server id's HostnameAliases in the Service's underlying
// fakeCache (mirrors setState/setPlan). Production writes one alias for EVERY
// server at CreateServer (service.go), so a fixture server without them is
// the unusual case, not the usual one.
func setAliases(t *testing.T, s *Service, id string, aliases ...string) {
	t.Helper()
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("setAliases: s.cache is %T, not *fakeCache", s.cache)
	}
	srv, ok := fc.m[id]
	if !ok {
		t.Fatalf("setAliases: server %q not seeded", id)
	}
	srv.HostnameAliases = aliases
	fc.m[id] = srv
}

// TestMigrateServerRefusesAnIPLessTargetForAServerWithAliases is the final fix
// wave's IMPORTANT 2 on the admin path. newMoveDNSRepointer FAILS the move
// when the target node has no public_ip and the server carries legacy
// aliases — and that step runs AFTER the node flip, so the failure is an
// *_incomplete: an uncleaned source directory, an audit row telling the owner
// their address may be stale, node_moved_at unstamped.
//
// na-1 is a real production node with no public_ip (it is the control box,
// covered by the apex wildcard), so this is the live shape, not a synthetic
// one. The owner path already declined to OFFER such a node
// (moveTargetEligible); MigrateServer validated existence, state and
// capacity and never public_ip, so an operator — or the live migration
// smoke — could still walk straight into it. (It validated the
// target's REGION too, until ADR-0079 replaced that check with the capability
// pre-flight it was standing in for: this comment outlived the gate by a
// branch.)
func TestMigrateServerRefusesAnIPLessTargetForAServerWithAliases(t *testing.T) {
	s := newTestService(t)
	setAliases(t, s, "s1", "s1.na1.example.com")
	setNodePublicIP(s, "na-2", "")
	// A real Mover is wired so the refusal is proven to come from the new
	// pre-flight gate and not from the s.mover == nil branch further down.
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("the move must be refused before the pipeline is ever reached")
		return nil
	}))

	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "s1.na1.example.com") {
		t.Fatalf("message = %q, want it to name the aliases that would be stranded", err.Error())
	}
	if !auditOf(t, s).hasAction("s1", auditActionMigrateRefused) {
		t.Fatal("every MigrateServer refusal reached after the server is loaded is recorded; this one was not")
	}
}

// Control: the same IP-less target is fine for a server with no aliases —
// exactly the asymmetry newMoveDNSRepointer itself encodes (the primary name
// falls back to the wildcard covering that node; an alias cannot, because its
// wildcard belongs to the node the server just left).
func TestMigrateServerAllowsAnIPLessTargetWithoutAliases(t *testing.T) {
	s := newTestService(t)
	setNodePublicIP(s, "na-2", "")
	var moved bool
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		moved = true
		return nil
	}))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
		t.Fatalf("MigrateServer: %v", err)
	}
	if !moved {
		t.Fatal("a server with no aliases must still be movable onto a wildcard-covered node")
	}
}

// The other half of the same control: a target that DOES have a public_ip
// carries the aliases fine, so the new gate must not refuse it.
func TestMigrateServerAllowsAnIPBearingTargetWithAliases(t *testing.T) {
	s := newTestService(t)
	setAliases(t, s, "s1", "s1.na1.example.com")
	setNodePublicIP(s, "na-2", "203.0.113.7")
	var moved bool
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		moved = true
		return nil
	}))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
		t.Fatalf("MigrateServer: %v", err)
	}
	if !moved {
		t.Fatal("a node with a public_ip can carry the aliases — the move must proceed")
	}
}

// TestPickMigrationTargetInLooksInTheNamedRegion proves the region is a
// PARAMETER, not always the server's own: ChangeServerRegion (ADR-0079) needs a
// target in the region the owner asked for, and the existing same-region
// callers must keep behaving exactly as before — hence one derivation with a
// region argument rather than a second copy of the candidate loop.
func TestPickMigrationTargetInLooksInTheNamedRegion(t *testing.T) {
	s := newTestService(t) // server "s1" on na-1; nodes na-1, na-2, eu-1 active
	srv, _ := s.cache.GetServer(context.Background(), "s1")

	if got := s.pickMigrationTargetIn(srv, "eu", nil); got != "eu-1" {
		t.Fatalf("target in eu = %q, want eu-1", got)
	}
	if got := s.pickMigrationTarget(srv, nil); got != "na-2" {
		t.Fatalf("same-region behaviour changed: got %q, want na-2", got)
	}
}
