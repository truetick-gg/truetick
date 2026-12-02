package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// capacityRouter is a RouterPort that returns ErrNodeAtCapacity on StartAsync.
type capacityRouter struct{ fakeRouter }

func (r *capacityRouter) StartAsync(_ context.Context, id string) error {
	return lifecycle.ErrNodeAtCapacity
}

// sentinelRouter is a RouterPort that returns a fixed error on StartAsync, for
// testing that the panel maps free-tier wake sentinels to the right gRPC codes.
type sentinelRouter struct {
	fakeRouter
	err error
}

func (r *sentinelRouter) StartAsync(_ context.Context, id string) error { return r.err }

func capSvc(fc *fakeCache, ctl *fakeCtl) *Service {
	// Funded wallet so the start path clears the balance gate (ADR-0020) and
	// reaches the capacity check under test.
	return NewService(fc, ctl, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

func TestGetCapacity(t *testing.T) {
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 13, CoresUsed: 4, RAMUsableMB: 100000, RAMUsedMB: 8192, ActiveServers: 4, CpusPerServer: 1}}
	svc := capSvc(&fakeCache{m: map[string]store.Server{}}, ctl)
	r, err := svc.GetCapacity(context.Background(), &pb.GetCapacityRequest{})
	if err != nil || r.CoresUsable != 13 || r.CoresUsed != 4 || r.RamUsedMb != 8192 || r.ActiveServers != 4 || r.CpusPerServer != 1 {
		t.Fatalf("capacity: %+v %v", r, err)
	}
}

// GetCapacity must answer with the CALLER's effective cap (per-account
// override when set, task-9 brief), not the raw global config default — the
// panel renders this number as the account's own limit.
func TestGetCapacityHonorsPerAccountOverride(t *testing.T) {
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 13, CoresUsed: 4}}
	fb := &fakeBilling{maxServers: map[string]int32{"acc-net": 8}}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, ctl, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 5, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.GetCapacity(ownerCtx("acc-net"), &pb.GetCapacityRequest{})
	if err != nil || r.MaxServersPerAccount != 8 {
		t.Fatalf("overridden account: max_servers_per_account = %d, err %v, want 8", r.MaxServersPerAccount, err)
	}

	r2, err := svc.GetCapacity(ownerCtx("acc-other"), &pb.GetCapacityRequest{})
	if err != nil || r2.MaxServersPerAccount != 5 {
		t.Fatalf("account without an override: max_servers_per_account = %d, err %v, want 5 (global default)", r2.MaxServersPerAccount, err)
	}

	// No verified caller at all (e.g. an unauthenticated/internal probe): the
	// honest answer is the global default, not a fabricated per-account number.
	r3, err := svc.GetCapacity(context.Background(), &pb.GetCapacityRequest{})
	if err != nil || r3.MaxServersPerAccount != 5 {
		t.Fatalf("no caller account: max_servers_per_account = %d, err %v, want 5 (global default)", r3.MaxServersPerAccount, err)
	}
}

func TestGetCapacityReturnsCpuTiers(t *testing.T) {
	tiers := lifecycle.CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 4096, CPUs: 1.0}}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", tiers, 0, &fakeRouter{})
	resp, err := svc.GetCapacity(context.Background(), &pb.GetCapacityRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.CpuTiers) != 2 || resp.CpuTiers[0].RamMb != 2048 || resp.CpuTiers[0].Cpus != 0.5 {
		t.Errorf("cpu_tiers not surfaced: %+v", resp.CpuTiers)
	}
}

// serverCapSvc builds a Service whose LOCAL controller snapshot deliberately
// differs from every node snapshot the router serves, so a test can tell which
// of the two a capacity read consulted.
func serverCapSvc(fc *fakeCache, fr *fakeRouter, tiers lifecycle.CPUTiers) *Service {
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 6.5, RAMUsableMB: 59488, RAMUsedMB: 59488, ActiveServers: 3, CpusPerServer: 1}}
	svc := NewService(fc, ctl, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", tiers, 0, fr)
	svc.SetLocalNodeID("na-1")
	return svc
}

// TestGetServerCapacityReadsTheServersNode pins WHICH node's snapshot the
// panel's Start gate consults. This is the prod incident of 2026-08-12: the
// panel gated a 16 GB server living on eu-3 against GetCapacity — which is
// always the LOCAL (control) node — and na-1 was full at 5.0/6.5 cores, so the
// owner saw "At capacity — we don't oversell" while eu-3 sat at 4.0/6.5 with
// room to spare. Reading the local node here means claiming a node is full
// when it is not, which is the honesty invariant pointed the wrong way.
func TestGetServerCapacityReadsTheServersNode(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", NodeID: "eu-3", RamMB: 16384, State: "hibernated", Plan: "flat"}}}
	fr := &fakeRouter{capacityOK: true, capacitySnapshot: lifecycle.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 5.0}}
	svc := serverCapSvc(fc, fr, nil)
	setNodeCapacity(t, svc, "eu-3", lifecycle.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 4.0, RAMUsableMB: 59488, RAMUsedMB: 43008, ActiveServers: 2, CpusPerServer: 1})

	r, err := svc.GetServerCapacity(ownerCtx("a1"), &pb.GetServerCapacityRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("GetServerCapacity: %v", err)
	}
	if r.CoresUsed != 4.0 || r.CoresUsable != 6.5 || r.RamUsedMb != 43008 || r.ActiveServers != 2 {
		t.Fatalf("answered with the wrong node's snapshot: %+v", r)
	}
}

// GetServerCapacity must answer with the SERVER'S OWNER's effective cap (the
// account verified by ownServer), not the raw global default — same override
// rule as GetCapacity (task-9 brief), applied to the owner-scoped path.
func TestGetServerCapacityHonorsPerAccountOverride(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc-net", NodeID: "na-1", RamMB: 4096}}}
	fb := &fakeBilling{walletPos: true, maxServers: map[string]int32{"acc-net": 8}}
	fr := &fakeRouter{capacityOK: true, capacitySnapshot: lifecycle.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 4.0}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 5, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetLocalNodeID("na-1")

	r, err := svc.GetServerCapacity(ownerCtx("acc-net"), &pb.GetServerCapacityRequest{Id: "s1"})
	if err != nil || r.MaxServersPerAccount != 8 {
		t.Fatalf("overridden owner: max_servers_per_account = %d, err %v, want 8", r.MaxServersPerAccount, err)
	}
}

// The response must carry the cpu_tiers table, like GetCapacity does — the
// panel's fits() needs the per-tier cost, not just the totals.
func TestGetServerCapacityReturnsCpuTiers(t *testing.T) {
	tiers := lifecycle.CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 16384, CPUs: 2.0}}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", NodeID: "eu-3", RamMB: 16384}}}
	fr := &fakeRouter{capacityOK: true}
	svc := serverCapSvc(fc, fr, tiers)

	r, err := svc.GetServerCapacity(ownerCtx("a1"), &pb.GetServerCapacityRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("GetServerCapacity: %v", err)
	}
	if len(r.CpuTiers) != 2 || r.CpuTiers[1].RamMb != 16384 || r.CpuTiers[1].Cpus != 2.0 {
		t.Fatalf("cpu_tiers not surfaced: %+v", r.CpuTiers)
	}
}

// A server id is a tenant identifier: a caller from another account gets the
// same masked NotFound as every other server-scoped read.
func TestGetServerCapacityForeignAccountIsNotFound(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", NodeID: "eu-3", RamMB: 16384}}}
	svc := serverCapSvc(fc, &fakeRouter{capacityOK: true}, nil)

	if _, err := svc.GetServerCapacity(ownerCtx("someone-else"), &pb.GetServerCapacityRequest{Id: "s1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound (masked existence)", status.Code(err))
	}
}

// A node that cannot answer is honestly unavailable — NOT a zero snapshot,
// which fits() would read as "0 cores usable" and render as "at capacity",
// i.e. the very false claim this RPC exists to remove.
func TestGetServerCapacityNodeUnavailable(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", NodeID: "eu-3", RamMB: 16384}}}
	svc := serverCapSvc(fc, &fakeRouter{capacityOK: false}, nil)

	_, err := svc.GetServerCapacity(ownerCtx("a1"), &pb.GetServerCapacityRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "unavailable") {
		t.Fatalf("message = %q, want it to say the reading is unavailable", status.Convert(err).Message())
	}
}

// Disk is probed on THIS host only (probeDisk reads the local dataRoot), so a
// remote server's response must leave the disk fields at their honest zero —
// the same rule ListRegions follows for remote regions. Claiming the control
// node's free disk as a remote node's would be a fabricated number.
func TestGetServerCapacityDoesNotProbeDiskForRemoteNode(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"remote": {ID: "remote", AccountID: "a1", NodeID: "eu-3", RamMB: 16384},
		"local":  {ID: "local", AccountID: "a1", NodeID: "na-1", RamMB: 16384},
	}}
	svc := serverCapSvc(fc, &fakeRouter{capacityOK: true}, nil)
	svc.freeDiskFn = func(string) (int64, error) { return 384330, nil }
	svc.totalDiskFn = func(string) (int64, error) { return 477479, nil }

	r, err := svc.GetServerCapacity(ownerCtx("a1"), &pb.GetServerCapacityRequest{Id: "remote"})
	if err != nil {
		t.Fatalf("GetServerCapacity(remote): %v", err)
	}
	if r.DiskFreeMb != 0 || r.DiskTotalMb != 0 {
		t.Fatalf("probed the local disk for a remote node: free=%d total=%d", r.DiskFreeMb, r.DiskTotalMb)
	}
	l, err := svc.GetServerCapacity(ownerCtx("a1"), &pb.GetServerCapacityRequest{Id: "local"})
	if err != nil {
		t.Fatalf("GetServerCapacity(local): %v", err)
	}
	if l.DiskFreeMb != 384330 || l.DiskTotalMb != 477479 {
		t.Fatalf("local node lost its disk probe: free=%d total=%d", l.DiskFreeMb, l.DiskTotalMb)
	}
}

func TestStartServerAtCapacity(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	// Use a capacity-aware router so ErrNodeAtCapacity is returned from StartAsync.
	cr := &capacityRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, cr)
	if _, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("start at capacity code = %v", status.Code(err))
	}
}

// StartServer must map lifecycle.ErrFreeGrantExhausted — the free-plan
// monthly awake-seconds grant is used up — to FailedPrecondition (I1).
func TestStartServerFreeGrantExhausted(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	sr := &sentinelRouter{err: lifecycle.ErrFreeGrantExhausted}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, sr)
	_, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("free grant exhausted code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "free hours") {
		t.Fatalf("message = %q, want mention of free hours", status.Convert(err).Message())
	}
}

// StartServer must map lifecycle.ErrFreePoolBusy — the free pool's own core
// budget is fully committed — to ResourceExhausted (I1).
func TestStartServerFreePoolBusy(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	sr := &sentinelRouter{err: lifecycle.ErrFreePoolBusy}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, sr)
	_, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("free pool busy code = %v, want ResourceExhausted", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "free pool") {
		t.Fatalf("message = %q, want mention of free pool", status.Convert(err).Message())
	}
}

// StartServer must map lifecycle.ErrSpendCapReached — the account's monthly
// spend cap has been hit — to FailedPrecondition (mirrors free-grant panel
// mapping).
func TestStartServerSpendCapReached(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	sr := &sentinelRouter{err: lifecycle.ErrSpendCapReached}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, sr)
	_, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("spend cap reached code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "spend cap") {
		t.Fatalf("message = %q, want mention of spend cap", status.Convert(err).Message())
	}
}
