package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/cluster"
	"mchost/internal/provision"
	"mchost/internal/registry"
	"mchost/internal/store"
)

// The four seams a ServerSpec can start its journey from on the control node
// — the lifecycle PreStart hook, the reconciler's reprovision, the move
// pipeline's re-provision on the destination, and the Router's spec lookup —
// each read GetServerForSpec, and NOTHING held them there. A reviewer swapped
// all four back to plain GetServer (whole-branch review C3 restored in full,
// C2 in half) and `go test ./cmd/controlplane/ -count=1` came back green:
// networkspec_test.go calls cache.GetServerForSpec itself, so it proves the
// composition works, never that production walks it.
//
// These tests call the PRODUCTION constructors. Reverting the read inside any
// of them has to turn one of them red, because that read is the only thing
// standing between a network member and a render that silently does nothing:
// both renderers treat a missing auth mode as the legitimate "not sourced yet,
// leave it alone" no-op, so the failure has no error, no log line, and
// last_active_at moves anyway.

// wiringStore is controlNodeNetwork's store plus the two writes the
// reprovision path performs after a successful provision. Kept next to the
// tests that need them rather than folded into specStore, so the spec-read
// fixture stays as narrow as its own doc claims.
type wiringStore struct {
	*specStore
}

func (s *wiringStore) SetServerAddr(_ context.Context, id, addr string) (store.Server, error) {
	row := s.rows[id]
	row.Addr = addr
	s.rows[id] = row
	return row, nil
}

// wiringFixture returns a cache over the control-node network fixture plus a
// provisioner rooted at a temp dir that already holds the proxy's
// forwarding.secret — everything the backend render needs to succeed, and
// nothing that would let it succeed for the wrong reason.
func wiringFixture(t *testing.T) (context.Context, *registry.Cache, *provision.Provisioner, string) {
	t.Helper()
	ctx := context.Background()
	rows := controlNodeNetwork()
	// Both rows need an addr: EnsureCurrent derives the host port from it, and
	// the reprovision path writes it back through the store.
	for id, row := range rows.rows {
		row.Addr = "0.0.0.0:2560" + id[len(id)-1:]
		rows.rows[id] = row
	}
	cache, err := registry.New(ctx, &wiringStore{specStore: rows})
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
	seedStockVelocityToml(t, dataRoot, "px-na")
	return ctx, cache, specTestProvisioner(t, dataRoot), dataRoot
}

// stockVelocityToml has the shape of the config the itzg image downloads on a
// proxy's first boot: root scalars, a [servers] table with a stock entry plus
// try, and the [forced-hosts] table that references it. Trimmed to what these
// seam tests need — the full live fixture is
// internal/provision/testdata/velocity-live.toml, where the render itself is
// tested against it.
const stockVelocityToml = `config-version = "2.8"
online-mode = true
player-info-forwarding-mode = "NONE"

[servers]
	lobby = "127.0.0.1:30066"
	# In what order we should try servers when a player logs in or is kicked from a server.
	try = ["lobby"]

[forced-hosts]
	"lobby.example.com" = ["lobby"]
`

// seedStockVelocityToml puts that file in the proxy's data dir, which is a
// PRECONDITION of any proxy render since the first live QA on DEV: the renderer
// splices into the image's own config and never creates one, because a minimal
// file of ours makes the image skip its download and leaves Velocity refusing
// to start (provision.writeProxyNetworkConfig's fourth no-op).
func seedStockVelocityToml(t *testing.T, dataRoot, proxyID string) {
	t.Helper()
	dir := filepath.Join(dataRoot, proxyID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "velocity.toml"), []byte(stockVelocityToml), 0o644); err != nil {
		t.Fatal(err)
	}
}

// assertBackendWired fails unless the backend's forwarding block reached disk.
// It reads the FILE, not the spec: the whole class this guards against is a
// read that returns a perfectly valid store.Server whose render then writes
// nothing.
func assertBackendWired(t *testing.T, dataRoot, seam string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dataRoot, "b1", "config", "paper-global.yml"))
	if err != nil {
		t.Fatalf("%s: config/paper-global.yml was never written — the render was a no-op, which is what an unenriched read looks like: %v", seam, err)
	}
	if !strings.Contains(string(got), "enabled: true") || !strings.Contains(string(got), "s3cret") {
		t.Fatalf("%s: no managed forwarding block on disk — the read handed the renderer a row with no auth mode and no proxy id:\n%s", seam, got)
	}
}

// Seam 1: the lifecycle PreStart hook. Every wake of every server on this node
// goes through it, including a metered backend waking on a player's join.
func TestPreStartHookRendersNetworkConfig(t *testing.T) {
	ctx, cache, prov, dataRoot := wiringFixture(t)
	// Create the container first: EnsureCurrent inspects the live env after
	// the render, and a missing container fails the call before the assertion
	// below could tell a no-op render from a broken fixture. The provision
	// itself is driven by the plain row, so it cannot be what writes the
	// block.
	plain, ok := cache.GetServer(ctx, "b1")
	if !ok {
		t.Fatal("backend not found")
	}
	if _, err := prov.Provision(ctx, plain, nil); err != nil {
		t.Fatalf("seed provision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "b1", "config", "paper-global.yml")); err == nil {
		t.Fatal("precondition: the plain-row provision already wrote the block, so this test could not tell the seams apart")
	}

	if err := preStartHook(cache, prov)(ctx, "b1"); err != nil {
		t.Fatalf("PreStart: %v", err)
	}
	assertBackendWired(t, dataRoot, "PreStart")
}

// Seam 2: the reconciler's reprovision — how a server whose container vanished
// (a node reboot, a stray docker rm) comes back.
func TestReprovisionRendersNetworkConfig(t *testing.T) {
	ctx, cache, prov, dataRoot := wiringFixture(t)
	if err := (reprovisioner{cache: cache, prov: prov}).Reprovision(ctx, "b1"); err != nil {
		t.Fatalf("Reprovision: %v", err)
	}
	assertBackendWired(t, dataRoot, "Reprovision")
}

// Seam 3: the move pipeline's re-provision on the DESTINATION node. This is
// the one where an unenriched read is most expensive — the server has just
// arrived on a node whose disk holds nothing of its own, so a no-op render
// leaves it with no forwarding config at all.
func TestMoverDepsProvisionRendersNetworkConfig(t *testing.T) {
	ctx, cache, prov, dataRoot := wiringFixture(t)
	localNode := cluster.NewLocalNode(nil, prov, nil, nil, nil, nil, nil, t.TempDir())
	router := cluster.NewRouter(
		func(string) (string, bool) { return "na-1", true },
		routerSpecOf(ctx, cache),
		map[string]cluster.NodeClient{"na-1": localNode},
	)

	if _, err := newMoverDeps(router, cache, nil, nil).Provision(ctx, "b1"); err != nil {
		t.Fatalf("Deps.Provision: %v", err)
	}
	assertBackendWired(t, dataRoot, "servermove Deps.Provision")
}

// Seam 4: the Router's spec lookup, which cluster/remote.go serialises onto
// the wire and clustersvc.AgentStore.Put makes the agent's WHOLE copy of the
// spec. An unenriched spec here does not merely miss the fields — it
// overwrites the enriched copy WatchServers already pushed (C2).
//
// Asserted through the wire round-trip and onto disk, not on the struct: the
// spec has to survive serialisation with the network fields intact, and the
// only proof that matters is a file with a forwarding block in it.
func TestRouterSpecOfCarriesTheNetworkFieldsThroughTheWire(t *testing.T) {
	ctx, cache, prov, dataRoot := wiringFixture(t)
	srv, ok := routerSpecOf(ctx, cache)("b1")
	if !ok {
		t.Fatal("backend not found")
	}
	srv = cluster.StoreFromSpec(cluster.SpecFromStore(srv))
	if _, err := prov.Provision(ctx, srv, nil); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	assertBackendWired(t, dataRoot, "Router specOf")
}

// The proxy half of seam 4: velocity.toml's managed [servers] block needs the
// member composition, which only lives in the PROXY's spec and is dropped
// wholesale by a plain read.
func TestRouterSpecOfCarriesTheProxyComposition(t *testing.T) {
	ctx, cache, prov, dataRoot := wiringFixture(t)
	srv, ok := routerSpecOf(ctx, cache)("px-na")
	if !ok {
		t.Fatal("proxy not found")
	}
	srv = cluster.StoreFromSpec(cluster.SpecFromStore(srv))
	if _, err := prov.Provision(ctx, srv, nil); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dataRoot, "px-na", "velocity.toml"))
	if err != nil {
		t.Fatalf("velocity.toml was never written — the proxy render was a no-op: %v", err)
	}
	if !strings.Contains(string(got), `b1 = "172.17.0.1:30001"`) {
		t.Fatalf("no managed [servers] entry — the spec reached the renderer with no member list:\n%s", got)
	}
}
