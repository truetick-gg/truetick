package clustersvc_test

// E2E in-process test: ControlServer + NodeServer over real mTLS on loopback.
//
// Tests:
//  1. remoteNode.StartAsyncSpec reaches the fakeController through real mTLS transport.
//  2. ControlServer.AuthorizeWake returns ok=false reason=balance when balance=false.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// ─── cert helpers ─────────────────────────────────────────────────────────────

// writeCerts generates a self-signed CA + leaf cert/key in dir.
// The leaf has the given DNS SANs and supports both server and client auth.
func writeCerts(t *testing.T, dir string, sans []string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Unix(0, 0),
		NotAfter:              time.Unix(1<<31, 0),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	caCert, _ := x509.ParseCertificate(caDER)

	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "test-leaf"},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Unix(1<<31, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:     sans,
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	leafDER, _ := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)

	writePEMFile(t, filepath.Join(dir, "ca.pem"), "CERTIFICATE", caDER)
	writePEMFile(t, filepath.Join(dir, "cert.pem"), "CERTIFICATE", leafDER)
	kDER, _ := x509.MarshalECPrivateKey(leafKey)
	writePEMFile(t, filepath.Join(dir, "key.pem"), "EC PRIVATE KEY", kDER)
}

func writePEMFile(t *testing.T, path, typ string, der []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := pem.Encode(f, &pem.Block{Type: typ, Bytes: der}); err != nil {
		t.Fatal(err)
	}
}

// ─── fake impls for the E2E wiring ────────────────────────────────────────────

// e2eController records StartAsync calls; always succeeds.
type e2eController struct {
	startCalled          []string
	hibernateAsyncCalled []string
	restartAsyncCalled   []string
	snap                 lifecycle.CapacitySnapshot
}

func (f *e2eController) StartAsync(_ context.Context, id string) error {
	f.startCalled = append(f.startCalled, id)
	return nil
}

func (f *e2eController) Hibernate(_ context.Context, _ string) error { return nil }

func (f *e2eController) HibernateAsync(_ context.Context, id string) error {
	f.hibernateAsyncCalled = append(f.hibernateAsyncCalled, id)
	return nil
}

func (f *e2eController) RestartAsync(_ context.Context, id string) error {
	f.restartAsyncCalled = append(f.restartAsyncCalled, id)
	return nil
}

func (f *e2eController) CapacitySnapshot() lifecycle.CapacitySnapshot {
	return f.snap
}

// WithServerLock satisfies the widened Controller interface (Task 13); no
// real locking needed for the E2E wiring test.
func (f *e2eController) WithServerLock(_ string, fn func() error) error { return fn() }

// newTestNodeServer builds a NodeServer directly (no transport) against an
// in-memory AgentStore and the no-op e2eProvisioner — the same construction
// startNodeServiceServer uses, minus the mTLS listener. The AgentStore is
// returned alongside the NodeServer so callers can assert on what got
// persisted (mirrors nodeserver_test.go's TestNodeServer_Deprovision_
// RemovesFromStore pattern of constructing the store outside NewNodeServer).
func newTestNodeServer(t *testing.T, ctrl clustersvc.Controller) (*clustersvc.NodeServer, *clustersvc.AgentStore) {
	t.Helper()
	as := clustersvc.NewAgentStore()
	return clustersvc.NewNodeServer(ctrl, e2eProvisioner{}, as), as
}

// e2eProvisioner is a no-op for the E2E test (provisioning real Docker is QA scope).
type e2eProvisioner struct{}

func (e2eProvisioner) Provision(_ context.Context, _ store.Server, _ []int) (string, error) {
	return "127.0.0.1:25565", nil
}

func (e2eProvisioner) ProvisionFresh(_ context.Context, _ store.Server, _ []int) (string, error) {
	return "127.0.0.1:25565", nil
}

func (e2eProvisioner) ReleasePort(int) {}

func (e2eProvisioner) Deprovision(_ context.Context, _ store.Server) error           { return nil }
func (e2eProvisioner) DeprovisionKeepBackup(_ context.Context, _ store.Server) error { return nil }
func (e2eProvisioner) ResetWorld(_ context.Context, _ store.Server) error            { return nil }
func (e2eProvisioner) InstalledJar(_ store.Server) (string, string)                  { return "", "" }
func (e2eProvisioner) Rename(context.Context, string, string) error                  { return nil }

// e2eGates controls balance decisions for the ControlServer under test.
type e2eGates struct {
	balanceOK bool
}

func (g e2eGates) AccountAndFlags(_ context.Context, _ string) (string, bool, string, bool) {
	return "acc-test", false, "metered", true // server exists, quota=false, acct="acc-test"
}

func (g e2eGates) BalanceOK(_ context.Context, _ string) bool  { return g.balanceOK }
func (g e2eGates) EmailOK(_ context.Context, _ string) bool    { return true }
func (g e2eGates) GrantOK(_ context.Context, _ string) bool    { return true }
func (g e2eGates) SpendCapOK(_ context.Context, _ string) bool { return true }
func (g e2eGates) FrozenOK(_ context.Context, _ string) bool   { return true }
func (g e2eGates) Moving(_ string) bool                        { return false }

// ─── helpers to start mTLS gRPC servers ──────────────────────────────────────

// startControlServer starts a ControlService gRPC server over mTLS on a random
// loopback port. Returns the address and a stop func.
func startControlServer(t *testing.T, dir string, gates clustersvc.Gates) string {
	t.Helper()
	sc, err := cluster.ServerCreds(
		filepath.Join(dir, "ca.pem"),
		filepath.Join(dir, "cert.pem"),
		filepath.Join(dir, "key.pem"),
	)
	if err != nil {
		t.Fatalf("ServerCreds: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer(grpc.Creds(sc))
	clusterv1.RegisterControlServiceServer(srv, clustersvc.NewControlServer(gates, nil, nil, nil, nil, nil, nil))
	go srv.Serve(lis) //nolint:errcheck
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// startNodeServer starts a NodeService gRPC server over mTLS on a random
// loopback port. Returns the address.
func startNodeServiceServer(t *testing.T, dir string, ctrl *e2eController) string {
	t.Helper()
	sc, err := cluster.ServerCreds(
		filepath.Join(dir, "ca.pem"),
		filepath.Join(dir, "cert.pem"),
		filepath.Join(dir, "key.pem"),
	)
	if err != nil {
		t.Fatalf("ServerCreds: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	agentStore := clustersvc.NewAgentStore()
	srv := grpc.NewServer(grpc.Creds(sc))
	clusterv1.RegisterNodeServiceServer(srv, clustersvc.NewNodeServer(ctrl, e2eProvisioner{}, agentStore))
	go srv.Serve(lis) //nolint:errcheck
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// pathRecordingProvisioner is e2eProvisioner that records which provision
// path each call took, as "plain:<id>" / "fresh:<id>".
type pathRecordingProvisioner struct {
	e2eProvisioner
	mu    sync.Mutex
	calls []string
}

func (p *pathRecordingProvisioner) record(call string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, call)
}

func (p *pathRecordingProvisioner) Provision(_ context.Context, srv store.Server, _ []int) (string, error) {
	p.record("plain:" + srv.ID)
	return "127.0.0.1:25565", nil
}

func (p *pathRecordingProvisioner) ProvisionFresh(_ context.Context, srv store.Server, _ []int) (string, error) {
	p.record("fresh:" + srv.ID)
	return "127.0.0.1:25565", nil
}

// startNodeServiceServerWithProv is startNodeServiceServer with the node's
// provisioner supplied by the caller.
func startNodeServiceServerWithProv(t *testing.T, dir string, ctrl *e2eController, prov clustersvc.Provisioner) string {
	t.Helper()
	sc, err := cluster.ServerCreds(
		filepath.Join(dir, "ca.pem"),
		filepath.Join(dir, "cert.pem"),
		filepath.Join(dir, "key.pem"),
	)
	if err != nil {
		t.Fatalf("ServerCreds: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer(grpc.Creds(sc))
	clusterv1.RegisterNodeServiceServer(srv, clustersvc.NewNodeServer(ctrl, prov, clustersvc.NewAgentStore()))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// dialClient builds a mTLS gRPC client connection to addr.
func dialClient(t *testing.T, dir, addr string) *grpc.ClientConn {
	t.Helper()
	cc, err := cluster.ClientCreds(
		filepath.Join(dir, "ca.pem"),
		filepath.Join(dir, "cert.pem"),
		filepath.Join(dir, "key.pem"),
		"localhost",
	)
	if err != nil {
		t.Fatalf("ClientCreds: %v", err)
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(cc))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// ─── E2E tests ────────────────────────────────────────────────────────────────

// TestE2E_RouterProvisionFreshReachesTheAgentsFreshPath follows a create from
// the control plane's Router, through a remote node over real mTLS, into the
// agent's NodeServer: the fresh flag must arrive, and the agent must provision
// on its fresh path. The move's Router.Provision, over the same wire, must
// arrive without it and stay on the plain path.
func TestE2E_RouterProvisionFreshReachesTheAgentsFreshPath(t *testing.T) {
	dir := t.TempDir()
	writeCerts(t, dir, []string{"localhost"})
	prov := &pathRecordingProvisioner{}
	nodeAddr := startNodeServiceServerWithProv(t, dir, &e2eController{}, prov)
	conn := dialClient(t, dir, nodeAddr)
	router := cluster.NewRouter(
		func(string) (string, bool) { return "eu-1", true },
		func(string) (store.Server, bool) { return store.Server{}, false },
		map[string]cluster.NodeClient{"eu-1": cluster.NewRemoteNode(clusterv1.NewNodeServiceClient(conn))},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := router.ProvisionFresh(ctx, store.Server{ID: "new-srv", Container: "mc_new-srv", NodeID: "eu-1", RamMB: 2048}, nil); err != nil {
		t.Fatalf("Router.ProvisionFresh: %v", err)
	}
	if _, err := router.Provision(ctx, store.Server{ID: "moved-srv", Container: "mc_moved-srv", NodeID: "eu-1", RamMB: 2048}, nil); err != nil {
		t.Fatalf("Router.Provision: %v", err)
	}
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.calls) != 2 || prov.calls[0] != "fresh:new-srv" || prov.calls[1] != "plain:moved-srv" {
		t.Fatalf("agent provision calls = %v, want [fresh:new-srv plain:moved-srv]", prov.calls)
	}
}

// TestE2E_RemoteNodeStartAsyncSpec verifies that remoteNode.StartAsyncSpec
// delivers the StartAsync RPC through real mTLS to the NodeServer's controller.
func TestE2E_RemoteNodeStartAsyncSpec(t *testing.T) {
	dir := t.TempDir()
	writeCerts(t, dir, []string{"localhost"})

	ctrl := &e2eController{}
	nodeAddr := startNodeServiceServer(t, dir, ctrl)

	conn := dialClient(t, dir, nodeAddr)

	// Build the remoteNode (the thing the router would normally use).
	rn := cluster.NewRemoteNode(clusterv1.NewNodeServiceClient(conn))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	spec := store.Server{
		ID:        "e2e-srv-1",
		Hostname:  "e2e-srv-1.test",
		Container: "mc_e2e-srv-1",
		RamMB:     2048,
		Plan:      "metered",
		AccountID: "acc-e2e",
	}
	if err := rn.StartAsyncSpec(ctx, spec); err != nil {
		t.Fatalf("StartAsyncSpec: %v", err)
	}
	if len(ctrl.startCalled) != 1 || ctrl.startCalled[0] != "e2e-srv-1" {
		t.Errorf("controller StartAsync not called with e2e-srv-1; got %v", ctrl.startCalled)
	}
}

// TestE2E_RemoteNodeCapacityCarriesRefusalIdentity verifies that a paid
// refusal recorded on an AGENT reaches the control plane with the server id
// intact — across both mapping halves (NodeServer.GetCapacity onto the wire,
// remoteNode.CapacitySnapshot off it) and real mTLS in between.
//
// This is deliberately an e2e, not two unit tests: the failure this guards is
// the one from cmd/controlplane/agent.go's toWireStatsSample comment — a field
// dropped in ONE of the two hand-written mapping halves compiles, passes every
// unit test, and silently blanks the data for every agent-node server while
// the control node's own servers look perfect. On this field that would put
// the operator back where they started: an alert that names a node but not the
// server that failed to start, for exactly the ~80% of the fleet that doesn't
// live on the control node.
func TestE2E_RemoteNodeCapacityCarriesRefusalIdentity(t *testing.T) {
	dir := t.TempDir()
	writeCerts(t, dir, []string{"localhost"})

	refusedAt := time.Unix(1_700_000_123, 0)
	ctrl := &e2eController{snap: lifecycle.CapacitySnapshot{
		CoresUsable: 6.5, RAMUsableMB: 59488, PaidWakeAttempts: 4, PaidWakeBusy: 2,
		RecentPaidRefusals: []lifecycle.PaidRefusal{
			{Seq: 1, ServerID: "srv-cores", Plan: "metered", RamMB: 8192, CPUs: 2, Reason: lifecycle.RefusalReasonCores, At: refusedAt},
			{Seq: 2, ServerID: "srv-ram", Plan: "flat", RamMB: 16384, CPUs: 4, Reason: lifecycle.RefusalReasonRAM, At: refusedAt.Add(time.Minute)},
		},
	}}
	conn := dialClient(t, dir, startNodeServiceServer(t, dir, ctrl))
	got, err := cluster.NewRemoteNode(clusterv1.NewNodeServiceClient(conn)).CapacitySnapshot(context.Background())
	if err != nil {
		t.Fatalf("CapacitySnapshot over mTLS: %v", err)
	}

	if len(got.RecentPaidRefusals) != 2 {
		t.Fatalf("RecentPaidRefusals = %+v, want 2 entries across the wire", got.RecentPaidRefusals)
	}
	want := ctrl.snap.RecentPaidRefusals
	for i, w := range want {
		g := got.RecentPaidRefusals[i]
		if g.Seq != w.Seq || g.ServerID != w.ServerID || g.Plan != w.Plan ||
			g.RamMB != w.RamMB || g.CPUs != w.CPUs || g.Reason != w.Reason || !g.At.Equal(w.At) {
			t.Errorf("entry %d round-tripped as %+v, want %+v", i, g, w)
		}
	}
	// The counter must still travel too — the alert quotes both.
	if got.PaidWakeBusy != 2 || got.PaidWakeAttempts != 4 {
		t.Errorf("paid counters = %d/%d, want 2/4", got.PaidWakeBusy, got.PaidWakeAttempts)
	}
}

// TestE2E_ControlServerAuthorizeWakeBalanceFail verifies that
// ControlServer.AuthorizeWake returns ok=false reason=balance when balance=false,
// over a real mTLS round-trip.
func TestE2E_ControlServerAuthorizeWakeBalanceFail(t *testing.T) {
	dir := t.TempDir()
	writeCerts(t, dir, []string{"localhost"})

	// balance=false → should get ok=false reason=balance
	ctlAddr := startControlServer(t, dir, e2eGates{balanceOK: false})

	conn := dialClient(t, dir, ctlAddr)
	cli := clusterv1.NewControlServiceClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resp, err := cli.AuthorizeWake(ctx, &clusterv1.AuthorizeWakeRequest{ServerId: "e2e-srv-2"})
	if err != nil {
		t.Fatalf("AuthorizeWake: %v", err)
	}
	if resp.Ok {
		t.Fatalf("expected ok=false (balance=0), got ok=true")
	}
	if resp.Reason != "balance" {
		t.Errorf("reason: got %q, want \"balance\"", resp.Reason)
	}
}

// TestE2E_ControlServerAuthorizeWakeOK verifies the positive case: balance=true
// → AuthorizeWake returns ok=true over mTLS.
func TestE2E_ControlServerAuthorizeWakeOK(t *testing.T) {
	dir := t.TempDir()
	writeCerts(t, dir, []string{"localhost"})

	ctlAddr := startControlServer(t, dir, e2eGates{balanceOK: true})

	conn := dialClient(t, dir, ctlAddr)
	cli := clusterv1.NewControlServiceClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resp, err := cli.AuthorizeWake(ctx, &clusterv1.AuthorizeWakeRequest{ServerId: "e2e-srv-3"})
	if err != nil {
		t.Fatalf("AuthorizeWake: %v", err)
	}
	if !resp.Ok {
		t.Errorf("expected ok=true, got ok=false reason=%q", resp.Reason)
	}
}

// TestE2E_MTLSRejectsUntrustedClient verifies that a client from a different CA
// is rejected at the TLS layer (codes.Unimplemented would mean the handshake
// passed — that would be a failure).
func TestE2E_MTLSRejectsUntrustedClient(t *testing.T) {
	serverDir := t.TempDir()
	clientDir := t.TempDir()
	writeCerts(t, serverDir, []string{"localhost"})
	writeCerts(t, clientDir, []string{"localhost"})

	// NodeServer trusts serverDir CA; client uses clientDir CA (different root).
	ctrl := &e2eController{}
	nodeAddr := startNodeServiceServer(t, serverDir, ctrl)

	// Build client with the WRONG CA (clientDir).
	cc, err := cluster.ClientCreds(
		filepath.Join(clientDir, "ca.pem"),
		filepath.Join(clientDir, "cert.pem"),
		filepath.Join(clientDir, "key.pem"),
		"localhost",
	)
	if err != nil {
		t.Fatalf("ClientCreds: %v", err)
	}
	conn, err := grpc.NewClient(nodeAddr, grpc.WithTransportCredentials(cc))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, rpcErr := clusterv1.NewNodeServiceClient(conn).GetCapacity(ctx, &clusterv1.Empty{})
	if rpcErr == nil {
		t.Fatal("expected TLS rejection, got nil error")
	}
	if status.Code(rpcErr) == codes.Unimplemented {
		t.Fatalf("RPC reached the gRPC layer — mTLS rejection did NOT fire: %v", rpcErr)
	}
	t.Logf("untrusted client correctly rejected: %v", rpcErr)
}

// TestNodeServerAsyncPowerHandlers verifies the agent-side NodeServer RPCs for
// the panel path (Task 5): HibernateAsync forwards to the controller's
// non-blocking stop, and RestartAsync stores the pushed spec (DB-less agent)
// before forwarding to the controller's non-blocking stop-then-start.
func TestNodeServerAsyncPowerHandlers(t *testing.T) {
	ctrl := &e2eController{}
	n, as := newTestNodeServer(t, ctrl)

	if _, err := n.HibernateAsync(context.Background(), &clusterv1.IdRequest{Id: "s1"}); err != nil {
		t.Fatalf("HibernateAsync: %v", err)
	}
	if len(ctrl.hibernateAsyncCalled) != 1 || ctrl.hibernateAsyncCalled[0] != "s1" {
		t.Fatalf("ctrl.HibernateAsync calls = %v, want [s1]", ctrl.hibernateAsyncCalled)
	}

	spec := &clusterv1.ServerSpec{Id: "s2", RamMb: 2048}
	if _, err := n.RestartAsync(context.Background(), &clusterv1.StartRequest{Spec: spec}); err != nil {
		t.Fatalf("RestartAsync: %v", err)
	}
	if len(ctrl.restartAsyncCalled) != 1 || ctrl.restartAsyncCalled[0] != "s2" {
		t.Fatalf("ctrl.RestartAsync calls = %v, want [s2]", ctrl.restartAsyncCalled)
	}
	// RestartAsync must persist the pushed spec into the DB-less agent's
	// AgentStore (the same store.Put the RPC handler calls before forwarding
	// to the controller) — mirrors TestNodeServer_Deprovision_RemovesFromStore's
	// pattern of asserting store state after the RPC.
	got, ok := as.Spec("s2")
	if !ok {
		t.Fatal("expected spec for s2 to be stored in AgentStore after RestartAsync")
	}
	if got.RamMB != 2048 {
		t.Errorf("stored spec RamMB = %d, want 2048", got.RamMB)
	}
}
