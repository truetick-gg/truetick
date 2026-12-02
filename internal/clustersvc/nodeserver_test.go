package clustersvc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/clustersvc"
	"mchost/internal/dbprov"
	"mchost/internal/files"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// --- fakes ---

type fakeController struct {
	startErr             error
	hibernateErr         error
	hibernateAsyncErr    error
	restartAsyncErr      error
	snap                 lifecycle.CapacitySnapshot
	startCalled          []string
	hibCalled            []string
	hibernateAsyncCalled []string
	restartAsyncCalled   []string

	// locked records the ids WithServerLock was called on, in call order —
	// RenameServer (Task 13) asserts the sorted-pair locking discipline
	// against it.
	locked []string
}

func (f *fakeController) StartAsync(_ context.Context, id string) error {
	f.startCalled = append(f.startCalled, id)
	return f.startErr
}

func (f *fakeController) Hibernate(_ context.Context, id string) error {
	f.hibCalled = append(f.hibCalled, id)
	return f.hibernateErr
}

// HibernateAsync satisfies the widened Controller interface (Task 5).
func (f *fakeController) HibernateAsync(_ context.Context, id string) error {
	f.hibernateAsyncCalled = append(f.hibernateAsyncCalled, id)
	return f.hibernateAsyncErr
}

// RestartAsync satisfies the widened Controller interface (Task 5).
func (f *fakeController) RestartAsync(_ context.Context, id string) error {
	f.restartAsyncCalled = append(f.restartAsyncCalled, id)
	return f.restartAsyncErr
}

func (f *fakeController) CapacitySnapshot() lifecycle.CapacitySnapshot {
	return f.snap
}

// WithServerLock satisfies the widened Controller interface (Task 13). The
// fake just runs fn inline after recording id — no real locking, since these
// tests never race two calls against each other.
func (f *fakeController) WithServerLock(id string, fn func() error) error {
	f.locked = append(f.locked, id)
	return fn()
}

type fakeProvisioner struct {
	addr                   string
	provErr                error
	deprovErr              error
	deprovKeepBackupErr    error
	provCalled             []store.Server
	deprovCalled           []store.Server
	deprovKeepBackupCalled []store.Server

	// provFreshCalled records ProvisionFresh — the create path, reached when
	// StartRequest.fresh is set — apart from provCalled.
	provFreshCalled []store.Server

	// installedJarSrv records the srv passed to InstalledJar (Task 5); the
	// build/jar returned are canned via installedBuild/installedJar below.
	installedJarSrv store.Server
	installedBuild  string
	installedJar    string

	// renameErr/renameRollbackErr/renameCalled back Rename (Task 13; split
	// into forward/rollback errors in fix round 1, I1): renameCalled records
	// every call as "old->new", in order. renameErr is returned on the FIRST
	// call (the forward attempt); renameRollbackErr on the SECOND (the
	// rollback RenameServer's handler makes on a forward/Rekey failure) —
	// letting a test fail the forward and still observe a real rollback call
	// succeed (or independently fail it too).
	renameErr         error
	renameRollbackErr error
	renameCalled      []string
}

func (f *fakeProvisioner) Provision(_ context.Context, srv store.Server, _ []int) (string, error) {
	f.provCalled = append(f.provCalled, srv)
	return f.addr, f.provErr
}

func (f *fakeProvisioner) ProvisionFresh(_ context.Context, srv store.Server, _ []int) (string, error) {
	f.provFreshCalled = append(f.provFreshCalled, srv)
	return f.addr, f.provErr
}

func (f *fakeProvisioner) ReleasePort(int) {}

func (f *fakeProvisioner) Deprovision(_ context.Context, srv store.Server) error {
	f.deprovCalled = append(f.deprovCalled, srv)
	return f.deprovErr
}

func (f *fakeProvisioner) DeprovisionKeepBackup(_ context.Context, srv store.Server) error {
	f.deprovKeepBackupCalled = append(f.deprovKeepBackupCalled, srv)
	return f.deprovKeepBackupErr
}

func (f *fakeProvisioner) ResetWorld(_ context.Context, _ store.Server) error { return nil }

func (f *fakeProvisioner) InstalledJar(srv store.Server) (string, string) {
	f.installedJarSrv = srv
	return f.installedBuild, f.installedJar
}

// Rename satisfies the widened Provisioner interface (Task 13). The first
// call (the forward attempt) answers renameErr; any later call (a rollback,
// fix round 1 I1) answers renameRollbackErr — so a test can fail the forward
// and still observe a genuinely separate rollback outcome.
func (f *fakeProvisioner) Rename(_ context.Context, oldID, newID string) error {
	f.renameCalled = append(f.renameCalled, oldID+"->"+newID)
	if len(f.renameCalled) == 1 {
		return f.renameErr
	}
	return f.renameRollbackErr
}

// --- helpers ---

func makeSpec(id string) *clusterv1.ServerSpec {
	return &clusterv1.ServerSpec{
		Id:        id,
		Hostname:  id + ".example.com",
		Container: "mc_" + id,
		RamMb:     2048,
		Plan:      "metered",
		AccountId: "acct1",
	}
}

func newSrv(ctrl *fakeController, prov *fakeProvisioner) *clustersvc.NodeServer {
	as := clustersvc.NewAgentStore()
	return clustersvc.NewNodeServer(ctrl, prov, as)
}

// --- tests ---

func TestNodeServer_StartAsync_Success(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{addr: "127.0.0.1:25565"}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t1"),
	})
	if err != nil {
		t.Fatalf("StartAsync: unexpected error: %v", err)
	}
	if len(ctrl.startCalled) != 1 || ctrl.startCalled[0] != "t1" {
		t.Errorf("StartAsync: controller not called with id %q, got %v", "t1", ctrl.startCalled)
	}
}

func TestNodeServer_StartAsync_NodeAtCapacity(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrNodeAtCapacity}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t2"),
	})
	if err == nil {
		t.Fatal("StartAsync: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.ResourceExhausted {
		t.Errorf("code: got %v, want ResourceExhausted", st.Code())
	}
}

func TestNodeServer_StartAsync_InsufficientBalance(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrInsufficientBalance}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t3"),
	})
	if err == nil {
		t.Fatal("StartAsync: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("code: got %v, want FailedPrecondition", st.Code())
	}
}

func TestNodeServer_StartAsync_NodeLowOnDisk(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrNodeLowOnDisk}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t4"),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.ResourceExhausted {
		t.Errorf("ErrNodeLowOnDisk: got code %v, want ResourceExhausted", st.Code())
	}
}

func TestNodeServer_StartAsync_OverQuota(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrOverQuota}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t5"),
	})
	st, _ := status.FromError(err)
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("ErrOverQuota: got code %v, want FailedPrecondition", st.Code())
	}
}

func TestNodeServer_StartAsync_EmailNotVerified(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrEmailNotVerified}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t6"),
	})
	st, _ := status.FromError(err)
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("ErrEmailNotVerified: got code %v, want FailedPrecondition", st.Code())
	}
}

func TestNodeServer_StartAsync_InternalError(t *testing.T) {
	ctrl := &fakeController{startErr: errors.New("some internal failure")}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t7"),
	})
	st, _ := status.FromError(err)
	if st.Code() != codes.Internal {
		t.Errorf("unexpected error: got code %v, want Internal", st.Code())
	}
}

func TestNodeServer_StartAsync_AuthorizeWakeUnavailable(t *testing.T) {
	// ErrAuthorizeWakeUnavailable is returned by the agent's PreStart hook when
	// the control node is unreachable (fail-closed). It must map to Unavailable.
	ctrl := &fakeController{startErr: lifecycle.ErrAuthorizeWakeUnavailable}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t8"),
	})
	if err == nil {
		t.Fatal("StartAsync: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.Unavailable {
		t.Errorf("ErrAuthorizeWakeUnavailable: got code %v, want Unavailable", st.Code())
	}
}

func TestNodeServer_StartAsync_FreePoolBusy(t *testing.T) {
	// ErrFreePoolBusy (free-pool capacity contention, spec §5a) must map to
	// ResourceExhausted — same family as ErrNodeAtCapacity/ErrNodeLowOnDisk
	// (a capacity-style refusal, not an account-gate refusal).
	ctrl := &fakeController{startErr: lifecycle.ErrFreePoolBusy}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t9"),
	})
	if err == nil {
		t.Fatal("StartAsync: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.ResourceExhausted {
		t.Errorf("ErrFreePoolBusy: got code %v, want ResourceExhausted", st.Code())
	}
}

func TestNodeServer_StartAsync_FreeGrantExhausted(t *testing.T) {
	// ErrFreeGrantExhausted (Task 7: monthly free-tier awake grant used up)
	// must map to FailedPrecondition — same family as ErrOverQuota/
	// ErrInsufficientBalance/ErrEmailNotVerified (an account-gate refusal).
	ctrl := &fakeController{startErr: lifecycle.ErrFreeGrantExhausted}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t10"),
	})
	if err == nil {
		t.Fatal("StartAsync: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("ErrFreeGrantExhausted: got code %v, want FailedPrecondition", st.Code())
	}
}

func TestNodeServer_StartAsync_SpendCapReached(t *testing.T) {
	// ErrSpendCapReached (monthly spend-cap feature, spend-cap task 4) must map
	// to FailedPrecondition — same family as ErrOverQuota/ErrInsufficientBalance/
	// ErrEmailNotVerified/ErrFreeGrantExhausted (an account-gate refusal).
	ctrl := &fakeController{startErr: lifecycle.ErrSpendCapReached}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t11"),
	})
	if err == nil {
		t.Fatal("StartAsync: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("ErrSpendCapReached: got code %v, want FailedPrecondition", st.Code())
	}
}

// TestNodeServer_StartAsync_ServerMoving is task 5 review finding 1: mapStartErr
// did not know lifecycle.ErrServerMoving and fell into the default: Internal
// branch, so an agent-node wake refusal during a move became a meaningless
// "internal error" on the control node — most of the fleet is on agent nodes.
func TestNodeServer_StartAsync_ServerMoving(t *testing.T) {
	// ErrServerMoving (task 5's node-transfer gate) must map to
	// FailedPrecondition — same family as ErrOverQuota/ErrInsufficientBalance/
	// .../ErrSpendCapReached (an account/server-gate refusal, not a resource
	// or transient-unavailability one).
	ctrl := &fakeController{startErr: lifecycle.ErrServerMoving}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("t12"),
	})
	if err == nil {
		t.Fatal("StartAsync: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("ErrServerMoving: got code %v, want FailedPrecondition", st.Code())
	}
	if !strings.Contains(st.Message(), lifecycle.ErrServerMoving.Error()) {
		t.Errorf("message = %q, want it to contain %q (remote.go's remapStatusErr matches on this substring)", st.Message(), lifecycle.ErrServerMoving.Error())
	}
}

func TestNodeServer_Provision_CallsProvisionerAndSetsAddr(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{addr: "127.0.0.1:25601"}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	spec := makeSpec("p1")
	resp, err := srv.Provision(context.Background(), &clusterv1.StartRequest{Spec: spec})
	if err != nil {
		t.Fatalf("Provision: unexpected error: %v", err)
	}
	if resp.Addr != "127.0.0.1:25601" {
		t.Errorf("Addr: got %q, want %q", resp.Addr, "127.0.0.1:25601")
	}
	// addr should be stored in agentstore
	rec, ok := as.Get("p1")
	if !ok {
		t.Fatal("server not found in agentstore after Provision")
	}
	if rec.Addr != "127.0.0.1:25601" {
		t.Errorf("stored Addr: got %q, want %q", rec.Addr, "127.0.0.1:25601")
	}
}

// StartRequest.fresh is set only for a server being created (CreateServer):
// the handler must take the provisioner's fresh path — the one that moves a
// leftover data dir aside — and record the addr exactly as the plain path does.
func TestNodeServer_Provision_FreshFlagTakesTheFreshPath(t *testing.T) {
	prov := &fakeProvisioner{addr: "127.0.0.1:25601"}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)

	resp, err := srv.Provision(context.Background(), &clusterv1.StartRequest{Spec: makeSpec("p1"), Fresh: true})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if resp.Addr != "127.0.0.1:25601" {
		t.Errorf("Addr: got %q, want 127.0.0.1:25601", resp.Addr)
	}
	if len(prov.provFreshCalled) != 1 || prov.provFreshCalled[0].ID != "p1" || len(prov.provCalled) != 0 {
		t.Fatalf("fresh calls %d, plain calls %d: want exactly one fresh call for p1", len(prov.provFreshCalled), len(prov.provCalled))
	}
	rec, ok := as.Get("p1")
	if !ok || rec.Addr != "127.0.0.1:25601" {
		t.Fatalf("agentstore entry = %+v (ok=%v), want addr 127.0.0.1:25601", rec, ok)
	}
}

// Without the flag — a move's target, an old control plane that predates the
// field — the handler stays on plain Provision, which keeps the data dir as it
// is (a move has just imported the server's world into it).
func TestNodeServer_Provision_WithoutFreshStaysOnProvision(t *testing.T) {
	prov := &fakeProvisioner{addr: "127.0.0.1:25601"}
	srv := newSrv(&fakeController{}, prov)
	if _, err := srv.Provision(context.Background(), &clusterv1.StartRequest{Spec: makeSpec("p1")}); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if len(prov.provCalled) != 1 || len(prov.provFreshCalled) != 0 {
		t.Fatalf("plain calls %d, fresh calls %d: want exactly one plain call", len(prov.provCalled), len(prov.provFreshCalled))
	}
}

// allocatingProvisioner hands out ports from a real provision.PortAllocator, so
// a reservation Provision takes stays held until ReleasePort — the exact state
// that lives in the agent process between RPCs.
type allocatingProvisioner struct {
	fakeProvisioner
	ports *provision.PortAllocator
}

func (p *allocatingProvisioner) Provision(_ context.Context, _ store.Server, used []int) (string, error) {
	port, err := p.ports.Allocate(used)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("127.0.0.1:%d", port), nil
}

func (p *allocatingProvisioner) ReleasePort(port int) { p.ports.Release(port) }

// The create path provisions on the agent, but the control node's ReleasePort
// frees ITS OWN allocator, not the agent's. If the agent does not release after
// SetAddr, the port stays reserved for the process lifetime and the first
// re-provision (container went missing) cannot hand the server its own port back:
// endlesshorror went 25710 → 25711 → 25712 on na-3 (2026-09-21; :25711 from a
// tcpdump of the readiness probe, :25712 from docker inspect after the second
// reprovision). Re-provision
// excludes the server's own port from `used` precisely to keep it stable.
func TestNodeServer_Provision_ReprovisionKeepsSamePort(t *testing.T) {
	prov := &allocatingProvisioner{ports: provision.NewPortAllocator(25710, 25720)}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)

	resp, err := srv.Provision(context.Background(), &clusterv1.StartRequest{Spec: makeSpec("p1")})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}

	// What agentReprovisioner does: every used port except the server's own.
	var used []int
	for _, p := range as.UsedPorts() {
		if fmt.Sprintf("127.0.0.1:%d", p) != resp.Addr {
			used = append(used, p)
		}
	}
	again, err := prov.Provision(context.Background(), store.Server{ID: "p1"}, used)
	if err != nil {
		t.Fatalf("re-provision: %v", err)
	}
	if again != resp.Addr {
		t.Fatalf("re-provision got %s, want the server's own %s", again, resp.Addr)
	}
}

// A CF modpack provision on a node without CF_API_KEY must cross the cluster
// RPC as FailedPrecondition (a config gap the caller can surface honestly),
// not be flattened into Internal like unexpected failures.
func TestNodeServer_Provision_CurseForgeDisabled_FailedPrecondition(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{provErr: fmt.Errorf("spec p2: %w", provision.ErrCurseForgeDisabled)}
	srv := newSrv(ctrl, prov)

	_, err := srv.Provision(context.Background(), &clusterv1.StartRequest{Spec: makeSpec("p2")})
	if err == nil {
		t.Fatal("Provision: expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("code: got %v, want FailedPrecondition", st.Code())
	}
	if !strings.Contains(st.Message(), "curseforge") {
		t.Errorf("message should identify the curseforge rail, got %q", st.Message())
	}
}

func TestNodeServer_GetCapacity_MapsSnapshot(t *testing.T) {
	snap := lifecycle.CapacitySnapshot{
		CoresUsable:    4.0,
		CoresUsed:      2.0,
		RAMUsableMB:    8192,
		RAMUsedMB:      4096,
		ActiveServers:  2,
		CpusPerServer:  1.0,
		PaidCoresUsed:  1.5,
		FreeCoresUsed:  0.5,
		FreePoolCores:  0.5,
		BusyCores:      3.25,
		MaxThrottlePct: 7.5,
		ContentionAt:   time.Unix(1700000000, 0),
	}
	ctrl := &fakeController{snap: snap}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	resp, err := srv.GetCapacity(context.Background(), &clusterv1.Empty{})
	if err != nil {
		t.Fatalf("GetCapacity: unexpected error: %v", err)
	}
	if resp.CoresUsable != 4.0 {
		t.Errorf("CoresUsable: got %f, want 4.0", resp.CoresUsable)
	}
	if resp.CoresUsed != 2.0 {
		t.Errorf("CoresUsed: got %f, want 2.0", resp.CoresUsed)
	}
	if resp.RamUsableMb != 8192 {
		t.Errorf("RamUsableMb: got %d, want 8192", resp.RamUsableMb)
	}
	if resp.RamUsedMb != 4096 {
		t.Errorf("RamUsedMb: got %d, want 4096", resp.RamUsedMb)
	}
	if resp.ActiveServers != 2 {
		t.Errorf("ActiveServers: got %d, want 2", resp.ActiveServers)
	}
	if resp.CpusPerServer != 1.0 {
		t.Errorf("CpusPerServer: got %f, want 1.0", resp.CpusPerServer)
	}
	// W2 capwatch needs the paid/free split over the wire (bug 2026-07-24:
	// without these fields agent nodes read as zero-used to the monitor).
	if resp.PaidCoresUsed != 1.5 || resp.FreeCoresUsed != 0.5 || resp.FreePoolCores != 0.5 {
		t.Errorf("paid/free split not mapped: paid=%v free=%v pool=%v",
			resp.PaidCoresUsed, resp.FreeCoresUsed, resp.FreePoolCores)
	}
	// The contention reading (spec 2026-09-09 §3.1.3) — measurements next to
	// the reservations above; the detector compares the two.
	if resp.BusyCores != 3.25 || resp.MaxThrottlePct != 7.5 || resp.ContentionAtUnix != 1700000000 {
		t.Errorf("contention not mapped: busy=%v throttle=%v at=%v",
			resp.BusyCores, resp.MaxThrottlePct, resp.ContentionAtUnix)
	}
}

// TestNodeServer_GetCapacity_ContentionEdges covers the two readings that a
// naive mapping destroys: "no reading at all" must go out as
// contention_at_unix = 0 (NOT a year-1 unix timestamp, which the control side
// would happily read as a real, very stale scrape), and a -1 MaxThrottlePct
// ("CPU measured, no throttle figure") must travel as -1, not clamped to 0.
func TestNodeServer_GetCapacity_ContentionEdges(t *testing.T) {
	ctrl := &fakeController{snap: lifecycle.CapacitySnapshot{}} // zero ContentionAt = no reading
	resp, err := newSrv(ctrl, &fakeProvisioner{}).GetCapacity(context.Background(), &clusterv1.Empty{})
	if err != nil {
		t.Fatalf("GetCapacity: %v", err)
	}
	if resp.ContentionAtUnix != 0 {
		t.Errorf("zero ContentionAt must send 0, got %d", resp.ContentionAtUnix)
	}

	ctrl2 := &fakeController{snap: lifecycle.CapacitySnapshot{
		BusyCores:      2,
		MaxThrottlePct: -1,
		ContentionAt:   time.Unix(1700000000, 0),
	}}
	resp2, err := newSrv(ctrl2, &fakeProvisioner{}).GetCapacity(context.Background(), &clusterv1.Empty{})
	if err != nil {
		t.Fatalf("GetCapacity: %v", err)
	}
	if resp2.MaxThrottlePct != -1 {
		t.Errorf("MaxThrottlePct -1 must not be clamped, got %v", resp2.MaxThrottlePct)
	}
}

func TestNodeServer_Hibernate_CallsController(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "h1", Container: "mc_h1", RamMB: 2048})
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	_, err := srv.Hibernate(context.Background(), &clusterv1.IdRequest{Id: "h1"})
	if err != nil {
		t.Fatalf("Hibernate: unexpected error: %v", err)
	}
	if len(ctrl.hibCalled) != 1 || ctrl.hibCalled[0] != "h1" {
		t.Errorf("Hibernate: controller not called with id %q, got %v", "h1", ctrl.hibCalled)
	}
}

func TestNodeServer_Deprovision_RemovesFromStore(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "dp1", Container: "mc_dp1", RamMB: 2048})
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	_, err := srv.Deprovision(context.Background(), &clusterv1.IdRequest{Id: "dp1"})
	if err != nil {
		t.Fatalf("Deprovision: unexpected error: %v", err)
	}
	_, ok := as.Get("dp1")
	if ok {
		t.Error("expected server to be removed from agentstore after Deprovision")
	}
}

// TestNodeServer_DeprovisionKeepBackup_RemovesFromStore mirrors
// TestNodeServer_Deprovision_RemovesFromStore but for the keep-backup variant
// (Task B5 review fix): the RPC handler must route to
// prov.DeprovisionKeepBackup (not prov.Deprovision) and still evict the
// server from the agent's in-memory registry.
func TestNodeServer_DeprovisionKeepBackup_RemovesFromStore(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "dp1", Container: "mc_dp1", RamMB: 2048})
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	_, err := srv.DeprovisionKeepBackup(context.Background(), &clusterv1.IdRequest{Id: "dp1"})
	if err != nil {
		t.Fatalf("DeprovisionKeepBackup: unexpected error: %v", err)
	}
	if len(prov.deprovKeepBackupCalled) != 1 || prov.deprovKeepBackupCalled[0].ID != "dp1" {
		t.Fatalf("provisioner.DeprovisionKeepBackup not called with dp1, got %+v", prov.deprovKeepBackupCalled)
	}
	if len(prov.deprovCalled) != 0 {
		t.Fatalf("plain Deprovision must NOT be called, got %+v", prov.deprovCalled)
	}
	_, ok := as.Get("dp1")
	if ok {
		t.Error("expected server to be removed from agentstore after DeprovisionKeepBackup")
	}
}

func TestNodeServer_Restart_HibernatesThenStarts(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{addr: "127.0.0.1:25565"}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "rt1", Container: "mc_rt1", RamMB: 2048})
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	_, err := srv.Restart(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("rt1"),
	})
	if err != nil {
		t.Fatalf("Restart: unexpected error: %v", err)
	}
	if len(ctrl.hibCalled) != 1 || ctrl.hibCalled[0] != "rt1" {
		t.Errorf("Restart: Hibernate not called; got %v", ctrl.hibCalled)
	}
	if len(ctrl.startCalled) != 1 || ctrl.startCalled[0] != "rt1" {
		t.Errorf("Restart: StartAsync not called; got %v", ctrl.startCalled)
	}
}

// TestNodeServer_HibernateAsync_InternalError mirrors
// TestNodeServer_StartAsync_InternalError: a controller-level error on the
// panel's non-blocking stop must surface as codes.Internal from the RPC.
func TestNodeServer_HibernateAsync_InternalError(t *testing.T) {
	ctrl := &fakeController{hibernateAsyncErr: errors.New("some internal failure")}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	_, err := srv.HibernateAsync(context.Background(), &clusterv1.IdRequest{Id: "ha1"})
	st, _ := status.FromError(err)
	if st.Code() != codes.Internal {
		t.Errorf("HibernateAsync: got code %v, want Internal", st.Code())
	}
}

// TestNodeServer_RestartAsync_FailedPrecondition mirrors
// TestNodeServer_StartAsync_InternalError's shape but for RestartAsync, which
// maps controller errors to codes.FailedPrecondition (not Internal) per the
// brief — start-gate refusals surface via ReportStartError, not this RPC's
// error, so a non-nil error here signals something more fundamental (e.g. the
// server can't be found), which is a precondition failure, not a fault.
func TestNodeServer_RestartAsync_FailedPrecondition(t *testing.T) {
	ctrl := &fakeController{restartAsyncErr: errors.New("some restart failure")}
	prov := &fakeProvisioner{}
	srv := newSrv(ctrl, prov)

	spec := makeSpec("ra1")
	_, err := srv.RestartAsync(context.Background(), &clusterv1.StartRequest{Spec: spec})
	st, _ := status.FromError(err)
	if st.Code() != codes.FailedPrecondition {
		t.Errorf("RestartAsync: got code %v, want FailedPrecondition", st.Code())
	}
}

// ── Fix 3 (final whole-branch review, wake-offline-jar-boot): a refused start
// must clear BuildUpdateRequestedAt from the AgentStore, not just the DB ──────
//
// The control node clears the marker in Postgres when router.StartAsync
// refuses a start (internal/api Cache.ClearBuildUpdate), but an agent node's
// boot decision (provision.installedFor) reads its own AgentStore copy of the
// spec, never the DB. Before this fix, a refused owner start on an agent node
// left the marker alive in the AgentStore for the rest of its 2-minute window,
// so a PLAYER's wake landing inside that window would wrongly take the
// networked install path — exactly what the control-node clear exists to
// prevent, and exactly the 2026-07-16 fill.papermc.io failure mode this whole
// branch removes.

// TestNodeServer_StartAsync_RefusedStartClearsLocalBuildUpdateMarker is the
// main assertion: this request's own spec carried a fresh marker, the
// controller refuses the start, and the AgentStore's copy of the spec must end
// up with BuildUpdateRequestedAt nil afterward.
func TestNodeServer_StartAsync_RefusedStartClearsLocalBuildUpdateMarker(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrOverQuota}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	spec := makeSpec("bu1")
	at := time.Now().Unix()
	spec.BuildUpdateRequestedAtUnix = at

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{Spec: spec})
	if err == nil {
		t.Fatal("expected the over-quota gate to refuse the start")
	}

	got, ok := as.Spec("bu1")
	if !ok {
		t.Fatal("spec must still be in the AgentStore (Put happens before the refused StartAsync)")
	}
	if got.BuildUpdateRequestedAt != nil {
		t.Fatalf("refused start must clear the local marker, got %v", *got.BuildUpdateRequestedAt)
	}
}

// TestNodeServer_StartAsync_SuccessKeepsLocalBuildUpdateMarker is the mirror
// case: when the start actually succeeds, provision.installedFor reads the
// marker synchronously inside that same controller call, so it must NOT be
// cleared.
func TestNodeServer_StartAsync_SuccessKeepsLocalBuildUpdateMarker(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	spec := makeSpec("bu2")
	spec.BuildUpdateRequestedAtUnix = time.Now().Unix()

	if _, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{Spec: spec}); err != nil {
		t.Fatalf("StartAsync: unexpected error: %v", err)
	}

	got, ok := as.Spec("bu2")
	if !ok {
		t.Fatal("spec must be in the AgentStore")
	}
	if got.BuildUpdateRequestedAt == nil {
		t.Fatal("a successful start must leave the marker in place — the boot that just happened needs it")
	}
}

// TestNodeServer_StartAsync_RefusedStartWithoutMarkerTouchesNothing guards the
// gating itself: this request's OWN spec carried no marker (e.g. the control
// node's vendor probe didn't answer for THIS call), so a refused start must
// not blow away whatever the store already held — it must only ever undo what
// this call itself is responsible for.
func TestNodeServer_StartAsync_RefusedStartWithoutMarkerTouchesNothing(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrOverQuota}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	spec := makeSpec("bu3") // no BuildUpdateRequestedAtUnix set

	_, err := srv.StartAsync(context.Background(), &clusterv1.StartRequest{Spec: spec})
	if err == nil {
		t.Fatal("expected the over-quota gate to refuse the start")
	}

	got, ok := as.Spec("bu3")
	if !ok {
		t.Fatal("spec must still be in the AgentStore")
	}
	if got.BuildUpdateRequestedAt != nil {
		t.Fatalf("no marker was ever set for this request; want nil, got %v", *got.BuildUpdateRequestedAt)
	}
}

// TestNodeServer_Restart_RefusedStartClearsLocalBuildUpdateMarker mirrors
// TestNodeServer_StartAsync_RefusedStartClearsLocalBuildUpdateMarker for
// Restart, which funnels into the same controller.StartAsync call after a
// best-effort Hibernate.
func TestNodeServer_Restart_RefusedStartClearsLocalBuildUpdateMarker(t *testing.T) {
	ctrl := &fakeController{startErr: lifecycle.ErrNodeAtCapacity}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	spec := makeSpec("bu4")
	spec.BuildUpdateRequestedAtUnix = time.Now().Unix()

	_, err := srv.Restart(context.Background(), &clusterv1.StartRequest{Spec: spec})
	if err == nil {
		t.Fatal("expected the node-at-capacity gate to refuse the restart")
	}

	got, ok := as.Spec("bu4")
	if !ok {
		t.Fatal("spec must still be in the AgentStore")
	}
	if got.BuildUpdateRequestedAt != nil {
		t.Fatalf("refused restart must clear the local marker, got %v", *got.BuildUpdateRequestedAt)
	}
}

// ── B2a: fakes for new deps ──────────────────────────────────────────────────

type fakeFileOps struct {
	entries        []clustersvc.FileEntry
	content        []byte
	listErr        error
	readErr        error
	writeErr       error
	deleteErr      error
	writeStreamErr error
	openErr        error

	writtenServerID string
	writtenPath     string
	writtenContent  []byte
	createErr       error
	createdServerID string
	createdPath     string
	createdContent  []byte
	deletedServerID string
	deletedPath     string

	// WriteStream tracking
	writeStreamServerID string
	writeStreamPath     string
	writeStreamData     []byte
	writeStreamCap      int64

	renameErr error
	mkdirErr  error
	copyErr   error

	statRes  clustersvc.StatResult
	statErr  error
	statPath string
}

func (f *fakeFileOps) List(_ string, _ string) ([]clustersvc.FileEntry, error) {
	return f.entries, f.listErr
}
func (f *fakeFileOps) Read(_ string, _ string) ([]byte, bool, error) {
	return f.content, false, f.readErr
}
func (f *fakeFileOps) Write(serverID, path string, content []byte) error {
	f.writtenServerID = serverID
	f.writtenPath = path
	f.writtenContent = content
	return f.writeErr
}
func (f *fakeFileOps) Create(serverID, path string, content []byte) error {
	f.createdServerID = serverID
	f.createdPath = path
	f.createdContent = content
	return f.createErr
}
func (f *fakeFileOps) Delete(serverID, path string) error {
	f.deletedServerID = serverID
	f.deletedPath = path
	return f.deleteErr
}
func (f *fakeFileOps) WriteStream(serverID, path string, r io.Reader, capBytes, expectedSize int64) (int64, error) {
	f.writeStreamServerID = serverID
	f.writeStreamPath = path
	f.writeStreamCap = capBytes
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	f.writeStreamData = data
	if f.writeStreamErr != nil {
		return 0, f.writeStreamErr
	}
	if expectedSize > 0 && int64(len(data)) != expectedSize {
		return 0, files.ErrIncompleteUpload
	}
	return int64(len(data)), nil
}

func (f *fakeFileOps) Open(_ string, _ string) (io.ReadCloser, int64, error) {
	if f.openErr != nil {
		return nil, 0, f.openErr
	}
	r := io.NopCloser(bytes.NewReader(f.content))
	return r, int64(len(f.content)), nil
}

func (f *fakeFileOps) Rename(_, _, _ string) error                 { return f.renameErr }
func (f *fakeFileOps) Mkdir(_, _ string) error                     { return f.mkdirErr }
func (f *fakeFileOps) Copy(_, _, _ string, _ int64) (int64, error) { return 0, f.copyErr }

func (f *fakeFileOps) Stat(_ string, path string) (clustersvc.StatResult, error) {
	f.statPath = path
	return f.statRes, f.statErr
}

type fakeConsoleOp struct {
	output string
	err    error
	called []struct{ gameAddr, command string }
}

func (f *fakeConsoleOp) Run(_ context.Context, gameAddr, command string) (string, error) {
	f.called = append(f.called, struct{ gameAddr, command string }{gameAddr, command})
	return f.output, f.err
}

type fakeBackupOps struct {
	created       clustersvc.BackupInfo
	createdKind   string // the kind the last Create carried
	createErr     error
	createdFile   clustersvc.BackupInfo // CreateFile's own return, deliberately distinct from `created` so tests can prove which method the handler called
	createFileErr error
	listed        []clustersvc.BackupInfo
	listErr       error
	restoreErr    error
	deleteErr     error

	restoredBackupID string
	deletedBackupID  string

	// Open/DownloadBackup
	openData []byte
	openErr  error

	// ImportArchive
	importErr        error
	importedServerID string
	importedPath     string
	importedContent  []byte

	// ImportNodeArchive — the TRUSTED node-to-node import (server move).
	nodeImportErr        error
	nodeImportedServerID string
	nodeImportedContent  []byte

	// StageArchive / CommitStaged / DiscardStaged — a world import in two
	// phases (R-N4 B7b).
	stageErr, commitErr, discardErr error
	stagedServerID                  string
	stagedContent                   []byte
	committed, discarded            []string

	// ImportBackupArchive
	importBackupErr        error
	importedBackupServerID string
	importedBackupID       string
	importedBackupPath     string
	importedBackupContent  []byte

	// rekeyed records every RekeyServer call as "old->new" (ADR-0083, I1).
	rekeyed []string
	// forgotten records every ForgetServer call (orphan-guard review, M-4).
	forgotten []string
}

func (f *fakeBackupOps) RekeyServer(oldID, newID string) {
	f.rekeyed = append(f.rekeyed, oldID+"->"+newID)
}

func (f *fakeBackupOps) ForgetServer(serverID string) {
	f.forgotten = append(f.forgotten, serverID)
}

func (f *fakeBackupOps) Create(_ context.Context, _, kind string) (clustersvc.BackupInfo, error) {
	f.createdKind = kind
	return f.created, f.createErr
}
func (f *fakeBackupOps) CreateFile(_ context.Context, _ string) (clustersvc.BackupInfo, error) {
	return f.createdFile, f.createFileErr
}
func (f *fakeBackupOps) List(_ context.Context, _ string) ([]clustersvc.BackupInfo, error) {
	return f.listed, f.listErr
}
func (f *fakeBackupOps) Restore(_ context.Context, serverID, backupID string) error {
	f.restoredBackupID = backupID
	return f.restoreErr
}
func (f *fakeBackupOps) Delete(_ context.Context, serverID, backupID string) error {
	f.deletedBackupID = backupID
	return f.deleteErr
}
func (f *fakeBackupOps) Open(_ context.Context, _, _ string) (io.ReadCloser, int64, error) {
	if f.openErr != nil {
		return nil, 0, f.openErr
	}
	r := io.NopCloser(bytes.NewReader(f.openData))
	return r, int64(len(f.openData)), nil
}
func (f *fakeBackupOps) ImportArchive(_ context.Context, serverID, archivePath string) error {
	f.importedServerID = serverID
	f.importedPath = archivePath
	// Read and preserve the temp file content for test assertions (the temp file
	// is removed by the handler's defer after ImportArchive returns).
	if f.importErr == nil {
		data, err := os.ReadFile(archivePath)
		if err == nil {
			f.importedContent = data
		}
	}
	return f.importErr
}
func (f *fakeBackupOps) ImportNodeArchive(_ context.Context, serverID, archivePath string) error {
	f.nodeImportedServerID = serverID
	if f.nodeImportErr == nil {
		if data, err := os.ReadFile(archivePath); err == nil {
			f.nodeImportedContent = data
		}
	}
	return f.nodeImportErr
}
func (f *fakeBackupOps) StageArchive(_ context.Context, serverID, archivePath string) error {
	f.stagedServerID = serverID
	if data, err := os.ReadFile(archivePath); err == nil {
		f.stagedContent = data
	}
	return f.stageErr
}
func (f *fakeBackupOps) CommitStaged(_ context.Context, serverID string) error {
	f.committed = append(f.committed, serverID)
	return f.commitErr
}
func (f *fakeBackupOps) DiscardStaged(_ context.Context, serverID string) error {
	f.discarded = append(f.discarded, serverID)
	return f.discardErr
}
func (f *fakeBackupOps) ImportBackupArchive(_ context.Context, serverID, backupID, archivePath string) error {
	f.importedBackupServerID = serverID
	f.importedBackupID = backupID
	f.importedBackupPath = archivePath
	// Read and preserve the temp file content for test assertions (the temp file
	// is removed by the handler's defer after ImportBackupArchive returns).
	if f.importBackupErr == nil {
		data, err := os.ReadFile(archivePath)
		if err == nil {
			f.importedBackupContent = data
		}
	}
	return f.importBackupErr
}

// ExtractArchive is a compile-time-only stub: no test in this file drives
// NodeServer.ExtractArchive through fakeBackupOps (extract_test.go's narrower
// fakeExtractOps covers that RPC) — this exists purely so *fakeBackupOps keeps
// satisfying clustersvc.BackupOps now that the interface has grown the method.
func (f *fakeBackupOps) ExtractArchive(_ context.Context, _, _, _ string, _ int64, _ int) (backup.Extracted, error) {
	return backup.Extracted{}, nil
}

type fakeInstallOp struct {
	started bool
}

func (f *fakeInstallOp) Begin(_ store.Server) bool {
	return f.started
}

// helper to build a NodeServer with B2a deps
func newSrvWithDeps(ctrl *fakeController, prov *fakeProvisioner, files clustersvc.FileOps, console clustersvc.ConsoleOp, backups clustersvc.BackupOps, installer clustersvc.InstallOp) *clustersvc.NodeServer {
	as := clustersvc.NewAgentStore()
	return clustersvc.NewNodeServer(ctrl, prov, as,
		clustersvc.WithFileOps(files),
		clustersvc.WithConsoleOp(console),
		clustersvc.WithBackupOps(backups),
		clustersvc.WithInstallOp(installer),
	)
}

// ── B2a: Tests ───────────────────────────────────────────────────────────────

func TestNodeServer_ListFiles_DelegatesToFileOps(t *testing.T) {
	entries := []clustersvc.FileEntry{
		{Name: "server.properties", IsDir: false, Size: 1024},
		{Name: "world", IsDir: true, Size: 0},
	}
	fakeFiles := &fakeFileOps{entries: entries}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	resp, err := srv.ListFiles(context.Background(), &clusterv1.FilesListRequest{
		ServerId: "s1",
		Path:     ".",
	})
	if err != nil {
		t.Fatalf("ListFiles: unexpected error: %v", err)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("ListFiles: got %d entries, want 2", len(resp.Entries))
	}
	if resp.Entries[0].Name != "server.properties" {
		t.Errorf("ListFiles: entry[0].Name = %q, want %q", resp.Entries[0].Name, "server.properties")
	}
	if !resp.Entries[1].IsDir {
		t.Errorf("ListFiles: entry[1].IsDir = false, want true")
	}
}

func TestNodeServer_ListFiles_NoFileOps_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.ListFiles(context.Background(), &clusterv1.FilesListRequest{ServerId: "s1", Path: "."})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", err)
	}
}

// --- Task 5: GetServerBuild ---

// TestNodeServer_GetServerBuild_DelegatesToProvisioner verifies the agent
// resolves the spec from the wire request (like StartAsync/Restart, not a
// bare id) and asks the provisioner what is on THIS node's disk — the
// control node cannot answer this, the disk is here.
func TestNodeServer_GetServerBuild_DelegatesToProvisioner(t *testing.T) {
	prov := &fakeProvisioner{installedBuild: "132", installedJar: "/data/paper-1.21.11-132.jar"}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)

	resp, err := srv.GetServerBuild(context.Background(), &clusterv1.StartRequest{
		Spec: &clusterv1.ServerSpec{Id: "s1", Type: "PAPER", Version: "1.21.11"},
	})
	if err != nil {
		t.Fatalf("GetServerBuild: unexpected error: %v", err)
	}
	if resp.Build != "132" || resp.Jar != "/data/paper-1.21.11-132.jar" {
		t.Fatalf("resp = %+v, want {132 /data/paper-1.21.11-132.jar}", resp)
	}
	if prov.installedJarSrv.ID != "s1" {
		t.Fatalf("prov.InstalledJar not called with the resolved spec, got %+v", prov.installedJarSrv)
	}
}

// TestNodeServer_GetServerBuild_UsesWireSpecNotStaleAgentStore is Task 5
// review Finding 1: UpdateServerVersion is a pure DB write that never pushes
// a spec to the agent (see api/service.go's PreStart-hook comment), so on a
// stopped server the agent's AgentStore entry can lag the DB's current
// version for days. If the handler re-resolved from n.store instead of the
// request, it would validate the on-disk manifest against a version the DB
// no longer agrees with. Prove the wire spec wins: AgentStore holds a
// DIFFERENT (older) version than the one carried on the wire.
func TestNodeServer_GetServerBuild_UsesWireSpecNotStaleAgentStore(t *testing.T) {
	prov := &fakeProvisioner{installedBuild: "132", installedJar: "/data/paper-1.21.11-132.jar"}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11"}) // stale
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)

	_, err := srv.GetServerBuild(context.Background(), &clusterv1.StartRequest{
		// The caller (control node) carries the CURRENT DB spec: 1.21.12.
		Spec: &clusterv1.ServerSpec{Id: "s1", Type: "PAPER", Version: "1.21.12"},
	})
	if err != nil {
		t.Fatalf("GetServerBuild: unexpected error: %v", err)
	}
	if prov.installedJarSrv.Version != "1.21.12" {
		t.Fatalf("InstalledJar validated against version %q, want 1.21.12 (wire spec) — the stale AgentStore entry won instead", prov.installedJarSrv.Version)
	}
}

func TestNodeServer_RunCommand_DelegatesToConsole(t *testing.T) {
	fakeConsole := &fakeConsoleOp{output: "pong"}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "cmd1", Addr: "127.0.0.1:25565"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithConsoleOp(fakeConsole),
	)

	resp, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{
		ServerId: "cmd1",
		Command:  "ping",
	})
	if err != nil {
		t.Fatalf("RunCommand: unexpected error: %v", err)
	}
	if resp.Output != "pong" {
		t.Errorf("RunCommand: output = %q, want %q", resp.Output, "pong")
	}
	if len(fakeConsole.called) != 1 {
		t.Fatalf("RunCommand: console not called once, got %d", len(fakeConsole.called))
	}
	if fakeConsole.called[0].command != "ping" {
		t.Errorf("RunCommand: command = %q, want %q", fakeConsole.called[0].command, "ping")
	}
}

func TestNodeServer_RunCommand_UnknownServer_ReturnsNotFound(t *testing.T) {
	fakeConsole := &fakeConsoleOp{}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithConsoleOp(fakeConsole),
	)

	_, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{ServerId: "missing", Command: "ping"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.NotFound {
		t.Errorf("expected NotFound, got %v", st.Code())
	}
}

func TestNodeServer_CreateBackup_ReturnsMetadata(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	fakeBackups := &fakeBackupOps{
		created: clustersvc.BackupInfo{
			ID:        "bkp1",
			ServerID:  "srv1",
			CreatedAt: now,
			SizeBytes: 4096,
		},
	}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, fakeBackups, nil)

	resp, err := srv.CreateBackup(context.Background(), &clusterv1.CreateBackupRequest{Id: "srv1", Kind: "preop"})
	if err != nil {
		t.Fatalf("CreateBackup: unexpected error: %v", err)
	}
	if fakeBackups.createdKind != "preop" {
		t.Errorf("CreateBackup: the node's backups saw kind %q, want preop (ADR-0102 §6)", fakeBackups.createdKind)
	}
	if resp.Id != "bkp1" {
		t.Errorf("CreateBackup: id = %q, want %q", resp.Id, "bkp1")
	}
	if resp.SizeBytes != 4096 {
		t.Errorf("CreateBackup: size_bytes = %d, want 4096", resp.SizeBytes)
	}
	if resp.CreatedAtUnix != now.Unix() {
		t.Errorf("CreateBackup: created_at_unix = %d, want %d", resp.CreatedAtUnix, now.Unix())
	}
}

// TestNodeServer_CreateTransferSnapshot_UsesCreateFileNotCreate is task-6
// review IMPORTANT finding 4: routing a server-move's transient transfer
// snapshot through the customer-backup-persisting Create (which also prunes
// retention) can delete the customer's oldest REAL backup on a server
// already at its retention limit. CreateTransferSnapshot must call
// BackupOps.CreateFile — a distinct primitive that neither persists nor
// prunes — never Create. `created` and `createdFile` are deliberately
// different values so a handler that (wrongly) called Create would be
// caught red-handed by this assertion.
func TestNodeServer_CreateTransferSnapshot_UsesCreateFileNotCreate(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	fakeBackups := &fakeBackupOps{
		created:     clustersvc.BackupInfo{ID: "customer-backup", ServerID: "srv1", CreatedAt: now, SizeBytes: 111},
		createdFile: clustersvc.BackupInfo{ID: "transfer-snap", ServerID: "srv1", CreatedAt: now, SizeBytes: 4096},
	}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, fakeBackups, nil)

	resp, err := srv.CreateTransferSnapshot(context.Background(), &clusterv1.IdRequest{Id: "srv1"})
	if err != nil {
		t.Fatalf("CreateTransferSnapshot: unexpected error: %v", err)
	}
	if resp.Id != "transfer-snap" {
		t.Fatalf("CreateTransferSnapshot: id = %q, want %q — handler must call CreateFile, not Create", resp.Id, "transfer-snap")
	}
	if resp.SizeBytes != 4096 {
		t.Errorf("CreateTransferSnapshot: size_bytes = %d, want 4096", resp.SizeBytes)
	}
}

func TestNodeServer_CreateTransferSnapshot_NoBackups_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.CreateTransferSnapshot(context.Background(), &clusterv1.IdRequest{Id: "srv1"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", st.Code())
	}
}

func TestNodeServer_BeginInstall_ReturnsStarted(t *testing.T) {
	fakeInstall := &fakeInstallOp{started: true}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "ins1", Container: "mc_ins1", RamMB: 4096, ModpackPlatform: "modrinth"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithInstallOp(fakeInstall),
	)

	resp, err := srv.BeginInstall(context.Background(), &clusterv1.StartRequest{
		Spec: &clusterv1.ServerSpec{
			Id:              "ins1",
			Container:       "mc_ins1",
			RamMb:           4096,
			ModpackPlatform: "modrinth",
		},
	})
	if err != nil {
		t.Fatalf("BeginInstall: unexpected error: %v", err)
	}
	if !resp.Started {
		t.Errorf("BeginInstall: started = false, want true")
	}
}

func TestNodeServer_BeginInstall_AlreadyRunning_ReturnsFalse(t *testing.T) {
	fakeInstall := &fakeInstallOp{started: false}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "ins2", Container: "mc_ins2", RamMB: 4096, ModpackPlatform: "modrinth"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithInstallOp(fakeInstall),
	)

	resp, err := srv.BeginInstall(context.Background(), &clusterv1.StartRequest{
		Spec: &clusterv1.ServerSpec{Id: "ins2", Container: "mc_ins2", RamMb: 4096, ModpackPlatform: "modrinth"},
	})
	if err != nil {
		t.Fatalf("BeginInstall: unexpected error: %v", err)
	}
	if resp.Started {
		t.Errorf("BeginInstall: started = true, want false")
	}
}

// recordingInstallOp keeps the spec the installer was handed.
type recordingInstallOp struct{ got store.Server }

func (r *recordingInstallOp) Begin(srv store.Server) bool { r.got = srv; return true }

// The installer builds its SETUP_ONLY and runnable containers on srv.Addr, so it
// must get the port this agent bound, not the (possibly stale) DB addr the wire
// spec carries — otherwise the install container lands on a port another server
// may hold, and the runnable one on a port the readiness probe never dials.
func TestNodeServer_BeginInstall_UsesBoundAddr(t *testing.T) {
	inst := &recordingInstallOp{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "ins3", Container: "mc_ins3", Addr: "127.0.0.1:25710"})
	as.SetAddr("ins3", "127.0.0.1:25712")
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as, clustersvc.WithInstallOp(inst))

	if _, err := srv.BeginInstall(context.Background(), &clusterv1.StartRequest{
		Spec: &clusterv1.ServerSpec{Id: "ins3", Container: "mc_ins3", Addr: "127.0.0.1:25710", ModpackPlatform: "curseforge"},
	}); err != nil {
		t.Fatalf("BeginInstall: %v", err)
	}
	if inst.got.Addr != "127.0.0.1:25712" {
		t.Fatalf("installer got addr %q, want the bound 127.0.0.1:25712", inst.got.Addr)
	}
}

func TestNodeServer_ListBackups_ReturnsList(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	fakeBackups := &fakeBackupOps{
		listed: []clustersvc.BackupInfo{
			{ID: "b1", ServerID: "srv1", CreatedAt: now, SizeBytes: 100},
			{ID: "b2", ServerID: "srv1", CreatedAt: now.Add(-time.Hour), SizeBytes: 200},
		},
	}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, fakeBackups, nil)

	resp, err := srv.ListBackups(context.Background(), &clusterv1.IdRequest{Id: "srv1"})
	if err != nil {
		t.Fatalf("ListBackups: unexpected error: %v", err)
	}
	if len(resp.Backups) != 2 {
		t.Fatalf("ListBackups: got %d, want 2", len(resp.Backups))
	}
	if resp.Backups[0].Id != "b1" {
		t.Errorf("ListBackups[0].Id = %q, want %q", resp.Backups[0].Id, "b1")
	}
}

func TestNodeServer_RestoreBackup_Delegates(t *testing.T) {
	fakeBackups := &fakeBackupOps{}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, fakeBackups, nil)

	_, err := srv.RestoreBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "srv1", BackupId: "bkp1"})
	if err != nil {
		t.Fatalf("RestoreBackup: unexpected error: %v", err)
	}
	if fakeBackups.restoredBackupID != "bkp1" {
		t.Errorf("RestoreBackup: backupID = %q, want %q", fakeBackups.restoredBackupID, "bkp1")
	}
}

func TestNodeServer_DeleteBackup_Delegates(t *testing.T) {
	fakeBackups := &fakeBackupOps{}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, fakeBackups, nil)

	_, err := srv.DeleteBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "srv1", BackupId: "bkp2"})
	if err != nil {
		t.Fatalf("DeleteBackup: unexpected error: %v", err)
	}
	if fakeBackups.deletedBackupID != "bkp2" {
		t.Errorf("DeleteBackup: backupID = %q, want %q", fakeBackups.deletedBackupID, "bkp2")
	}
}

func TestNodeServer_WriteFile_Delegates(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.WriteFile(context.Background(), &clusterv1.WriteFileRequest{
		ServerId: "s1",
		Path:     "server.properties",
		Content:  []byte("motd=hello"),
	})
	if err != nil {
		t.Fatalf("WriteFile: unexpected error: %v", err)
	}
	if fakeFiles.writtenServerID != "s1" {
		t.Errorf("WriteFile: serverID = %q, want %q", fakeFiles.writtenServerID, "s1")
	}
	if string(fakeFiles.writtenContent) != "motd=hello" {
		t.Errorf("WriteFile: content = %q, want %q", fakeFiles.writtenContent, "motd=hello")
	}
}

func TestNodeServer_CreateFile_Delegates(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.CreateFile(context.Background(), &clusterv1.CreateFileRequest{
		ServerId: "s1",
		Path:     "new.txt",
		Content:  []byte("fresh"),
	})
	if err != nil {
		t.Fatalf("CreateFile: unexpected error: %v", err)
	}
	if fakeFiles.createdServerID != "s1" {
		t.Errorf("CreateFile: serverID = %q, want %q", fakeFiles.createdServerID, "s1")
	}
	if fakeFiles.createdPath != "new.txt" {
		t.Errorf("CreateFile: path = %q, want %q", fakeFiles.createdPath, "new.txt")
	}
	if string(fakeFiles.createdContent) != "fresh" {
		t.Errorf("CreateFile: content = %q, want %q", fakeFiles.createdContent, "fresh")
	}
}

func TestNodeServer_CreateFile_NoFileOps_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.CreateFile(context.Background(), &clusterv1.CreateFileRequest{ServerId: "s1", Path: "new.txt"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", err)
	}
}

// TestNodeServer_CreateFile_ErrDestinationExists_MapsToAlreadyExists is the
// whole reason CreateFile goes through fileOpStatus instead of a bare
// Internal wrap like WriteFile: files.ErrDestinationExists (the store's
// exclusive-create refusal, S2b-2c Task 1) must cross the cluster hop as
// AlreadyExists, not fall into fileOpStatus's default Internal branch —
// mirrors TestNodeServer_CopyFile_ErrDestinationExists_MapsToAlreadyExists
// and TestNodeServer_RenameFile_ErrDestinationExists_MapsToAlreadyExists
// above for the same collision-shape reasoning.
func TestNodeServer_CreateFile_ErrDestinationExists_MapsToAlreadyExists(t *testing.T) {
	fakeFiles := &fakeFileOps{createErr: files.ErrDestinationExists}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.CreateFile(context.Background(), &clusterv1.CreateFileRequest{
		ServerId: "s1", Path: "taken.txt", Content: []byte("x"),
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.AlreadyExists {
		t.Errorf("CreateFile ErrDestinationExists: got code %v, want AlreadyExists", got)
	}
}

func TestNodeServer_DeleteFile_Delegates(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.DeleteFile(context.Background(), &clusterv1.FileRefRequest{
		ServerId: "s1",
		Path:     "logs/old.log",
	})
	if err != nil {
		t.Fatalf("DeleteFile: unexpected error: %v", err)
	}
	if fakeFiles.deletedPath != "logs/old.log" {
		t.Errorf("DeleteFile: path = %q, want %q", fakeFiles.deletedPath, "logs/old.log")
	}
}

func TestNodeServer_ReadFile_Delegates(t *testing.T) {
	fakeFiles := &fakeFileOps{content: []byte("hello world")}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	resp, err := srv.ReadFile(context.Background(), &clusterv1.FileRefRequest{
		ServerId: "s1",
		Path:     "server.properties",
	})
	if err != nil {
		t.Fatalf("ReadFile: unexpected error: %v", err)
	}
	if string(resp.Content) != "hello world" {
		t.Errorf("ReadFile: content = %q, want %q", resp.Content, "hello world")
	}
	if resp.Truncated {
		t.Errorf("ReadFile: truncated = true, want false")
	}
}

func TestNodeServer_RunCommand_NoConsole_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "nc1", Addr: "127.0.0.1:25565"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{ServerId: "nc1", Command: "ping"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", st.Code())
	}
}

// fakeConsolePipeOp is ConsolePipeOp's test double, mirroring fakeConsoleOp's
// shape (a `called` slice of the args each SendToConsole call carried).
type fakeConsolePipeOp struct {
	err    error
	called []struct{ name, cmd string }
}

func (f *fakeConsolePipeOp) SendToConsole(_ context.Context, name, cmd string) error {
	f.called = append(f.called, struct{ name, cmd string }{name, cmd})
	return f.err
}

// Container is deliberately NOT "mc_"+ServerId here: the handler's fallback
// (rec.Container == "" -> "mc_"+serverID) must never be the only reason this
// test passes — a handler that ignored rec.Container entirely and always
// used the ID-derived name would still produce "mc_s1" and pass silently if
// the fixture used the coincidentally-matching name (review finding on this
// task: all four original fixtures used Container: "mc_s1" with
// ServerId: "s1", so both branches produced the same string).
func TestNodeServer_RunCommand_PreferConsole_UsesPipe(t *testing.T) {
	fakeConsole := &fakeConsoleOp{output: "rcon output"}
	fakePipe := &fakeConsolePipeOp{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "custom-name", Addr: "127.0.0.1:25565"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithConsoleOp(fakeConsole),
		clustersvc.WithConsolePipeOp(fakePipe),
	)

	resp, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{
		ServerId:      "s1",
		Command:       "lp info",
		PreferConsole: true,
	})
	if err != nil {
		t.Fatalf("RunCommand: unexpected error: %v", err)
	}
	if resp.Delivery != "console" {
		t.Errorf("Delivery = %q, want %q", resp.Delivery, "console")
	}
	if resp.Output != "" {
		t.Errorf("Output = %q, want empty on the console path", resp.Output)
	}
	if len(fakePipe.called) != 1 || fakePipe.called[0].name != "custom-name" || fakePipe.called[0].cmd != "lp info" {
		t.Errorf("SendToConsole calls = %+v, want one call (custom-name, lp info) — the record's own Container, not an ID-derived guess", fakePipe.called)
	}
	if len(fakeConsole.called) != 0 {
		t.Errorf("RCON console.Run called %d times, want 0 — the pipe delivered", len(fakeConsole.called))
	}
}

// TestNodeServer_RunCommand_PreferConsole_OtherPipeErrorSurfacesAsInternal
// proves the errors.Is(err, lifecycle.ErrConsoleUnsupported) gate in
// RunCommand actually gates: an unrelated pipe error must surface as
// codes.Internal, not fall through to RCON like ErrConsoleUnsupported does.
// A mutation deleting that guard (falling through unconditionally on any
// pipe error) would make this test fail while the other three PreferConsole
// tests keep passing, since none of them supplies a non-sentinel error.
func TestNodeServer_RunCommand_PreferConsole_OtherPipeErrorSurfacesAsInternal(t *testing.T) {
	fakeConsole := &fakeConsoleOp{output: "rcon output"}
	fakePipe := &fakeConsolePipeOp{err: errors.New("boom")}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithConsoleOp(fakeConsole),
		clustersvc.WithConsolePipeOp(fakePipe),
	)

	_, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{
		ServerId:      "s1",
		Command:       "lp info",
		PreferConsole: true,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if status.Code(err) != codes.Internal {
		t.Errorf("status code = %v, want %v", status.Code(err), codes.Internal)
	}
	if len(fakeConsole.called) != 0 {
		t.Errorf("RCON console.Run called %d times, want 0 — an unrecognized pipe error must not fall through to RCON", len(fakeConsole.called))
	}
}

func TestNodeServer_RunCommand_PreferConsole_FallsBackToRCONWhenUnsupported(t *testing.T) {
	fakeConsole := &fakeConsoleOp{output: "rcon output"}
	fakePipe := &fakeConsolePipeOp{err: lifecycle.ErrConsoleUnsupported}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithConsoleOp(fakeConsole),
		clustersvc.WithConsolePipeOp(fakePipe),
	)

	resp, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{
		ServerId:      "s1",
		Command:       "list",
		PreferConsole: true,
	})
	if err != nil {
		t.Fatalf("RunCommand: unexpected error: %v", err)
	}
	if resp.Delivery != "rcon" || resp.Output != "rcon output" {
		t.Errorf("got (output=%q, delivery=%q), want (output=%q, delivery=%q)", resp.Output, resp.Delivery, "rcon output", "rcon")
	}
}

func TestNodeServer_RunCommand_PreferConsole_NoPipeWired_StaysOnRCON(t *testing.T) {
	fakeConsole := &fakeConsoleOp{output: "rcon output"}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithConsoleOp(fakeConsole),
	)

	resp, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{
		ServerId:      "s1",
		Command:       "list",
		PreferConsole: true,
	})
	if err != nil {
		t.Fatalf("RunCommand: unexpected error: %v", err)
	}
	if resp.Delivery != "rcon" || resp.Output != "rcon output" {
		t.Errorf("got (output=%q, delivery=%q), want (output=%q, delivery=%q) — a node with no consolePipe dep must still answer", resp.Output, resp.Delivery, "rcon output", "rcon")
	}
}

func TestNodeServer_RunCommand_WithoutPreferConsole_StaysOnRCON(t *testing.T) {
	fakeConsole := &fakeConsoleOp{output: "rcon output"}
	fakePipe := &fakeConsolePipeOp{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithConsoleOp(fakeConsole),
		clustersvc.WithConsolePipeOp(fakePipe),
	)

	resp, err := srv.RunCommand(context.Background(), &clusterv1.RunCommandReq{ServerId: "s1", Command: "list"})
	if err != nil {
		t.Fatalf("RunCommand: unexpected error: %v", err)
	}
	if len(fakePipe.called) != 0 {
		t.Errorf("pipe used without prefer_console (calls=%+v) — machine callers must keep their synchronous reply", fakePipe.called)
	}
	if resp.Delivery != "rcon" {
		t.Errorf("Delivery = %q, want %q", resp.Delivery, "rcon")
	}
	if resp.Output != "rcon output" {
		t.Errorf("Output = %q, want %q", resp.Output, "rcon output")
	}
}

func TestNodeServer_CreateBackup_NoBackups_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.CreateBackup(context.Background(), &clusterv1.CreateBackupRequest{Id: "srv1"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", st.Code())
	}
}

func TestNodeServer_BeginInstall_NoInstaller_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.BeginInstall(context.Background(), &clusterv1.StartRequest{
		Spec: makeSpec("srv1"),
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", st.Code())
	}
}

// ── B2b: Streaming RPCs ───────────────────────────────────────────────────────

// fakeDownloadStream is a minimal grpc.ServerStreamingServer[FileChunk] for tests.
type fakeDownloadStream struct {
	ctx    context.Context
	chunks []*clusterv1.FileChunk
}

func (s *fakeDownloadStream) Send(c *clusterv1.FileChunk) error {
	s.chunks = append(s.chunks, c)
	return nil
}
func (s *fakeDownloadStream) Context() context.Context       { return s.ctx }
func (s *fakeDownloadStream) SetHeader(_ metadata.MD) error  { return nil }
func (s *fakeDownloadStream) SendHeader(_ metadata.MD) error { return nil }
func (s *fakeDownloadStream) SetTrailer(_ metadata.MD)       {}
func (s *fakeDownloadStream) SendMsg(_ any) error            { return nil }
func (s *fakeDownloadStream) RecvMsg(_ any) error            { return nil }

// fakeImportStream is a minimal grpc.ClientStreamingServer[WorldChunk, Empty].
type fakeImportStream struct {
	ctx    context.Context
	chunks []*clusterv1.WorldChunk
	pos    int
	closed *clusterv1.Empty
}

func (s *fakeImportStream) Recv() (*clusterv1.WorldChunk, error) {
	if s.pos >= len(s.chunks) {
		return nil, io.EOF
	}
	c := s.chunks[s.pos]
	s.pos++
	return c, nil
}
func (s *fakeImportStream) SendAndClose(e *clusterv1.Empty) error { s.closed = e; return nil }
func (s *fakeImportStream) Context() context.Context              { return s.ctx }
func (s *fakeImportStream) SetHeader(_ metadata.MD) error         { return nil }
func (s *fakeImportStream) SendHeader(_ metadata.MD) error        { return nil }
func (s *fakeImportStream) SetTrailer(_ metadata.MD)              {}
func (s *fakeImportStream) SendMsg(_ any) error                   { return nil }
func (s *fakeImportStream) RecvMsg(_ any) error                   { return nil }

// fakeImportServerDataStream is a minimal grpc.ClientStreamingServer[DataDirChunk, Empty].
type fakeImportServerDataStream struct {
	ctx    context.Context
	chunks []*clusterv1.DataDirChunk
	pos    int
	closed *clusterv1.Empty
}

func (s *fakeImportServerDataStream) Recv() (*clusterv1.DataDirChunk, error) {
	if s.pos >= len(s.chunks) {
		return nil, io.EOF
	}
	c := s.chunks[s.pos]
	s.pos++
	return c, nil
}
func (s *fakeImportServerDataStream) SendAndClose(e *clusterv1.Empty) error { s.closed = e; return nil }
func (s *fakeImportServerDataStream) Context() context.Context              { return s.ctx }
func (s *fakeImportServerDataStream) SetHeader(_ metadata.MD) error         { return nil }
func (s *fakeImportServerDataStream) SendHeader(_ metadata.MD) error        { return nil }
func (s *fakeImportServerDataStream) SetTrailer(_ metadata.MD)              {}
func (s *fakeImportServerDataStream) SendMsg(_ any) error                   { return nil }
func (s *fakeImportServerDataStream) RecvMsg(_ any) error                   { return nil }

// fakeUploadStream is a minimal grpc.ClientStreamingServer[UploadChunk, Empty].
type fakeUploadStream struct {
	ctx    context.Context
	chunks []*clusterv1.UploadChunk
	pos    int
	closed *clusterv1.Empty
}

func (s *fakeUploadStream) Recv() (*clusterv1.UploadChunk, error) {
	if s.pos >= len(s.chunks) {
		return nil, io.EOF
	}
	c := s.chunks[s.pos]
	s.pos++
	return c, nil
}
func (s *fakeUploadStream) SendAndClose(e *clusterv1.Empty) error { s.closed = e; return nil }
func (s *fakeUploadStream) Context() context.Context              { return s.ctx }
func (s *fakeUploadStream) SetHeader(_ metadata.MD) error         { return nil }
func (s *fakeUploadStream) SendHeader(_ metadata.MD) error        { return nil }
func (s *fakeUploadStream) SetTrailer(_ metadata.MD)              {}
func (s *fakeUploadStream) SendMsg(_ any) error                   { return nil }
func (s *fakeUploadStream) RecvMsg(_ any) error                   { return nil }

// fakeImportBackupStream is a minimal grpc.ClientStreamingServer[BackupChunk, Empty].
type fakeImportBackupStream struct {
	ctx    context.Context
	chunks []*clusterv1.BackupChunk
	pos    int
	closed *clusterv1.Empty
}

func (s *fakeImportBackupStream) Recv() (*clusterv1.BackupChunk, error) {
	if s.pos >= len(s.chunks) {
		return nil, io.EOF
	}
	c := s.chunks[s.pos]
	s.pos++
	return c, nil
}
func (s *fakeImportBackupStream) SendAndClose(e *clusterv1.Empty) error { s.closed = e; return nil }
func (s *fakeImportBackupStream) Context() context.Context              { return s.ctx }
func (s *fakeImportBackupStream) SetHeader(_ metadata.MD) error         { return nil }
func (s *fakeImportBackupStream) SendHeader(_ metadata.MD) error        { return nil }
func (s *fakeImportBackupStream) SetTrailer(_ metadata.MD)              {}
func (s *fakeImportBackupStream) SendMsg(_ any) error                   { return nil }
func (s *fakeImportBackupStream) RecvMsg(_ any) error                   { return nil }

// newImportBackupTestServer builds a NodeServer wired to a REAL backup.Manager
// rooted at dataRoot=dir, backupRoot=backupRoot (via the same NewAgentBackupOps
// production wiring cmd/controlplane/agent.go uses). Used by the ImportBackup
// tests so they verify archives actually land on disk and are visible via
// ListBackups/agentBackupStore's filesystem-scan fallback, not just that a
// fake was called with the right arguments.
//
// Named differently from e2e_test.go's newTestNodeServer(t, ctrl) — that name
// is already taken in this test package (package clustersvc_test) for a
// transport-level helper with an unrelated signature.
func newImportBackupTestServer(t *testing.T, dir, backupRoot string) *clustersvc.NodeServer {
	t.Helper()
	as := clustersvc.NewAgentStore()
	backups := clustersvc.NewAgentBackupOps(dir, backupRoot, 0, nil)
	return clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithBackupOps(backups),
		clustersvc.WithTmpDir(filepath.Join(dir, ".tmp")),
	)
}

// sendImportBackup drives NodeServer.ImportBackup with a well-formed stream:
// a BackupImportHeader(serverID, backupID) frame followed by one data frame
// carrying payload.
func sendImportBackup(t *testing.T, n *clustersvc.NodeServer, serverID, backupID string, payload []byte) error {
	t.Helper()
	stream := &fakeImportBackupStream{
		ctx: context.Background(),
		chunks: []*clusterv1.BackupChunk{
			{Msg: &clusterv1.BackupChunk_Header{Header: &clusterv1.BackupImportHeader{ServerId: serverID, BackupId: backupID}}},
			{Msg: &clusterv1.BackupChunk_Data{Data: payload}},
		},
	}
	return n.ImportBackup(stream)
}

// sendImportBackupRaw drives NodeServer.ImportBackup with chunks that skip
// the header frame, to exercise the "no header" rejection path.
func sendImportBackupRaw(t *testing.T, n *clustersvc.NodeServer, payload []byte) error {
	t.Helper()
	stream := &fakeImportBackupStream{
		ctx: context.Background(),
		chunks: []*clusterv1.BackupChunk{
			{Msg: &clusterv1.BackupChunk_Data{Data: payload}},
		},
	}
	return n.ImportBackup(stream)
}

// newStreamSrv builds a NodeServer with B2b deps and a temp dir.
func newStreamSrv(t *testing.T, fakeFiles *fakeFileOps, fakeBackups *fakeBackupOps) *clustersvc.NodeServer {
	t.Helper()
	tmp := t.TempDir()
	as := clustersvc.NewAgentStore()
	opts := []clustersvc.Option{
		clustersvc.WithTmpDir(tmp),
	}
	if fakeFiles != nil {
		opts = append(opts, clustersvc.WithFileOps(fakeFiles))
	}
	if fakeBackups != nil {
		opts = append(opts, clustersvc.WithBackupOps(fakeBackups))
	}
	return clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as, opts...)
}

func TestNodeServer_DownloadBackup_SendsChunks(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 300<<10) // 300 KiB → at least 2 chunks
	fakeBackups := &fakeBackupOps{openData: data}
	srv := newStreamSrv(t, nil, fakeBackups)

	stream := &fakeDownloadStream{ctx: context.Background()}
	err := srv.DownloadBackup(&clusterv1.BackupRefRequest{ServerId: "s1", BackupId: "b1"}, stream)
	if err != nil {
		t.Fatalf("DownloadBackup: unexpected error: %v", err)
	}
	if len(stream.chunks) < 2 {
		t.Errorf("expected ≥2 chunks for 300 KiB, got %d", len(stream.chunks))
	}
	// Reassemble and compare.
	var got []byte
	for _, c := range stream.chunks {
		got = append(got, c.Data...)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("reassembled data mismatch: got %d bytes, want %d", len(got), len(data))
	}
}

func TestNodeServer_DownloadBackup_NotFound(t *testing.T) {
	fakeBackups := &fakeBackupOps{openErr: backup.ErrNotFound}
	srv := newStreamSrv(t, nil, fakeBackups)

	stream := &fakeDownloadStream{ctx: context.Background()}
	err := srv.DownloadBackup(&clusterv1.BackupRefRequest{ServerId: "s1", BackupId: "missing"}, stream)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.NotFound {
		t.Errorf("expected NotFound, got %v", st.Code())
	}
}

func TestNodeServer_DownloadBackup_NoBackups_Unimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)
	stream := &fakeDownloadStream{ctx: context.Background()}
	err := srv.DownloadBackup(&clusterv1.BackupRefRequest{ServerId: "s1", BackupId: "b1"}, stream)
	st, _ := status.FromError(err)
	if st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", st.Code())
	}
}

// ── DownloadFile ─────────────────────────────────────────────────────────────

func TestNodeServer_DownloadFile_SendsChunks(t *testing.T) {
	data := bytes.Repeat([]byte("y"), 300<<10) // 300 KiB → at least 2 chunks
	fakeFiles := &fakeFileOps{content: data}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeDownloadStream{ctx: context.Background()}
	err := srv.DownloadFile(&clusterv1.FileRefRequest{ServerId: "s1", Path: "logs/latest.log"}, stream)
	if err != nil {
		t.Fatalf("DownloadFile: unexpected error: %v", err)
	}
	if len(stream.chunks) < 2 {
		t.Errorf("expected ≥2 chunks for 300 KiB, got %d", len(stream.chunks))
	}
	var got []byte
	for _, c := range stream.chunks {
		got = append(got, c.Data...)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("reassembled data mismatch: got %d bytes, want %d", len(got), len(data))
	}
}

func TestNodeServer_DownloadFile_NotFound(t *testing.T) {
	fakeFiles := &fakeFileOps{openErr: os.ErrNotExist}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeDownloadStream{ctx: context.Background()}
	err := srv.DownloadFile(&clusterv1.FileRefRequest{ServerId: "s1", Path: "missing.txt"}, stream)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.NotFound {
		t.Errorf("expected NotFound, got %v", st.Code())
	}
}

func TestNodeServer_DownloadFile_InvalidPath(t *testing.T) {
	fakeFiles := &fakeFileOps{openErr: files.ErrInvalidPath}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeDownloadStream{ctx: context.Background()}
	err := srv.DownloadFile(&clusterv1.FileRefRequest{ServerId: "s1", Path: "../../etc/passwd"}, stream)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.InvalidArgument {
		t.Errorf("expected InvalidArgument, got %v", st.Code())
	}
}

func TestNodeServer_DownloadFile_NoFiles_Unimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)
	stream := &fakeDownloadStream{ctx: context.Background()}
	err := srv.DownloadFile(&clusterv1.FileRefRequest{ServerId: "s1", Path: "server.properties"}, stream)
	st, _ := status.FromError(err)
	if st.Code() != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", st.Code())
	}
}

func TestNodeServer_ImportWorld_SpoolsAndCallsImport(t *testing.T) {
	chunk1 := []byte("hello ")
	chunk2 := []byte("world!")
	fakeBackups := &fakeBackupOps{}
	srv := newStreamSrv(t, nil, fakeBackups)

	stream := &fakeImportStream{
		ctx: context.Background(),
		chunks: []*clusterv1.WorldChunk{
			{Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: "srv1"}}},
			{Msg: &clusterv1.WorldChunk_Data{Data: chunk1}},
			{Msg: &clusterv1.WorldChunk_Data{Data: chunk2}},
		},
	}
	err := srv.ImportWorld(stream)
	if err != nil {
		t.Fatalf("ImportWorld: unexpected error: %v", err)
	}
	if stream.closed == nil {
		t.Fatal("ImportWorld: SendAndClose not called")
	}
	if fakeBackups.importedServerID != "srv1" {
		t.Errorf("importedServerID = %q, want %q", fakeBackups.importedServerID, "srv1")
	}
	// Verify temp file contents == concatenated chunks (fakeBackupOps.ImportArchive
	// reads the content before the handler's defer removes the file).
	want := append(chunk1, chunk2...)
	if !bytes.Equal(fakeBackups.importedContent, want) {
		t.Errorf("imported content = %q, want %q", fakeBackups.importedContent, want)
	}
}

func TestNodeServer_ImportWorld_RequiresHeaderFirst(t *testing.T) {
	fakeBackups := &fakeBackupOps{}
	srv := newStreamSrv(t, nil, fakeBackups)

	stream := &fakeImportStream{
		ctx: context.Background(),
		chunks: []*clusterv1.WorldChunk{
			{Msg: &clusterv1.WorldChunk_Data{Data: []byte("oops")}}, // data before header
		},
	}
	err := srv.ImportWorld(stream)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.InvalidArgument {
		t.Errorf("expected InvalidArgument, got %v", st.Code())
	}
}

func TestNodeServer_ImportWorld_CapEnforced(t *testing.T) {
	fakeBackups := &fakeBackupOps{}
	srv := newStreamSrv(t, nil, fakeBackups)

	// Send 513 MiB of data
	bigChunk := make([]byte, 1<<20)
	chunks := []*clusterv1.WorldChunk{
		{Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: "s1"}}},
	}
	for i := 0; i < 513; i++ {
		chunks = append(chunks, &clusterv1.WorldChunk{Msg: &clusterv1.WorldChunk_Data{Data: bigChunk}})
	}
	stream := &fakeImportStream{ctx: context.Background(), chunks: chunks}
	err := srv.ImportWorld(stream)
	if err == nil {
		t.Fatal("expected ResourceExhausted error")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.ResourceExhausted {
		t.Errorf("expected ResourceExhausted, got %v", st.Code())
	}
}

func TestNodeServer_ImportWorld_ErrBadArchive_MapsToInvalidArgument(t *testing.T) {
	fakeBackups := &fakeBackupOps{importErr: backup.ErrBadArchive}
	srv := newStreamSrv(t, nil, fakeBackups)

	stream := &fakeImportStream{
		ctx: context.Background(),
		chunks: []*clusterv1.WorldChunk{
			{Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: "s1"}}},
			{Msg: &clusterv1.WorldChunk_Data{Data: []byte("bad")}},
		},
	}
	err := srv.ImportWorld(stream)
	st, _ := status.FromError(err)
	if st.Code() != codes.InvalidArgument {
		t.Errorf("ErrBadArchive: expected InvalidArgument, got %v", st.Code())
	}
}

// Импортированный архив должен появиться в backupRoot ноды и быть видимым
// через ListBackups — иначе после переезда история снапшотов есть в БД,
// но её нечем восстановить.
func TestImportBackupWritesArchiveIntoBackupRoot(t *testing.T) {
	dir := t.TempDir()
	backupRoot := filepath.Join(dir, "backups")
	n := newImportBackupTestServer(t, dir, backupRoot)

	payload := []byte("fake-archive-bytes")
	if err := sendImportBackup(t, n, "s1", "bk1", payload); err != nil {
		t.Fatalf("ImportBackup: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(backupRoot, "s1", "bk1.tar.gz"))
	if err != nil {
		t.Fatalf("archive not written: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("archive content mismatch: got %q", got)
	}

	// ImportBackupArchive never inserts a store row (it only places bytes on
	// disk — the central backups row already exists and survives the node
	// change on its own), so this backup is ONLY visible via
	// agentBackupStore's filesystem-scan fallback. Asserting through the real
	// ListBackups RPC (not just os.ReadFile) is what actually proves that
	// fallback resolves the imported archive after a move — a stat alone
	// would miss a scan-fallback regression entirely.
	list, err := n.ListBackups(context.Background(), &clusterv1.IdRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(list.Backups) != 1 || list.Backups[0].Id != "bk1" {
		t.Fatalf("ListBackups(s1) = %+v, want exactly one backup with id bk1", list.Backups)
	}
}

// Поток без заголовка — ошибка, а не молчаливая запись в случайный путь.
func TestImportBackupRejectsStreamWithoutHeader(t *testing.T) {
	dir := t.TempDir()
	n := newImportBackupTestServer(t, dir, filepath.Join(dir, "backups"))
	err := sendImportBackupRaw(t, n, []byte("no header"))
	if err == nil {
		t.Fatal("want InvalidArgument for a headerless stream")
	}
	// A plain "err != nil" would also pass before ImportBackup is implemented
	// (it currently returns Unimplemented) — pin the exact code so this test
	// actually proves the RIGHT rejection reason once implemented.
	if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", st.Code())
	}
}

// A stream that closes without sending ANY frame (not even a wrong-shaped
// one) must be rejected the same way as a stream whose first frame isn't a
// header — InvalidArgument, not Internal. Before this was fixed, a completely
// empty stream fell through to the generic "recv header" Internal branch,
// mischaracterizing a client-attributable empty request as a server bug.
func TestImportBackupRejectsCompletelyEmptyStream(t *testing.T) {
	dir := t.TempDir()
	n := newImportBackupTestServer(t, dir, filepath.Join(dir, "backups"))
	stream := &fakeImportBackupStream{ctx: context.Background()} // zero chunks at all
	err := n.ImportBackup(stream)
	if err == nil {
		t.Fatal("want InvalidArgument for a completely empty stream")
	}
	if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", st.Code())
	}
}

// Пустой server_id в заголовке — InvalidArgument, не молчаливая запись.
func TestImportBackupRejectsEmptyServerID(t *testing.T) {
	dir := t.TempDir()
	n := newImportBackupTestServer(t, dir, filepath.Join(dir, "backups"))
	stream := &fakeImportBackupStream{
		ctx: context.Background(),
		chunks: []*clusterv1.BackupChunk{
			{Msg: &clusterv1.BackupChunk_Header{Header: &clusterv1.BackupImportHeader{ServerId: "", BackupId: "bk1"}}},
			{Msg: &clusterv1.BackupChunk_Data{Data: []byte("x")}},
		},
	}
	err := n.ImportBackup(stream)
	if err == nil {
		t.Fatal("want InvalidArgument for an empty server_id")
	}
	if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", st.Code())
	}
}

// Пустой backup_id в заголовке — InvalidArgument, не молчаливая запись.
func TestImportBackupRejectsEmptyBackupID(t *testing.T) {
	dir := t.TempDir()
	n := newImportBackupTestServer(t, dir, filepath.Join(dir, "backups"))
	stream := &fakeImportBackupStream{
		ctx: context.Background(),
		chunks: []*clusterv1.BackupChunk{
			{Msg: &clusterv1.BackupChunk_Header{Header: &clusterv1.BackupImportHeader{ServerId: "s1", BackupId: ""}}},
			{Msg: &clusterv1.BackupChunk_Data{Data: []byte("x")}},
		},
	}
	err := n.ImportBackup(stream)
	if err == nil {
		t.Fatal("want InvalidArgument for an empty backup_id")
	}
	if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", st.Code())
	}
}

// TestImportServerDataRejectsPathTraversalServerID (Task 3b) verifies
// NodeServer.ImportServerData maps backup.ErrInvalidID — returned by
// backup.Manager.ImportArchive for a path-traversal serverID like
// "../escaped" — to codes.InvalidArgument, not the generic Internal every
// other ImportArchive failure gets. ImportServerData's own non-empty check
// only rejects an EMPTY server_id; a path-traversal one sails through that
// check and reaches ImportArchive, which (as of Task 3b) validates it more
// deeply and refuses it — this proves that refusal reaches the client as a
// client-attributable error, not a masked server bug.
//
// Uses newImportBackupTestServer (a REAL backup.Manager, not a fake) so
// ImportArchive's actual validPathComponent check runs — a fake BackupOps
// would never exercise the real Manager.ImportArchive code path at all.
func TestImportServerDataRejectsPathTraversalServerID(t *testing.T) {
	dir := t.TempDir()
	n := newImportBackupTestServer(t, dir, filepath.Join(dir, "backups"))
	stream := &fakeImportServerDataStream{
		ctx: context.Background(),
		chunks: []*clusterv1.DataDirChunk{
			{Msg: &clusterv1.DataDirChunk_Header{Header: &clusterv1.DataDirImportHeader{ServerId: "../escaped"}}},
			{Msg: &clusterv1.DataDirChunk_Data{Data: []byte("x")}},
		},
	}
	err := n.ImportServerData(stream)
	if err == nil {
		t.Fatal("want an error for a path-traversal server_id")
	}
	if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", st.Code())
	}
}

func TestNodeServer_UploadMod_SpoolsAndCallsWriteStream(t *testing.T) {
	chunk1 := []byte("jar-part1")
	chunk2 := []byte("-jar-part2")
	fakeFiles := &fakeFileOps{}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeUploadStream{
		ctx: context.Background(),
		chunks: []*clusterv1.UploadChunk{
			{Msg: &clusterv1.UploadChunk_Header{Header: &clusterv1.UploadHeader{ServerId: "srv1", Path: "plugins/test.jar"}}},
			{Msg: &clusterv1.UploadChunk_Data{Data: chunk1}},
			{Msg: &clusterv1.UploadChunk_Data{Data: chunk2}},
		},
	}
	err := srv.UploadMod(stream)
	if err != nil {
		t.Fatalf("UploadMod: unexpected error: %v", err)
	}
	if stream.closed == nil {
		t.Fatal("UploadMod: SendAndClose not called")
	}
	if fakeFiles.writeStreamServerID != "srv1" {
		t.Errorf("writeStreamServerID = %q, want %q", fakeFiles.writeStreamServerID, "srv1")
	}
	if fakeFiles.writeStreamPath != "plugins/test.jar" {
		t.Errorf("writeStreamPath = %q, want %q", fakeFiles.writeStreamPath, "plugins/test.jar")
	}
	want := append(chunk1, chunk2...)
	if !bytes.Equal(fakeFiles.writeStreamData, want) {
		t.Errorf("writeStreamData = %q, want %q", fakeFiles.writeStreamData, want)
	}
}

func TestNodeServer_UploadMod_RequiresHeaderFirst(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeUploadStream{
		ctx: context.Background(),
		chunks: []*clusterv1.UploadChunk{
			{Msg: &clusterv1.UploadChunk_Data{Data: []byte("oops")}},
		},
	}
	err := srv.UploadMod(stream)
	st, _ := status.FromError(err)
	if st.Code() != codes.InvalidArgument {
		t.Errorf("expected InvalidArgument, got %v", st.Code())
	}
}

func TestNodeServer_UploadMod_ErrInvalidPath_MapsToInvalidArgument(t *testing.T) {
	fakeFiles := &fakeFileOps{writeStreamErr: files.ErrInvalidPath}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeUploadStream{
		ctx: context.Background(),
		chunks: []*clusterv1.UploadChunk{
			{Msg: &clusterv1.UploadChunk_Header{Header: &clusterv1.UploadHeader{ServerId: "s1", Path: "../escape"}}},
			{Msg: &clusterv1.UploadChunk_Data{Data: []byte("data")}},
		},
	}
	err := srv.UploadMod(stream)
	st, _ := status.FromError(err)
	if st.Code() != codes.InvalidArgument {
		t.Errorf("ErrInvalidPath: expected InvalidArgument, got %v", st.Code())
	}
}

func TestNodeServer_UploadMod_CapEnforced(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newStreamSrv(t, fakeFiles, nil)

	bigChunk := make([]byte, 1<<20)
	chunks := []*clusterv1.UploadChunk{
		{Msg: &clusterv1.UploadChunk_Header{Header: &clusterv1.UploadHeader{ServerId: "s1", Path: "mods/big.jar"}}},
	}
	for i := 0; i < 101; i++ { // 101 MiB > 100 MiB cap
		chunks = append(chunks, &clusterv1.UploadChunk{Msg: &clusterv1.UploadChunk_Data{Data: bigChunk}})
	}
	stream := &fakeUploadStream{ctx: context.Background(), chunks: chunks}
	err := srv.UploadMod(stream)
	if err == nil {
		t.Fatal("expected ResourceExhausted error")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.ResourceExhausted {
		t.Errorf("expected ResourceExhausted, got %v", st.Code())
	}
}

// TestNodeServer_UploadMod_HonoursHeaderCap: the control plane advertises a
// 512 MB per-file limit and passes it down; before the header carried it, an
// agent node clamped every upload at its own 100 MiB regardless, so a 101 MiB
// file was accepted on a control node and refused on an agent node (prod
// 2026-09-06). 101 MiB is deliberately just over the old default: it fails
// with ResourceExhausted unless the header cap is what actually governs.
func TestNodeServer_UploadMod_HonoursHeaderCap(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newStreamSrv(t, fakeFiles, nil)

	const headerCap = 512 << 20
	bigChunk := make([]byte, 1<<20)
	chunks := []*clusterv1.UploadChunk{
		{Msg: &clusterv1.UploadChunk_Header{Header: &clusterv1.UploadHeader{
			ServerId: "s1", Path: "plugins/big.tar.gz", CapBytes: headerCap,
		}}},
	}
	for i := 0; i < 101; i++ { // 101 MiB — over the legacy 100 MiB default, under the header cap
		chunks = append(chunks, &clusterv1.UploadChunk{Msg: &clusterv1.UploadChunk_Data{Data: bigChunk}})
	}
	stream := &fakeUploadStream{ctx: context.Background(), chunks: chunks}
	if err := srv.UploadMod(stream); err != nil {
		t.Fatalf("UploadMod: unexpected error: %v", err)
	}
	if fakeFiles.writeStreamCap != headerCap {
		t.Errorf("WriteStream cap = %d, want %d", fakeFiles.writeStreamCap, int64(headerCap))
	}
}

// TestNodeServer_UploadMod_ClampsHeaderCapToNodeCeiling: the header is supplied
// by the control plane, so it may only ever LOWER what this node will spool.
// A caller asking for 4 GiB gets the node's own ceiling (512 MiB), not its
// number — the spool is a real file on the node's disk, shared by every tenant.
func TestNodeServer_UploadMod_ClampsHeaderCapToNodeCeiling(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeUploadStream{
		ctx: context.Background(),
		chunks: []*clusterv1.UploadChunk{
			{Msg: &clusterv1.UploadChunk_Header{Header: &clusterv1.UploadHeader{
				ServerId: "s1", Path: "plugins/test.jar", CapBytes: 4 << 30,
			}}},
			{Msg: &clusterv1.UploadChunk_Data{Data: []byte("jar")}},
		},
	}
	if err := srv.UploadMod(stream); err != nil {
		t.Fatalf("UploadMod: unexpected error: %v", err)
	}
	if want := int64(512 << 20); fakeFiles.writeStreamCap != want {
		t.Errorf("WriteStream cap = %d, want the node ceiling %d", fakeFiles.writeStreamCap, want)
	}
}

// TestNodeServer_UploadMod_IncompleteMapsToDataLoss covers the integrity gate:
// the client declares ExpectedSize:10 in the header but only 6 bytes of data
// actually arrive (a silently truncated upload). fakeFileOps.WriteStream
// mirrors files.WriteStream's real behavior — it returns files.ErrIncompleteUpload
// when the spooled byte count doesn't match the declared size — and UploadMod
// must map that to codes.DataLoss rather than a generic Internal error.
func TestNodeServer_UploadMod_IncompleteMapsToDataLoss(t *testing.T) {
	fakeFiles := &fakeFileOps{}
	srv := newStreamSrv(t, fakeFiles, nil)

	stream := &fakeUploadStream{
		ctx: context.Background(),
		chunks: []*clusterv1.UploadChunk{
			{Msg: &clusterv1.UploadChunk_Header{Header: &clusterv1.UploadHeader{ServerId: "s1", Path: "plugins/short.jar", ExpectedSize: 10}}},
			{Msg: &clusterv1.UploadChunk_Data{Data: []byte("short6")}}, // 6 bytes, declared 10
		},
	}
	err := srv.UploadMod(stream)
	if err == nil {
		t.Fatal("expected DataLoss error")
	}
	st, _ := status.FromError(err)
	if st.Code() != codes.DataLoss {
		t.Errorf("expected DataLoss, got %v (%v)", st.Code(), err)
	}
}

// ── B2c: File mutation error mappings ────────────────────────────────────────

func TestNodeServer_CopyFile_ErrTooLarge_MapsToFailedPrecondition(t *testing.T) {
	fakeFiles := &fakeFileOps{copyErr: files.ErrTooLarge}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.CopyFile(context.Background(), &clusterv1.CopyRequest{
		ServerId: "s1", From: "world", To: "world-backup", MaxBytes: 1 << 30,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Errorf("CopyFile ErrTooLarge: got code %v, want FailedPrecondition", got)
	}
}

func TestNodeServer_CopyFile_ErrNotExist_MapsToNotFound(t *testing.T) {
	fakeFiles := &fakeFileOps{copyErr: os.ErrNotExist}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.CopyFile(context.Background(), &clusterv1.CopyRequest{
		ServerId: "s1", From: "missing.txt", To: "copy.txt", MaxBytes: 1 << 30,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.NotFound {
		t.Errorf("CopyFile os.ErrNotExist: got code %v, want NotFound", got)
	}
}

// TestNodeServer_CopyFile_ErrDestinationExists_MapsToAlreadyExists locks in
// that files.ErrDestinationExists (a directory on either side of a
// rename/copy collision — internal/files.Copy, S2b-2b Task 2 review finding)
// keeps its own distinct code across the cluster hop instead of falling into
// fileOpStatus's default Internal branch.
func TestNodeServer_CopyFile_ErrDestinationExists_MapsToAlreadyExists(t *testing.T) {
	fakeFiles := &fakeFileOps{copyErr: files.ErrDestinationExists}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.CopyFile(context.Background(), &clusterv1.CopyRequest{
		ServerId: "s1", From: "src", To: "dst", MaxBytes: 1 << 30,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.AlreadyExists {
		t.Errorf("CopyFile ErrDestinationExists: got code %v, want AlreadyExists", got)
	}
}

func TestNodeServer_RenameFile_ErrInvalidPath_MapsToInvalidArgument(t *testing.T) {
	fakeFiles := &fakeFileOps{renameErr: files.ErrInvalidPath}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.RenameFile(context.Background(), &clusterv1.RenameRequest{
		ServerId: "s1", From: "../../etc/passwd", To: "safe.txt",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Errorf("RenameFile ErrInvalidPath: got code %v, want InvalidArgument", got)
	}
}

// TestNodeServer_RenameFile_ErrDestinationExists_MapsToAlreadyExists is
// RenameFile's half of TestNodeServer_CopyFile_ErrDestinationExists_MapsToAlreadyExists
// above — files.Rename got its own ErrDestinationExists guard in review round
// 2 (Important 4: before it, Rename had no guard for this collision shape at
// all, and it fell through fileOpStatus's default to Internal while Copy for
// the identical shape already said AlreadyExists).
func TestNodeServer_RenameFile_ErrDestinationExists_MapsToAlreadyExists(t *testing.T) {
	fakeFiles := &fakeFileOps{renameErr: files.ErrDestinationExists}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.RenameFile(context.Background(), &clusterv1.RenameRequest{
		ServerId: "s1", From: "src", To: "dst",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.AlreadyExists {
		t.Errorf("RenameFile ErrDestinationExists: got code %v, want AlreadyExists", got)
	}
}

func TestNodeServer_Mkdir_ErrNotExist_MapsToNotFound(t *testing.T) {
	fakeFiles := &fakeFileOps{mkdirErr: os.ErrNotExist}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)

	_, err := srv.Mkdir(context.Background(), &clusterv1.FileRefRequest{
		ServerId: "s1", Path: "nonexistent/subdir",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.NotFound {
		t.Errorf("Mkdir os.ErrNotExist: got code %v, want NotFound", got)
	}
}

func TestNodeServer_RenameFile_NoFiles_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.RenameFile(context.Background(), &clusterv1.RenameRequest{
		ServerId: "s1", From: "a.txt", To: "b.txt",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unimplemented {
		t.Errorf("RenameFile no files: got code %v, want Unimplemented", got)
	}
}

// ── B2a: Database fakes ───────────────────────────────────────────────────────

type fakeDatabaseOps struct {
	// Create
	createErr  error
	returnHost string
	returnPort int32
	// Drop
	dropErr error
	// RotatePassword
	rotateErr error

	// recorded calls
	createCalled []struct{ dbName, dbUser, password string }
	dropCalled   []struct{ dbName, dbUser string }
	rotateCalled []struct{ dbUser, password string }
}

func (f *fakeDatabaseOps) Create(_ context.Context, dbName, dbUser, password string) (string, int32, error) {
	f.createCalled = append(f.createCalled, struct{ dbName, dbUser, password string }{dbName, dbUser, password})
	if f.createErr != nil {
		return "", 0, f.createErr
	}
	return f.returnHost, f.returnPort, nil
}

func (f *fakeDatabaseOps) Drop(_ context.Context, dbName, dbUser string) error {
	f.dropCalled = append(f.dropCalled, struct{ dbName, dbUser string }{dbName, dbUser})
	return f.dropErr
}

func (f *fakeDatabaseOps) RotatePassword(_ context.Context, dbUser, password string) error {
	f.rotateCalled = append(f.rotateCalled, struct{ dbUser, password string }{dbUser, password})
	return f.rotateErr
}

// ── B2a: Database tests ──────────────────────────────────────────────────────

func TestNodeServer_CreateDatabase_ForwardsArgsAndReturnsHostPort(t *testing.T) {
	fakeDB := &fakeDatabaseOps{returnHost: "172.17.0.1", returnPort: 3306}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	resp, err := srv.CreateDatabase(context.Background(), &clusterv1.CreateDatabaseReq{
		ServerId: "srv1",
		DbName:   "mc_srv1",
		DbUser:   "u_srv1",
		Password: "s3cr3t",
	})
	if err != nil {
		t.Fatalf("CreateDatabase: unexpected error: %v", err)
	}
	if resp.Host != "172.17.0.1" {
		t.Errorf("CreateDatabase: host = %q, want %q", resp.Host, "172.17.0.1")
	}
	if resp.Port != 3306 {
		t.Errorf("CreateDatabase: port = %d, want 3306", resp.Port)
	}
	if len(fakeDB.createCalled) != 1 {
		t.Fatalf("CreateDatabase: Create called %d times, want 1", len(fakeDB.createCalled))
	}
	got := fakeDB.createCalled[0]
	if got.dbName != "mc_srv1" || got.dbUser != "u_srv1" || got.password != "s3cr3t" {
		t.Errorf("CreateDatabase: forwarded args = %+v", got)
	}
}

func TestNodeServer_CreateDatabase_NilDep_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.CreateDatabase(context.Background(), &clusterv1.CreateDatabaseReq{
		ServerId: "srv1", DbName: "mc_srv1", DbUser: "u_srv1", Password: "x",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unimplemented {
		t.Errorf("CreateDatabase nil dep: got code %v, want Unimplemented", got)
	}
}

func TestNodeServer_CreateDatabase_ErrInvalidIdent_MapsToInvalidArgument(t *testing.T) {
	fakeDB := &fakeDatabaseOps{createErr: dbprov.ErrInvalidIdent}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	_, err := srv.CreateDatabase(context.Background(), &clusterv1.CreateDatabaseReq{
		ServerId: "srv1", DbName: "BAD NAME", DbUser: "u_srv1", Password: "x",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Errorf("CreateDatabase ErrInvalidIdent: got code %v, want InvalidArgument", got)
	}
}

func TestNodeServer_CreateDatabase_GenericError_MapsToInternal(t *testing.T) {
	fakeDB := &fakeDatabaseOps{createErr: errors.New("connection refused")}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	_, err := srv.CreateDatabase(context.Background(), &clusterv1.CreateDatabaseReq{
		ServerId: "srv1", DbName: "mc_srv1", DbUser: "u_srv1", Password: "x",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.Internal {
		t.Errorf("CreateDatabase generic error: got code %v, want Internal", got)
	}
}

func TestNodeServer_DropDatabase_ForwardsArgs(t *testing.T) {
	fakeDB := &fakeDatabaseOps{}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	_, err := srv.DropDatabase(context.Background(), &clusterv1.DropDatabaseReq{
		ServerId: "srv1", DbName: "mc_srv1", DbUser: "u_srv1",
	})
	if err != nil {
		t.Fatalf("DropDatabase: unexpected error: %v", err)
	}
	if len(fakeDB.dropCalled) != 1 {
		t.Fatalf("DropDatabase: Drop called %d times, want 1", len(fakeDB.dropCalled))
	}
	got := fakeDB.dropCalled[0]
	if got.dbName != "mc_srv1" || got.dbUser != "u_srv1" {
		t.Errorf("DropDatabase: forwarded args = %+v", got)
	}
}

func TestNodeServer_DropDatabase_NilDep_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.DropDatabase(context.Background(), &clusterv1.DropDatabaseReq{
		ServerId: "srv1", DbName: "mc_srv1", DbUser: "u_srv1",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unimplemented {
		t.Errorf("DropDatabase nil dep: got code %v, want Unimplemented", got)
	}
}

func TestNodeServer_DropDatabase_ErrInvalidIdent_MapsToInvalidArgument(t *testing.T) {
	fakeDB := &fakeDatabaseOps{dropErr: dbprov.ErrInvalidIdent}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	_, err := srv.DropDatabase(context.Background(), &clusterv1.DropDatabaseReq{
		ServerId: "srv1", DbName: "BAD NAME", DbUser: "u_srv1",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Errorf("DropDatabase ErrInvalidIdent: got code %v, want InvalidArgument", got)
	}
}

func TestNodeServer_RotateDatabasePassword_ForwardsArgs(t *testing.T) {
	fakeDB := &fakeDatabaseOps{}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	_, err := srv.RotateDatabasePassword(context.Background(), &clusterv1.RotateDatabasePasswordReq{
		ServerId: "srv1", DbUser: "u_srv1", Password: "newpass",
	})
	if err != nil {
		t.Fatalf("RotateDatabasePassword: unexpected error: %v", err)
	}
	if len(fakeDB.rotateCalled) != 1 {
		t.Fatalf("RotateDatabasePassword: RotatePassword called %d times, want 1", len(fakeDB.rotateCalled))
	}
	got := fakeDB.rotateCalled[0]
	if got.dbUser != "u_srv1" || got.password != "newpass" {
		t.Errorf("RotateDatabasePassword: forwarded args = %+v", got)
	}
}

func TestNodeServer_RotateDatabasePassword_NilDep_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)

	_, err := srv.RotateDatabasePassword(context.Background(), &clusterv1.RotateDatabasePasswordReq{
		ServerId: "srv1", DbUser: "u_srv1", Password: "x",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unimplemented {
		t.Errorf("RotateDatabasePassword nil dep: got code %v, want Unimplemented", got)
	}
}

func TestNodeServer_RotateDatabasePassword_ErrInvalidIdent_MapsToInvalidArgument(t *testing.T) {
	fakeDB := &fakeDatabaseOps{rotateErr: dbprov.ErrInvalidIdent}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	_, err := srv.RotateDatabasePassword(context.Background(), &clusterv1.RotateDatabasePasswordReq{
		ServerId: "srv1", DbUser: "BAD USER", Password: "x",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Errorf("RotateDatabasePassword ErrInvalidIdent: got code %v, want InvalidArgument", got)
	}
}

func TestNodeServer_RotateDatabasePassword_GenericError_MapsToInternal(t *testing.T) {
	fakeDB := &fakeDatabaseOps{rotateErr: errors.New("db gone")}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithDatabaseOps(fakeDB),
	)

	_, err := srv.RotateDatabasePassword(context.Background(), &clusterv1.RotateDatabasePasswordReq{
		ServerId: "srv1", DbUser: "u_srv1", Password: "x",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.Internal {
		t.Errorf("RotateDatabasePassword generic error: got code %v, want Internal", got)
	}
}

// Compile-time check: fakes satisfy the exported interfaces.
var _ clustersvc.FileOps = (*fakeFileOps)(nil)
var _ clustersvc.ConsoleOp = (*fakeConsoleOp)(nil)
var _ clustersvc.BackupOps = (*fakeBackupOps)(nil)
var _ clustersvc.InstallOp = (*fakeInstallOp)(nil)
var _ clustersvc.DatabaseOps = (*fakeDatabaseOps)(nil)
var _ clustersvc.LogsOp = (logsOpFunc)(nil)

// Suppress unused import error for time (used by fakeBackupOps/BackupInfo above)
var _ = errors.New

// ── L3: ServerLogs ───────────────────────────────────────────────────────────

type logsOpFunc func(context.Context, string, string, int) ([]string, string, bool, error)

func (f logsOpFunc) TailLogs(ctx context.Context, name, since string, tail int) ([]string, string, bool, error) {
	return f(ctx, name, since, tail)
}

func TestNodeServerServerLogs(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1"})
	fake := logsOpFunc(func(_ context.Context, name, since string, tail int) ([]string, string, bool, error) {
		if name != "mc_s1" {
			t.Fatalf("TailLogs: container = %q, want mc_s1", name)
		}
		return []string{"hello"}, "cur1", false, nil
	})
	n := clustersvc.NewNodeServer(nil, nil, as, clustersvc.WithLogsOp(fake))
	resp, err := n.ServerLogs(context.Background(), &clusterv1.ServerLogsReq{ServerId: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Lines) != 1 || resp.Lines[0] != "hello" || resp.Cursor != "cur1" {
		t.Fatalf("resp = %#v", resp)
	}
}

func TestNodeServerServerLogs_NoLogsOp_ReturnsUnimplemented(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1"})
	n := clustersvc.NewNodeServer(nil, nil, as)
	_, err := n.ServerLogs(context.Background(), &clusterv1.ServerLogsReq{ServerId: "s1"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unimplemented {
		t.Errorf("expected Unimplemented, got %v", got)
	}
}

func TestNodeServerServerLogs_UnknownServer_ReturnsNotFound(t *testing.T) {
	as := clustersvc.NewAgentStore()
	fake := logsOpFunc(func(_ context.Context, _, _ string, _ int) ([]string, string, bool, error) {
		return nil, "", false, nil
	})
	n := clustersvc.NewNodeServer(nil, nil, as, clustersvc.WithLogsOp(fake))
	_, err := n.ServerLogs(context.Background(), &clusterv1.ServerLogsReq{ServerId: "missing"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got := status.Code(err); got != codes.NotFound {
		t.Errorf("expected NotFound, got %v", got)
	}
}

// --- Task 4: StatPath + ListFiles mod_time ---

func TestNodeServer_StatPath_Delegates(t *testing.T) {
	fakeFiles := &fakeFileOps{statRes: clustersvc.StatResult{Files: 12, Dirs: 3, Bytes: 900, Truncated: true}}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)
	resp, err := srv.StatPath(context.Background(), &clusterv1.FileRefRequest{ServerId: "s1", Path: "plugins"})
	if err != nil {
		t.Fatalf("StatPath: %v", err)
	}
	if fakeFiles.statPath != "plugins" {
		t.Errorf("store saw path %q, want %q", fakeFiles.statPath, "plugins")
	}
	if resp.Files != 12 || resp.Dirs != 3 || resp.Bytes != 900 || !resp.Truncated {
		t.Errorf("StatPath resp = %+v, want {12 3 900 true}", resp)
	}
}

func TestNodeServer_StatPath_NoFileOps(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as)
	if _, err := srv.StatPath(context.Background(), &clusterv1.FileRefRequest{ServerId: "s1"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("StatPath without FileOps = %v, want Unimplemented", err)
	}
}

// A missing path must read the same on an agent node as on the control node,
// where files.Stat's os.ErrNotExist reaches internal/api unwrapped and becomes
// NotFound. Mapping it to Internal here would make one API call behave
// differently depending on which region the server happens to sit in.
func TestNodeServer_StatPath_MissingPathIsNotFound(t *testing.T) {
	fakeFiles := &fakeFileOps{statErr: os.ErrNotExist}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)
	_, err := srv.StatPath(context.Background(), &clusterv1.FileRefRequest{ServerId: "s1", Path: "nope"})
	if got := status.Code(err); got != codes.NotFound {
		t.Fatalf("StatPath on a missing path = %v (%v), want NotFound", got, err)
	}
}

func TestNodeServer_StatPath_InvalidPathIsInvalidArgument(t *testing.T) {
	fakeFiles := &fakeFileOps{statErr: files.ErrInvalidPath}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)
	_, err := srv.StatPath(context.Background(), &clusterv1.FileRefRequest{ServerId: "s1", Path: "../.."})
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Fatalf("StatPath on an invalid path = %v (%v), want InvalidArgument", got, err)
	}
}

func TestNodeServer_ListFiles_SendsModTime(t *testing.T) {
	when := time.Unix(1_700_000_000, 0)
	fakeFiles := &fakeFileOps{entries: []clustersvc.FileEntry{{Name: "a.txt", Size: 3, ModTime: when}}}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)
	resp, err := srv.ListFiles(context.Background(), &clusterv1.FilesListRequest{ServerId: "s1"})
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(resp.Entries) != 1 || resp.Entries[0].ModTime != when.Unix() {
		t.Fatalf("entry mod_time = %+v, want %d", resp.Entries, when.Unix())
	}
}

func TestNodeServer_ListFiles_ZeroModTimeStaysZero(t *testing.T) {
	// A store that could not read a mod time sends 0, not time.Time{}.Unix()
	// (which is -62135596800 and renders as the year 1).
	fakeFiles := &fakeFileOps{entries: []clustersvc.FileEntry{{Name: "a.txt", Size: 3}}}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)
	resp, err := srv.ListFiles(context.Background(), &clusterv1.FilesListRequest{ServerId: "s1"})
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if resp.Entries[0].ModTime != 0 {
		t.Fatalf("zero ModTime serialized as %d, want 0", resp.Entries[0].ModTime)
	}
}

func TestNodeServer_ListFiles_NonPositiveModTimeStaysZero(t *testing.T) {
	// cluster.timeFromUnix on the receiving end reads every sec <= 0 as unknown.
	// Sending a negative one anyway would mean the control node renders a date
	// the agent node renders as "—", for the same file.
	fakeFiles := &fakeFileOps{entries: []clustersvc.FileEntry{
		{Name: "old.txt", Size: 3, ModTime: time.Unix(-100, 0)},
	}}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, fakeFiles, nil, nil, nil)
	resp, err := srv.ListFiles(context.Background(), &clusterv1.FilesListRequest{ServerId: "s1"})
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if resp.Entries[0].ModTime != 0 {
		t.Fatalf("pre-1970 ModTime serialized as %d, want 0", resp.Entries[0].ModTime)
	}
}

// An archive that is already gone must answer NotFound, not Internal. The node
// is the only place that knows the file is missing, and the control side needs
// to tell "already deleted" apart from "this node is broken" — retention
// pruning drops the central-DB row on the first and must keep it on the second.
// DownloadBackup (same store, same sentinel) has always mapped it this way;
// DeleteBackup flattened every error into Internal, so on prod (slatesmp, eu-4,
// 2026-09-06) eleven rows whose archives were gone could never be pruned and
// re-logged "backup not found" on every single backup.
func TestNodeServer_DeleteBackup_ErrNotFound_MapsToNotFound(t *testing.T) {
	fakeBackups := &fakeBackupOps{deleteErr: backup.ErrNotFound}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, fakeBackups, nil)

	_, err := srv.DeleteBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "srv1", BackupId: "bkp2"})
	if err == nil {
		t.Fatal("DeleteBackup: expected an error for a missing archive, got nil")
	}
	if got := status.Code(err); got != codes.NotFound {
		t.Errorf("DeleteBackup of a missing archive: got code %v, want NotFound", got)
	}
}

// Any other failure stays Internal: a node that cannot delete must NOT look
// like a node that has nothing to delete, or the prune below would drop a row
// whose archive is still on disk (an unreachable backup, and disk never freed).
func TestNodeServer_DeleteBackup_OtherError_StaysInternal(t *testing.T) {
	fakeBackups := &fakeBackupOps{deleteErr: errors.New("disk I/O error")}
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, fakeBackups, nil)

	_, err := srv.DeleteBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "srv1", BackupId: "bkp2"})
	if got := status.Code(err); got != codes.Internal {
		t.Errorf("DeleteBackup with an I/O failure: got code %v, want Internal", got)
	}
}

// TestNodeServer_ImportServerData_UsesTheTrustedImportPath pins WHICH import a
// server move rides. Both entry points spool and extract the same way, so a
// mix-up is invisible until a server outgrows the customer-upload cap — which
// is how a 4828 MB move failed on 2026-09-20 after streaming the whole archive.
// The ImportWorld half is not decoration: it is the pair that would catch a
// "fix" that pointed the untrusted upload at the trusted path too.
func TestNodeServer_ImportServerData_UsesTheTrustedImportPath(t *testing.T) {
	body := []byte("data-dir-archive")
	fb := &fakeBackupOps{}
	srv := newStreamSrv(t, nil, fb)

	stream := &fakeImportServerDataStream{
		ctx: context.Background(),
		chunks: []*clusterv1.DataDirChunk{
			{Msg: &clusterv1.DataDirChunk_Header{Header: &clusterv1.DataDirImportHeader{ServerId: "srv1"}}},
			{Msg: &clusterv1.DataDirChunk_Data{Data: body}},
		},
	}
	if err := srv.ImportServerData(stream); err != nil {
		t.Fatalf("ImportServerData: %v", err)
	}
	if fb.nodeImportedServerID != "srv1" {
		t.Errorf("node import got serverID %q, want %q — the move did not take the trusted path", fb.nodeImportedServerID, "srv1")
	}
	if !bytes.Equal(fb.nodeImportedContent, body) {
		t.Errorf("node import content = %q, want %q", fb.nodeImportedContent, body)
	}
	if fb.importedServerID != "" {
		t.Errorf("the move went through the UNTRUSTED upload path (serverID %q) — that is the 2 GiB cap it dies on", fb.importedServerID)
	}

	// The customer upload must stay on the capped path.
	fu := &fakeBackupOps{}
	usrv := newStreamSrv(t, nil, fu)
	ustream := &fakeImportStream{
		ctx: context.Background(),
		chunks: []*clusterv1.WorldChunk{
			{Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: "srv1"}}},
			{Msg: &clusterv1.WorldChunk_Data{Data: body}},
		},
	}
	if err := usrv.ImportWorld(ustream); err != nil {
		t.Fatalf("ImportWorld: %v", err)
	}
	if fu.importedServerID != "srv1" {
		t.Errorf("upload import got serverID %q, want %q", fu.importedServerID, "srv1")
	}
	if fu.nodeImportedServerID != "" {
		t.Errorf("a customer upload took the UNCAPPED node path (serverID %q)", fu.nodeImportedServerID)
	}
}

// A server with no data directory has nothing to archive: the node answers
// FailedPrecondition with exactly backup.ErrNoData's text, the one the control
// plane matches to restore such a server without a safety snapshot (R-N4 B5,
// api.snapshotHasNoData). Any other failure stays Internal.
func TestNodeServer_CreateBackup_NoDataIsItsOwnAnswer(t *testing.T) {
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, &fakeBackupOps{createErr: fmt.Errorf("%w: srv1", backup.ErrNoData)}, nil)
	_, err := srv.CreateBackup(context.Background(), &clusterv1.CreateBackupRequest{Id: "srv1"})
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != backup.ErrNoData.Error() {
		t.Fatalf("got %v %q, want FailedPrecondition %q", st.Code(), st.Message(), backup.ErrNoData.Error())
	}
	srv = newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, &fakeBackupOps{createErr: fmt.Errorf("disk full")}, nil)
	_, err = srv.CreateBackup(context.Background(), &clusterv1.CreateBackupRequest{Id: "srv1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("got %v, want Internal for any other failure", status.Code(err))
	}
	// Refused for lack of free disk: ResourceExhausted with the refusal's own
	// text, which api.isLowDisk matches by ErrLowDisk's prefix.
	lowDisk := fmt.Errorf("%w: the archive of srv1 needs about 9 MB", backup.ErrLowDisk)
	srv = newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, &fakeBackupOps{createErr: lowDisk}, nil)
	_, err = srv.CreateBackup(context.Background(), &clusterv1.CreateBackupRequest{Id: "srv1"})
	if st := status.Convert(err); st.Code() != codes.ResourceExhausted || st.Message() != lowDisk.Error() {
		t.Fatalf("got %v %q, want ResourceExhausted %q", st.Code(), st.Message(), lowDisk.Error())
	}
}

// The move snapshot and the restore refuse for lack of disk the same way as a
// backup. For the restore it matters most: FailedPrecondition there reads, on
// the control plane, as "stop the server before restoring".
func TestNodeServer_LowDiskIsResourceExhaustedOnEveryWrite(t *testing.T) {
	lowDisk := fmt.Errorf("%w: restoring srv1", backup.ErrLowDisk)
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, &fakeBackupOps{createFileErr: lowDisk, restoreErr: lowDisk}, nil)
	_, err := srv.CreateTransferSnapshot(context.Background(), &clusterv1.IdRequest{Id: "srv1"})
	if st := status.Convert(err); st.Code() != codes.ResourceExhausted || st.Message() != lowDisk.Error() {
		t.Errorf("transfer snapshot: got %v %q, want ResourceExhausted %q", st.Code(), st.Message(), lowDisk.Error())
	}
	_, err = srv.RestoreBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "srv1", BackupId: "bkp1"})
	if st := status.Convert(err); st.Code() != codes.ResourceExhausted || st.Message() != lowDisk.Error() {
		t.Errorf("restore: got %v %q, want ResourceExhausted %q", st.Code(), st.Message(), lowDisk.Error())
	}
}

// An automatic backup skipped as unchanged (ADR-0107) is FailedPrecondition
// with exactly backup.ErrUnchanged's text — the one api.IsBackupUnchanged
// matches — not Internal, which the sweep would count as a failure.
func TestNodeServer_CreateBackup_UnchangedIsItsOwnAnswer(t *testing.T) {
	srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, &fakeBackupOps{createErr: fmt.Errorf("%w: srv1", backup.ErrUnchanged)}, nil)
	_, err := srv.CreateBackup(context.Background(), &clusterv1.CreateBackupRequest{Id: "srv1", Kind: backup.KindAuto})
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != backup.ErrUnchanged.Error() {
		t.Fatalf("got %v %q, want FailedPrecondition %q", st.Code(), st.Message(), backup.ErrUnchanged.Error())
	}
}
