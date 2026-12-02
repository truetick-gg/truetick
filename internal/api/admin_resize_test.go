package api

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// resizeSvc builds a Service for AdminResizeServerRam tests. It mirrors
// opsSvc (admin role for adminAcct, plain "user" role for "acc-user") but
// additionally takes a CPUTiers table, since the capacity-refusal test cases
// need independent control over the RAM and CPU math.
func resizeSvc(fc *fakeCache, fr *fakeRouter, tiers lifecycle.CPUTiers, ao AdminOpsStore, ff ForensicsStore, as AuditStore) *Service {
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin", "acc-user": "user"}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{},
		nil, fa, members, 0, 0, 0, "", nil, nil, false, "", tiers, 0, fr)
	if ao != nil {
		svc.SetAdminOpsStore(ao)
	}
	if ff != nil {
		svc.SetForensicsStore(ff)
	}
	if as != nil {
		svc.SetAuditStore(as)
	}
	return svc
}

// baseResizeServer is the canonical fixture from the task brief: a running,
// metered-plan 4096MB server on node na-1.
func baseResizeServer() store.Server {
	return store.Server{ID: "s1", AccountID: "a1", RamMB: 4096, NodeID: "na-1", State: "running", Plan: "metered"}
}

// generousSnapshot is a CapacitySnapshot with effectively unlimited RAM/cores,
// for tests that don't care about the capacity-admission math.
func generousSnapshot() lifecycle.CapacitySnapshot {
	return lifecycle.CapacitySnapshot{RAMUsableMB: 1 << 20, RAMUsedMB: 0, CoresUsable: 1 << 20, CoresUsed: 0}
}

func TestAdminResizeServerRamRequiresAdmin(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := resizeSvc(fc, fr, nil, nil, nil, nil)

	_, err := svc.AdminResizeServerRam(platformCtx("acc-user"), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("RamMB mutated for a non-admin caller: %d", fc.m["s1"].RamMB)
	}
	if len(fr.restartCalls) != 0 {
		t.Errorf("Restart called for a non-admin caller: %v", fr.restartCalls)
	}
}

func TestAdminResizeServerRamBoundsRejected(t *testing.T) {
	cases := []int32{1024, 4095, 59392, 65536}
	for _, ramMb := range cases {
		fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
		fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
		svc := resizeSvc(fc, fr, nil, nil, nil, nil)

		_, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: ramMb})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("ram_mb=%d: code = %v, want InvalidArgument", ramMb, status.Code(err))
		}
		if fc.m["s1"].RamMB != 4096 {
			t.Errorf("ram_mb=%d: RamMB mutated despite out-of-bounds request: %d", ramMb, fc.m["s1"].RamMB)
		}
	}
}

func TestAdminResizeServerRamFreePlanRejected(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "free"
	srv.RamMB = 2048
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := resizeSvc(fc, fr, nil, nil, nil, nil)

	_, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 4096})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "free servers are fixed at 2048 MB") {
		t.Errorf("error = %q, want to mention the fixed free-tier size", err.Error())
	}
}

// TestAdminResizeServerRamCapacityRefusalRAM is the brief's numeric example:
// snapshot {RAMUsableMB: 8000, RAMUsedMB: 6000}, running server oldRam 4096,
// resize to 8192: free = 6000-4096... i.e. 8000-6000+4096=6096 < 8192 → refuse,
// and the refusal message must carry the actual free/need MB numbers (no
// blind "capacity error" — an operator must be able to act on the message).
func TestAdminResizeServerRamCapacityRefusalRAM(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{
		capacitySnapshot: lifecycle.CapacitySnapshot{RAMUsableMB: 8000, RAMUsedMB: 6000, CoresUsable: 1 << 20, CoresUsed: 0},
		capacityOK:       true,
	}
	svc := resizeSvc(fc, fr, nil, nil, nil, nil)

	_, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	for _, want := range []string{"6096", "8192"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q (honest numbers, not a blind refusal)", err.Error(), want)
		}
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("RamMB mutated despite RAM capacity refusal: %d", fc.m["s1"].RamMB)
	}
	if len(fr.restartCalls) != 0 {
		t.Errorf("Restart called despite RAM capacity refusal: %v", fr.restartCalls)
	}
}

// TestAdminResizeServerRamCapacityRefusalCPU builds the analog case for the
// CPU-tier check: RAM is generously free, but the tier table makes the CPU
// guarantee for 8192MB exceed what's free on the node's cores.
func TestAdminResizeServerRamCapacityRefusalCPU(t *testing.T) {
	tiers := lifecycle.CPUTiers{{RamMB: 4096, CPUs: 1.0}, {RamMB: 8192, CPUs: 4.0}}.Sorted()
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{
		capacitySnapshot: lifecycle.CapacitySnapshot{RAMUsableMB: 1 << 20, RAMUsedMB: 0, CoresUsable: 4, CoresUsed: 3.5, CpusPerServer: 1},
		capacityOK:       true,
	}
	svc := resizeSvc(fc, fr, tiers, nil, nil, nil)

	_, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("RamMB mutated despite CPU capacity refusal: %d", fc.m["s1"].RamMB)
	}
	if len(fr.restartCalls) != 0 {
		t.Errorf("Restart called despite CPU capacity refusal: %v", fr.restartCalls)
	}
}

// TestAdminResizeServerRamHappyRunning is the brief's core happy path: fits
// on the node → SetServerRam applied, exactly one Restart (the design's
// immediate-apply decision), an audit row attributed to the SERVER OWNER's
// account (not the admin's — this is the Task 3 review correction), a
// server_events row, and a best-effort owner notification.
func TestAdminResizeServerRamHappyRunning(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ao := &fakeAdminOpsStore{}
	ff := &fakeForensics{}
	as := &fakeAuditStore{}
	svc := resizeSvc(fc, fr, nil, ao, ff, as)

	got, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("AdminResizeServerRam: %v", err)
	}
	if got.RamMb != 8192 {
		t.Errorf("resp.RamMb = %d, want 8192", got.RamMb)
	}
	if fc.m["s1"].RamMB != 8192 {
		t.Errorf("cache RamMB = %d, want 8192", fc.m["s1"].RamMB)
	}
	if len(fr.restartCalls) != 1 || fr.restartCalls[0] != "s1" {
		t.Fatalf("restartCalls = %v, want exactly one call for s1", fr.restartCalls)
	}

	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1: %+v", len(as.inserted), as.inserted)
	}
	if a := as.inserted[0]; a.Action != "settings.resize" || a.Detail != "4096→8192 MB" || a.AccountID != "a1" {
		t.Errorf("audit row = %+v, want action=settings.resize detail=\"4096→8192 MB\" account=a1 (owner, not admin %q)", a, adminAcct)
	}

	if len(ff.recorded) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(ff.recorded), ff.recorded)
	}
	if e := ff.recorded[0]; e.Kind != "admin.resize" || e.ServerID != "s1" || e.AccountID != "a1" {
		t.Errorf("event = %+v, want kind=admin.resize server=s1 account=a1", e)
	}

	if len(ao.notifications) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(ao.notifications), ao.notifications)
	}
	if n := ao.notifications[0]; n.Kind != "ram_resized" || n.AccountID != "a1" || n.Payload["old"] != "4096" || n.Payload["new"] != "8192" {
		t.Errorf("notification = %+v, want kind=ram_resized account=a1 payload old=4096 new=8192", n)
	}
}

// TestAdminResizeServerRamHappyHibernatedNoRestart verifies a hibernated
// server is resized without ever touching router.Restart (nothing is running
// to restart), and that the capacity check treats its current reservation as
// zero (a hibernated server isn't holding any node resources right now).
func TestAdminResizeServerRamHappyHibernatedNoRestart(t *testing.T) {
	srv := baseResizeServer()
	srv.State = "hibernated"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ao := &fakeAdminOpsStore{}
	svc := resizeSvc(fc, fr, nil, ao, nil, nil)

	_, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("AdminResizeServerRam: %v", err)
	}
	if fc.m["s1"].RamMB != 8192 {
		t.Errorf("cache RamMB = %d, want 8192", fc.m["s1"].RamMB)
	}
	if len(fr.restartCalls) != 0 {
		t.Errorf("Restart called for a hibernated server: %v", fr.restartCalls)
	}
}

// TestAdminResizeServerRamRunningCreditsBack is the review Finding-1 fixture,
// updated for the final whole-branch review's Finding 2 (a "stopping" server
// is now refused outright before it ever reaches the capacity math — see
// TestAdminResizeServerRamMidTransitionRefused below — so this fixture now
// exercises the identical credit-back math on "running" instead, which stays
// in the reserved set and still reaches this code path). The node accounting
// behind CapacitySnapshot (registry.RunningAllocationForNode) counts every
// state EXCEPT hibernated/install_failed/start_failed as an active
// reservation — so a running server must get its current RAM credited back
// before the new size is checked. Fixture: usable=10000, used=6000 (includes
// this server's own 4096), target=6144.
//   - WITHOUT credit-back: free = 10000-6000 = 4000 < 6144 → would refuse.
//   - WITH credit-back:    free = 10000-6000+4096 = 8096 ≥ 6144 → fits.
//
// Also asserts Restart IS called exactly once — the immediate-apply design
// decision for a running server.
func TestAdminResizeServerRamRunningCreditsBack(t *testing.T) {
	srv := baseResizeServer()
	srv.State = "running"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{
		capacitySnapshot: lifecycle.CapacitySnapshot{RAMUsableMB: 10000, RAMUsedMB: 6000, CoresUsable: 1 << 20, CoresUsed: 0},
		capacityOK:       true,
	}
	svc := resizeSvc(fc, fr, nil, nil, nil, nil)

	got, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 6144})
	if err != nil {
		t.Fatalf("AdminResizeServerRam: %v (want success — credit-back should make this fit)", err)
	}
	if got.RamMb != 6144 {
		t.Errorf("resp.RamMb = %d, want 6144", got.RamMb)
	}
	if fc.m["s1"].RamMB != 6144 {
		t.Errorf("cache RamMB = %d, want 6144", fc.m["s1"].RamMB)
	}
	if len(fr.restartCalls) != 1 || fr.restartCalls[0] != "s1" {
		t.Errorf("restartCalls = %v, want exactly one call for s1 (running server resize triggers immediate restart)", fr.restartCalls)
	}
}

// TestAdminResizeServerRamMidTransitionRefused is review Finding 2 from the
// final whole-branch pass: AdminResizeServerRam used to admit a
// starting/stopping server, write the new ram_mb, and restart only a
// "running" server — leaving the DB/UI showing the new RAM while the
// container kept running (or finished stopping) on the OLD value, for a flat
// server potentially for days. Both mid-transition states must now be refused
// outright, before the capacity check, with no write and no restart.
func TestAdminResizeServerRamMidTransitionRefused(t *testing.T) {
	for _, state := range []string{"starting", "stopping"} {
		srv := baseResizeServer()
		srv.State = state
		fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
		fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
		svc := resizeSvc(fc, fr, nil, nil, nil, nil)

		_, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("state=%q: code = %v, want FailedPrecondition", state, status.Code(err))
		}
		if fc.m["s1"].RamMB != 4096 {
			t.Errorf("state=%q: RamMB mutated despite mid-transition refusal: %d", state, fc.m["s1"].RamMB)
		}
		if len(fr.restartCalls) != 0 {
			t.Errorf("state=%q: Restart called despite mid-transition refusal: %v", state, fr.restartCalls)
		}
	}
}

// TestAdminResizeServerRamNoOp verifies the ramMb == srv.RamMB fast path
// (review Finding 2): the server is returned as-is with no capacity check, no
// SetServerRam write, and no audit/event/notification/Restart side effects.
func TestAdminResizeServerRamNoOp(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ao := &fakeAdminOpsStore{}
	ff := &fakeForensics{}
	as := &fakeAuditStore{}
	svc := resizeSvc(fc, fr, nil, ao, ff, as)

	got, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 4096})
	if err != nil {
		t.Fatalf("AdminResizeServerRam: %v", err)
	}
	if got.RamMb != 4096 {
		t.Errorf("resp.RamMb = %d, want 4096 (unchanged)", got.RamMb)
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("cache RamMB = %d, want unchanged 4096", fc.m["s1"].RamMB)
	}
	if len(fr.restartCalls) != 0 {
		t.Errorf("Restart called on a no-op resize: %v", fr.restartCalls)
	}
	if len(as.inserted) != 0 {
		t.Errorf("audit rows recorded on a no-op resize: %+v", as.inserted)
	}
	if len(ff.recorded) != 0 {
		t.Errorf("events recorded on a no-op resize: %+v", ff.recorded)
	}
	if len(ao.notifications) != 0 {
		t.Errorf("notifications recorded on a no-op resize: %+v", ao.notifications)
	}
}

// TestAdminResizeServerRamNotifyDedupIncludesNewValue is the review Finding-3
// fixture: the notifyOwner dedup key must encode the new RAM value, otherwise
// two different resizes of the same server within the same UTC hour collapse
// into a single deduped notification and the owner silently misses one.
func TestAdminResizeServerRamNotifyDedupIncludesNewValue(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ao := &fakeAdminOpsStore{}
	svc := resizeSvc(fc, fr, nil, ao, nil, nil)

	if _, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("AdminResizeServerRam: %v", err)
	}
	if len(ao.notifications) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(ao.notifications), ao.notifications)
	}
	if !strings.Contains(ao.notifications[0].DedupKey, "8192") {
		t.Errorf("dedup key = %q, want it to contain the new RAM value 8192 (else two different-sized resizes in the same hour collapse)", ao.notifications[0].DedupKey)
	}
}

// TestAdminResizeServerRamUnknownNodeRejected verifies an honest refusal
// (never a blind write) when the router can't report the node's capacity —
// e.g. the node agent is unreachable.
func TestAdminResizeServerRamUnknownNodeRejected(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{} // capacityOK defaults false → CapacityForNode reports unknown
	svc := resizeSvc(fc, fr, nil, nil, nil, nil)

	_, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "node") {
		t.Errorf("error = %q, want to mention node unavailability", err.Error())
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("RamMB mutated despite unknown node: %d", fc.m["s1"].RamMB)
	}
}

// The owner's ram_resized notice names the server: without a hostname the DM
// could only say "your server", and before it had its own render case it went
// out as "Update for ****." (review 2026-09-22, diag-07).
func TestAdminResizeServerRamNotifyNamesTheServer(t *testing.T) {
	srv := baseResizeServer()
	srv.Hostname = "survival-1"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ao := &fakeAdminOpsStore{}
	svc := resizeSvc(fc, fr, nil, ao, nil, nil)

	if _, err := svc.AdminResizeServerRam(adminCtx(), &pb.AdminResizeServerRamRequest{ServerId: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("AdminResizeServerRam: %v", err)
	}
	if len(ao.notifications) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(ao.notifications), ao.notifications)
	}
	if got := ao.notifications[0].Payload["hostname"]; got != "survival-1" {
		t.Errorf("payload hostname = %q, want survival-1 (payload %v)", got, ao.notifications[0].Payload)
	}
}
