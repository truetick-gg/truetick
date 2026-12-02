package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// These tests sit at the Provision/EnsureCurrent seam on purpose. Every test
// in networkconfig_test.go exercises ONE of the two renderers directly, so
// none of them can say anything about WHICH renderer a given server reaches —
// the whole-branch review's C1 (the proxy render was gated on Type while the
// backend render was called unconditionally, so a networked VELOCITY proxy
// could not start at all) was invisible to all of them.

// netProvisioner builds a Provisioner whose DataRoot is a caller-supplied
// directory, so a test can look at what actually landed on disk. (ensureProv
// in ensure_test.go allocates its own temp root and never hands it back.)
func netProvisioner(t *testing.T, eng lifecycle.Engine, dataRoot string) *Provisioner {
	t.Helper()
	return New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: t.TempDir(),
	}, &fixedMods{})
}

// networkedProxy is a VELOCITY proxy that is itself a member of its network —
// the shape migration 0066's backfill and AddProxyToNetwork both produce, and
// the shape specForWatch stamps NetworkAuthMode onto without any type gate.
func networkedProxy() store.Server {
	return store.Server{
		ID: "px-eu", Container: "mc_px-eu", Type: "VELOCITY", Version: "1.20.6",
		RamMB: 1024, State: "hibernated",
		NetworkID: "net-1", NetworkAuthMode: "premium", NetworkMembersComplete: true,
		NetworkMembers: []store.NetworkMember{{Name: "b1", Port: 30001}},
	}
}

// networkedBackend is the mirror case: a Paper backend of the same network.
func networkedBackend() store.Server {
	return store.Server{
		ID: "b1", Container: "mc_b1", Type: "PAPER", Version: "1.20.6",
		RamMB: 2048, State: "hibernated",
		NetworkID: "net-1", NetworkAuthMode: "premium", ProxyServerID: "px-eu",
	}
}

// seedStockVelocityToml puts the config the itzg image downloads on a proxy's
// first boot into its data dir, which is now a PRECONDITION of any proxy
// render: the renderer splices into the image's own file and never creates one
// (writeProxyNetworkConfig's fourth no-op — a minimal file of ours makes the
// image skip its download and Velocity refuse to start, proven on DEV
// 2026-08-18). A routing test therefore has to stand for a proxy that has
// booted at least once.
func seedStockVelocityToml(t *testing.T, dataRoot, proxyID string) {
	t.Helper()
	dir := filepath.Join(dataRoot, proxyID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "velocity.toml"), proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
}

// seedProxySecret writes the forwarding.secret the itzg VELOCITY image drops
// into the proxy's data dir on first boot — what a backend's render reads.
func seedProxySecret(t *testing.T, dataRoot, proxyID string) {
	t.Helper()
	dir := filepath.Join(dataRoot, proxyID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "forwarding.secret"), []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A networked proxy must reach the PROXY renderer and only it. Before the
// type routing this reproduces the review's C1: Provision called
// writeBackendNetworkConfig unconditionally, that call saw a non-empty
// NetworkID + NetworkAuthMode, and networkBackendConfigEligible refused
// VELOCITY — a hard start failure telling the owner to detach their proxy
// from its own network.
func TestProvisionRendersProxyConfigForNetworkedVelocity(t *testing.T) {
	root := t.TempDir()
	p := netProvisioner(t, lifecycle.NewFakeEngine(), root)
	srv := networkedProxy()
	seedStockVelocityToml(t, root, srv.ID)

	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatalf("Provision of a networked proxy must succeed: %v", err)
	}

	dataDir := filepath.Join(root, srv.ID)
	got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml"))
	if !strings.Contains(got, `b1 = "172.17.0.1:30001"`) {
		t.Fatalf("proxy render did not produce the member entry:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backend renderer must not run for a proxy (paper-global.yml stat: %v)", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "server.properties")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backend renderer must not write server.properties for a proxy (stat: %v)", err)
	}
}

// EnsureCurrent is the path every wake takes, so the same routing has to hold
// there — it is the call that actually runs for a proxy the reconciler
// restarts after a node reboot.
func TestEnsureCurrentRendersProxyConfigForNetworkedVelocity(t *testing.T) {
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	p := netProvisioner(t, eng, root)
	srv := networkedProxy()
	seedStockVelocityToml(t, root, srv.ID)

	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	srv.Addr = addr
	// The composition changed while the proxy slept.
	srv.NetworkMembers = append(srv.NetworkMembers, store.NetworkMember{Name: "b2", Port: 30002})

	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("EnsureCurrent of a networked proxy must succeed: %v", err)
	}

	dataDir := filepath.Join(root, srv.ID)
	got := mustReadFile(t, filepath.Join(dataDir, "velocity.toml"))
	if !strings.Contains(got, `b2 = "172.17.0.1:30002"`) {
		t.Fatalf("EnsureCurrent did not re-render the [servers] block:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backend renderer must not run for a proxy (paper-global.yml stat: %v)", err)
	}
}

// The mirror direction: a networked PAPER backend must reach the BACKEND
// renderer and only it. writeProxyNetworkConfig is deliberately fail-closed on
// a wrong type (it has no no-op branch), so routing a backend into it would
// fail every backend's start — this test is what would go red if the routing
// were ever written the other way round.
func TestProvisionRendersBackendConfigForNetworkedPaper(t *testing.T) {
	root := t.TempDir()
	seedProxySecret(t, root, "px-eu")
	p := netProvisioner(t, lifecycle.NewFakeEngine(), root)
	srv := networkedBackend()

	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatalf("Provision of a networked backend must succeed: %v", err)
	}

	dataDir := filepath.Join(root, srv.ID)
	got := mustReadFile(t, filepath.Join(dataDir, "config", "paper-global.yml"))
	if !strings.Contains(got, "enabled: true") || !strings.Contains(got, "s3cret") {
		t.Fatalf("backend render did not produce the forwarding block:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "velocity.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("proxy renderer must not run for a backend (velocity.toml stat: %v)", err)
	}
}

func TestEnsureCurrentRendersBackendConfigForNetworkedPaper(t *testing.T) {
	root := t.TempDir()
	seedProxySecret(t, root, "px-eu")
	eng := lifecycle.NewFakeEngine()
	p := netProvisioner(t, eng, root)
	srv := networkedBackend()

	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	srv.Addr = addr
	srv.NetworkAuthMode = "offline" // the owner flipped the network's mode

	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("EnsureCurrent of a networked backend must succeed: %v", err)
	}

	dataDir := filepath.Join(root, srv.ID)
	got := mustReadFile(t, filepath.Join(dataDir, "config", "paper-global.yml"))
	if !strings.Contains(got, "online-mode: false") {
		t.Fatalf("EnsureCurrent did not re-render the forwarding block:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "velocity.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("proxy renderer must not run for a backend (velocity.toml stat: %v)", err)
	}
}
