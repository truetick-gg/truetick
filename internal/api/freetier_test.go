package api

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newFreeTierSvc builds a service wired for the free-tier CreateServer gates:
// caller "a" has a verified email and the "na" region node carries a
// non-zero free_pool_cores budget (mirrors an operator who has opted the
// node into the free tier). fb/fa are returned so tests can flip verification
// / free-count knobs.
func newFreeTierSvc() (*Service, *fakeCache, *fakeBilling, *fakeAuth) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 2},
	})
	return svc, fc, fb, fa
}

func freeCreateReq(id string) *pb.CreateServerRequest {
	return &pb.CreateServerRequest{
		Id: id, Hostname: "h-" + id, Container: "mc_" + id,
		AccountId: "a", RamMb: 2048, Plan: "free",
	}
}

// Case 1: normalizePlan("free") accepts the value as-is.
func TestNormalizePlanAcceptsFree(t *testing.T) {
	got, err := normalizePlan("free")
	if err != nil || got != "free" {
		t.Fatalf("normalizePlan(free) = %q, %v; want free, nil", got, err)
	}
}

// Case 2: free + ram != 2048 -> InvalidArgument.
func TestCreateServerFreeRejectsWrongRAM(t *testing.T) {
	svc, _, _, _ := newFreeTierSvc()
	req := freeCreateReq("s1")
	req.RamMb = 4096
	_, err := svc.CreateServer(ownerCtx("a"), req)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if err.Error() != status.Error(codes.InvalidArgument, errFreeRAM).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeRAM)
	}
}

// Case 3: free + type outside {PAPER,PURPUR,VANILLA} -> InvalidArgument.
// FABRIC also fails the pre-existing modded-RAM floor (needs >=4096MB) at
// 2048MB, but the free-type gate runs first (before that floor check) so a
// free+mod-loader request gets the on-topic message, not a RAM-floor one.
func TestCreateServerFreeRejectsModLoaderType(t *testing.T) {
	svc, _, _, _ := newFreeTierSvc()
	req := freeCreateReq("s1")
	req.Type = "FABRIC"
	_, err := svc.CreateServer(ownerCtx("a"), req)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if err.Error() != status.Error(codes.InvalidArgument, errFreeType).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeType)
	}
}

// Case 4: free + modpack -> InvalidArgument (free-type message), regardless
// of which loader the pack would have resolved to.
func TestCreateServerFreeRejectsModpack(t *testing.T) {
	svc, _, _, _ := newFreeTierSvc()
	req := freeCreateReq("s1")
	req.ModpackPlatform = "modrinth"
	req.ModpackRef = "some-pack"
	req.ModpackVersion = "1.0.0"
	_, err := svc.CreateServer(ownerCtx("a"), req)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if err.Error() != status.Error(codes.InvalidArgument, errFreeType).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeType)
	}
}

// Case 5: free + unverified email -> FailedPrecondition.
func TestCreateServerFreeRequiresVerifiedEmail(t *testing.T) {
	svc, _, _, fa := newFreeTierSvc()
	fa.verified["a"] = false
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if err.Error() != status.Error(codes.FailedPrecondition, errFreeEmailUnverified).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeEmailUnverified)
	}
}

// Case 6: free + account already has a free server -> ResourceExhausted.
func TestCreateServerFreeOnePerAccount(t *testing.T) {
	svc, _, fb, _ := newFreeTierSvc()
	fb.freeCount = 1
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted", status.Code(err))
	}
	if err.Error() != status.Error(codes.ResourceExhausted, errFreeOneServer).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeOneServer)
	}
}

// Case 6b: an account that already owns a free server must hear that, not
// "the free pool is full — join the waitlist", when the pool is ALSO full.
// Placement (pickNodeForCreate) used to run before the one-per-account check,
// so such an owner was sent to a waitlist that could never help them
// (prod 2026-09-17: an owner of a free server stuck at "position 38").
func TestCreateServerFreeOnePerAccountWinsOverFullPool(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{freeCount: 1, freeByNode: map[string]int64{"na-1": 2}}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0}, // 2 slots, both taken
	})
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if err == nil || err.Error() != status.Error(codes.ResourceExhausted, errFreeOneServer).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeOneServer)
	}
}

// Case 7: free + region node has FreePoolCores == 0 -> FailedPrecondition.
func TestCreateServerFreeRegionPoolUnavailable(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 0},
	})
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if err.Error() != status.Error(codes.FailedPrecondition, errFreeRegionUnavailable).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeRegionUnavailable)
	}
}

// Case 7b: free + the region already has as many live free servers as the
// node's free_pool_cores budget allows -> ResourceExhausted (errFreePoolFull).
// This is the create-time mirror of GetFreeAvailability's slot math (Task
// B2): both call the same freeSlotsForNode helper, so availability and
// enforcement can never disagree (FreePoolCores=1.0 -> 2 slots, per the C1
// example in availability_test.go).
func TestCreateServerFreePoolFullByRegion(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{freeByNode: map[string]int64{"na-1": 2}}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0}, // freeSlotsForNode -> 2
	})
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted", status.Code(err))
	}
	if err.Error() != status.Error(codes.ResourceExhausted, errFreePoolFull).Error() {
		t.Fatalf("err = %v, want %q", err, errFreePoolFull)
	}
}

// Case 7c: same region/pool budget but only 1 of the 2 slots is taken -> must
// NOT trip errFreePoolFull; the create proceeds (and here succeeds, since
// nothing else in the fakes blocks it).
func TestCreateServerFreePoolNotFullProceeds(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{freeByNode: map[string]int64{"na-1": 1}}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0},
	})
	got, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if err != nil {
		if status.Code(err) == codes.ResourceExhausted && err.Error() == status.Error(codes.ResourceExhausted, errFreePoolFull).Error() {
			t.Fatalf("errFreePoolFull tripped at region count=1 < slots=2: %v", err)
		}
		t.Fatalf("CreateServer: %v", err)
	}
	if got.Plan != "free" {
		t.Fatalf("plan = %q, want free", got.Plan)
	}
}

// Scale-up spec §3.1: free_existence_factor multiplies the create-time
// existence cap. FreePoolCores=1.0 (2 wake slots) × factor 3 -> creates 1..6
// pass the pool gate, the 7th is refused with errFreePoolFull.
func TestFreeCreateExistenceCapHonorsExistenceFactor(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{freeByNode: map[string]int64{"na-1": 0}}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 3}, // freeExistenceCapForNode -> 2*3 = 6
	})

	for i := 0; i < 7; i++ {
		acct := fmt.Sprintf("a%d", i)
		fa.verified[acct] = true
		fb.freeByNode["na-1"] = int64(i) // i live free servers already on the node before this attempt
		req := freeCreateReq(fmt.Sprintf("s%d", i))
		req.AccountId = acct
		_, err := svc.CreateServer(ownerCtx(acct), req)
		if i < 6 {
			if err != nil {
				t.Fatalf("create #%d (used=%d, cap=6): unexpected err %v", i+1, i, err)
			}
		} else {
			if status.Code(err) != codes.ResourceExhausted || err.Error() != status.Error(codes.ResourceExhausted, errFreePoolFull).Error() {
				t.Fatalf("create #%d (used=%d, cap=6): err = %v, want errFreePoolFull", i+1, i, err)
			}
		}
	}
}

// Factor 0 (an unmigrated/zero value) is floored to 1 — the cap must NEVER be
// wider than wake slots by accident, and never zero (which would shut the
// region): behaves exactly like the pre-scale-up 1:1 model. With zero existing
// servers and a floored cap of 2, the create must succeed; a broken no-floor
// implementation (cap 0) would incorrectly reject it.
func TestFreeCreateExistenceFactorZeroBehavesAsOne(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{freeByNode: map[string]int64{"na-1": 0}}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 0}, // floored to 1 -> cap = 2
	})
	got, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if got.Plan != "free" {
		t.Fatalf("plan = %q, want free", got.Plan)
	}
}

// Case 8: SetServerPlan(plan="free") is rejected; free -> metered is allowed.
func TestSetServerPlanRejectsFreeTarget(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Plan: "free", State: "hibernated"},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("a")

	_, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "free"})
	if want := status.Error(codes.InvalidArgument, errFreeCannotSwitchTo).Error(); err == nil || err.Error() != want {
		t.Fatalf("switch to free: err = %v, want %q", err, want)
	}
	got, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "metered"})
	if err != nil {
		t.Fatalf("free -> metered: %v", err)
	}
	if got.Plan != "metered" {
		t.Fatalf("plan = %q, want metered", got.Plan)
	}
}

// Case 9: happy path — free create succeeds, persists plan=free, and the
// disk quota override lands at 5120MB (applied through the same
// SetServerDiskQuota path AdminSetServerDiskQuota uses).
func TestCreateServerFreeHappyPath(t *testing.T) {
	svc, fc, _, _ := newFreeTierSvc()
	got, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if got.Plan != "free" {
		t.Fatalf("plan = %q, want free", got.Plan)
	}
	stored := fc.m["s1"]
	if stored.Plan != "free" {
		t.Fatalf("stored plan = %q, want free", stored.Plan)
	}
	if stored.DiskQuotaMB != freeDiskQuotaMB {
		t.Fatalf("stored disk quota = %d, want %d", stored.DiskQuotaMB, freeDiskQuotaMB)
	}
	if got.DiskQuotaOverrideMb != freeDiskQuotaMB {
		t.Fatalf("DiskQuotaOverrideMb = %d, want %d", got.DiskQuotaOverrideMb, freeDiskQuotaMB)
	}
}

// I2 (review fix): a SetServerDiskQuota failure after the insert must roll
// back the orphan record, mirroring the provision-failure rollback path
// (TestCreateServerRollsBackOnProvisionFailure) — otherwise a free server
// lands in the store with no disk quota applied and no way for the caller to
// retry (the id is already taken).
func TestCreateServerFreeRollsBackOnDiskQuotaFailure(t *testing.T) {
	svc, fc, _, _ := newFreeTierSvc()
	fc.diskQuotaErr = errors.New("disk quota backend down")
	if _, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1")); status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("record not rolled back after disk-quota failure")
	}
}

// A metered create must not trip any of the free-tier gates (regression
// guard: node has FreePoolCores==0, account email unverified, RAM != 2048 —
// none of that should matter for a non-free plan).
func TestCreateServerMeteredUnaffectedByFreeGates(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{}
	fa := &fakeAuth{users: map[string]store.User{}} // unverified
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 0},
	})
	got, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", AccountId: "a", RamMb: 4096,
	})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if got.Plan != "metered" {
		t.Fatalf("plan = %q, want metered", got.Plan)
	}
}

// Spec §2.3: a free create skips the node with an exhausted per-node
// existence cap and lands on the next node in ID order. na-1: pool=1.0,
// factor=1 -> cap 2, used 2 (full). na-2: pool=1.0, factor=1 -> cap 2,
// used 0. The created server's NodeID must be "na-2".
func TestFreeCreatePicksNodeWithOpenExistenceSlot(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{freeByNode: map[string]int64{"na-1": 2, "na-2": 0}}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 1},
		{ID: "na-2", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 1},
	})
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	stored, ok := fc.m["s1"]
	if !ok {
		t.Fatal("server not in cache")
	}
	if stored.NodeID != "na-2" {
		t.Fatalf("NodeID = %q, want na-2", stored.NodeID)
	}
}

// Both free nodes full -> errFreePoolFull (waitlist path, message unchanged).
func TestFreeCreateAllNodesFullIsPoolFull(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{freeByNode: map[string]int64{"na-1": 2, "na-2": 2}}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 1},
		{ID: "na-2", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 1},
	})
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted", status.Code(err))
	}
	if err.Error() != status.Error(codes.ResourceExhausted, errFreePoolFull).Error() {
		t.Fatalf("err = %v, want %q", err, errFreePoolFull)
	}
}

// Region has nodes but none with FreePoolCores>0 -> errFreeRegionUnavailable.
func TestFreeCreateNoFreeNodesIsRegionUnavailable(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{}
	fa := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{"a": true}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 0},
		{ID: "na-2", Region: "na", State: "active", FreePoolCores: 0},
	})
	_, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1"))
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if err.Error() != status.Error(codes.FailedPrecondition, errFreeRegionUnavailable).Error() {
		t.Fatalf("err = %v, want %q", err, errFreeRegionUnavailable)
	}
}

// Spec §2.3: paid create picks the node with the smallest provisioned RAM
// sum (na-1: 8192, na-2: 2048 -> "na-2"); tie -> first in ID order.
func TestPaidCreatePicksLeastProvisionedNode(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{ramByNode: map[string]int64{"na-1": 8192, "na-2": 2048}}
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "na-2", Region: "na", State: "active"},
	})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Name: "test", Region: "na", RamMb: 4096, AccountId: "a",
	})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	stored, ok := fc.m["s1"]
	if !ok {
		t.Fatal("server not in cache")
	}
	if stored.NodeID != "na-2" {
		t.Fatalf("NodeID = %q, want na-2", stored.NodeID)
	}
}

// Hostname derives from the SELECTED node's PublicHost (na-2 has
// public_host "na2.example.gg" -> hostname "<slug>.na2.example.gg").
func TestCreateHostnameUsesSelectedNode(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fb := &fakeBilling{ramByNode: map[string]int64{"na-1": 8192, "na-2": 2048}}
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active", PublicHost: "na1.example.gg"},
		{ID: "na-2", Region: "na", State: "active", PublicHost: "na2.example.gg"},
	})
	resp, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Name: "myserver", Region: "na", RamMb: 4096, AccountId: "a",
	})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if resp.Hostname != "myserver.na2.example.gg" {
		t.Fatalf("hostname = %q, want myserver.na2.example.gg", resp.Hostname)
	}
}
