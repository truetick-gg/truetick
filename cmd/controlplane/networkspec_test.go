package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/registry"
	"mchost/internal/store"
)

// specStore is a registry.ServerStore whose only implemented methods are the
// five a spec read touches. The embedded nil interface makes any other call
// panic loudly rather than quietly returning a zero value.
type specStore struct {
	registry.ServerStore
	rows     map[string]store.Server
	authMode map[string]string
	proxyOn  map[string]string // nodeID -> proxy server id, for network net-1
}

func (s *specStore) ListServers(context.Context) ([]store.Server, error) {
	out := make([]store.Server, 0, len(s.rows))
	for _, v := range s.rows {
		out = append(out, v)
	}
	return out, nil
}

func (s *specStore) GetServer(_ context.Context, id string) (store.Server, error) {
	v, ok := s.rows[id]
	if !ok {
		return store.Server{}, errors.New("no rows")
	}
	return v, nil
}

func (s *specStore) NetworkAuthMode(_ context.Context, networkID string) (string, error) {
	return s.authMode[networkID], nil
}

func (s *specStore) NetworkProxyForNode(_ context.Context, _, nodeID string) (string, error) {
	return s.proxyOn[nodeID], nil
}

func (s *specStore) BackendsOnNode(_ context.Context, networkID, nodeID string) ([]string, error) {
	var out []string
	for id, v := range s.rows {
		if v.Type != "VELOCITY" && v.NetworkID == networkID && v.NodeID == nodeID {
			out = append(out, id)
		}
	}
	return out, nil
}

// controlNodeNetwork is a network living entirely on the control node itself
// (na-1 per docs/ops/fleet.md is both the control node and a data-plane node
// with tenants) — the exact shape C3 says the arc was dead for.
func controlNodeNetwork() *specStore {
	return &specStore{
		rows: map[string]store.Server{
			"px-na": {ID: "px-na", Container: "mc_px-na", Type: "VELOCITY", Version: "1.20.6", RamMB: 1024, State: "hibernated", NodeID: "na-1", Hostname: "px.example.gg", NetworkID: "net-1"},
			"b1":    {ID: "b1", Container: "mc_b1", Type: "PAPER", Version: "1.20.6", RamMB: 2048, State: "hibernated", NodeID: "na-1", Hostname: "b1.example.gg", NetworkID: "net-1", NetworkPort: 30001},
		},
		authMode: map[string]string{"net-1": "offline"},
		proxyOn:  map[string]string{"na-1": "px-na"},
	}
}

type noMods struct{}

func (noMods) ListServerMods(context.Context, string) ([]store.ServerMod, error) { return nil, nil }

func specTestProvisioner(t *testing.T, dataRoot string) *provision.Provisioner {
	t.Helper()
	return provision.New(lifecycle.NewFakeEngine(), provision.NewPortAllocator(25600, 25699), provision.Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: t.TempDir(),
	}, noMods{})
}

// The whole seam, end to end: store row → the control node's own spec read →
// ServerSpec wire round-trip → provisioner → disk. This is the level the
// whole-branch review said nothing tested: every existing renderer test hands
// it a store.Server built by hand with the network fields already filled in,
// so none could notice that no real read path ever filled them.
func TestControlNodeSpecReadRendersProxyConfigThroughToDisk(t *testing.T) {
	ctx := context.Background()
	cache, err := registry.New(ctx, controlNodeNetwork())
	if err != nil {
		t.Fatal(err)
	}
	dataRoot := t.TempDir()
	prov := specTestProvisioner(t, dataRoot)
	seedStockVelocityToml(t, dataRoot, "px-na")

	srv, ok := cache.GetServerForSpec(ctx, "px-na")
	if !ok {
		t.Fatal("proxy not found")
	}
	// The wire round-trip an agent node's copy goes through. On the control
	// node itself the spec never leaves the process, but the fields have to
	// survive both routes identically.
	srv = cluster.StoreFromSpec(cluster.SpecFromStore(srv))

	if _, err := prov.Provision(ctx, srv, nil); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	got := mustRead(t, filepath.Join(dataRoot, "px-na", "velocity.toml"))
	if !strings.Contains(got, `b1 = "172.17.0.1:30001"`) {
		t.Fatalf("no managed [servers] entry rendered — the proxy render was a no-op:\n%s", got)
	}
	if !strings.Contains(got, "online-mode = false") {
		t.Fatalf("offline network must render online-mode = false:\n%s", got)
	}
}

// The backend half of the same seam: its forwarding block can only be
// rendered if the read filled BOTH the auth mode and the proxy id whose data
// dir holds forwarding.secret.
func TestControlNodeSpecReadRendersBackendConfigThroughToDisk(t *testing.T) {
	ctx := context.Background()
	cache, err := registry.New(ctx, controlNodeNetwork())
	if err != nil {
		t.Fatal(err)
	}
	dataRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "px-na"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "px-na", "forwarding.secret"), []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prov := specTestProvisioner(t, dataRoot)

	srv, ok := cache.GetServerForSpec(ctx, "b1")
	if !ok {
		t.Fatal("backend not found")
	}
	srv = cluster.StoreFromSpec(cluster.SpecFromStore(srv))

	if _, err := prov.Provision(ctx, srv, nil); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	got := mustRead(t, filepath.Join(dataRoot, "b1", "config", "paper-global.yml"))
	if !strings.Contains(got, "enabled: true") || !strings.Contains(got, "s3cret") {
		t.Fatalf("no managed forwarding block rendered — the backend render was a no-op:\n%s", got)
	}
	props := mustRead(t, filepath.Join(dataRoot, "b1", "server.properties"))
	if !strings.Contains(props, "online-mode=false") {
		t.Fatalf("a network backend must be handed to the proxy for auth:\n%s", props)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
