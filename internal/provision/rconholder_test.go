package provision

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/rcon"
	"mchost/internal/store"
)

// A port's salt must not outlive the server it was drawn for (delta review,
// rcon-stale-salt-reuse). Only Provision starts a new assignment, but a port can
// reach a new server without it: during a rollback to an image without
// per-server passwords, the old image deletes X — its deprovision knows nothing
// of <dataRoot>/.rcon — and hands X's freed port (the allocator's lowest free
// one) to Y without recording a salt. After the roll-forward, Y's first start
// must not derive its password from X's salt: X's tenant read the password
// derived from it, and on the shared bridge (R-N1 not done) that password is
// all that stands between X's other servers and Y's RCON.
func TestPortHandedOutWithoutProvisionGetsANewPasswordAtItsFirstStart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	release := New(eng, NewPortAllocator(25600, 25699), rconCfg(root, rconTestKey()), nil)
	// The old image: a node without a key, which never reads or writes .rcon.
	rollback := New(eng, NewPortAllocator(25600, 25699), rconCfg(root, nil), nil)

	x := store.Server{ID: "x", Container: "mc_x", Type: "PAPER", Version: "1.20.6", RamMB: 2048, State: "hibernated"}
	x.Addr = provisionAndStart(t, release, x)
	specX, _ := eng.Created("mc_x")
	pwX := specX.Env["RCON_PASSWORD"]

	if err := rollback.Deprovision(ctx, x); err != nil {
		t.Fatalf("old image deletes X: %v", err)
	}
	y := store.Server{ID: "y", Container: "mc_y", Type: "PAPER", Version: "1.20.6", RamMB: 2048, State: "hibernated"}
	addrY, err := rollback.Provision(ctx, y, nil)
	if err != nil {
		t.Fatalf("old image creates Y: %v", err)
	}
	if addrY != x.Addr {
		t.Fatalf("setup: Y got %s, X had %s — this test needs the port reused", addrY, x.Addr)
	}
	y.Addr = addrY

	// Roll forward: Y's first start on the release.
	if err := release.EnsureCurrent(ctx, y); err != nil {
		t.Fatalf("Y's first start on the release: %v", err)
	}
	specY, _ := eng.Created("mc_y")
	pwY := specY.Env["RCON_PASSWORD"]
	if pwY == "" || pwY == legacyNodePassword {
		t.Fatalf("Y's RCON_PASSWORD = %q, want a password of its own", pwY)
	}
	if pwY == pwX {
		t.Fatalf("Y started on X's old port with X's RCON password %q", pwY)
	}
	assertDialerDerives(t, root, rconPortOf(t, y.Addr), pwY)
}

// The same for Pumpkin, whose RCON password lives in pumpkin.toml: the old
// image seeds Y's file with the legacy password, and the release's first start
// re-stamps it — with a password of Y's own, not one derived from X's salt.
func TestPumpkinPortHandedOutWithoutProvisionGetsANewPasswordAtItsFirstStart(t *testing.T) {
	noPumpkinChown(t)
	ctx := context.Background()
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	release := pumpkinProv(t, eng, root, rconTestKey())
	rollback := pumpkinProv(t, eng, root, nil)

	x := store.Server{ID: "pkx", Container: "mc_pkx", Type: "PUMPKIN", RamMB: 4096, State: "hibernated"}
	x.Addr = provisionAndStart(t, release, x)
	pwX := pumpkinTomlPassword(t, root, "pkx")

	if err := rollback.Deprovision(ctx, x); err != nil {
		t.Fatalf("old image deletes X: %v", err)
	}
	y := store.Server{ID: "pky", Container: "mc_pky", Type: "PUMPKIN", RamMB: 4096, State: "hibernated"}
	addrY, err := rollback.Provision(ctx, y, nil)
	if err != nil {
		t.Fatalf("old image creates Y: %v", err)
	}
	if addrY != x.Addr {
		t.Fatalf("setup: Y got %s, X had %s — this test needs the port reused", addrY, x.Addr)
	}
	y.Addr = addrY

	if err := release.EnsureCurrent(ctx, y); err != nil {
		t.Fatalf("Y's first start on the release: %v", err)
	}
	pwY := pumpkinTomlPassword(t, root, "pky")
	if pwY == legacyNodePassword {
		t.Fatalf("Y's pumpkin.toml still carries the legacy password")
	}
	if pwY == pwX {
		t.Fatalf("Y's pumpkin.toml on X's old port carries X's RCON password %q", pwY)
	}
	assertDialerDerives(t, root, rconPortOf(t, y.Addr), pwY)
}

// A salt file that names no server — a bare hex salt, as the first cut of
// per-server passwords wrote it — cannot show whose assignment it was, so the
// next start of the server on that port replaces it. The new password reaches
// the container because RCON_PASSWORD is a managed env key: EnsureCurrent sees
// the drift and recreates the container.
func TestEnsureCurrentReplacesASaltThatNamesNoServer(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699), rconCfg(root, rconTestKey()), nil)
	srv := store.Server{ID: "a", Container: "mc_a", Type: "PAPER", Version: "1.20.6", RamMB: 2048, State: "hibernated"}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	srv.Addr = addr
	rconPort := rconPortOf(t, addr)
	before, _ := eng.Created("mc_a")
	old, err := rcon.ReadSalt(root, rconPort)
	if err != nil {
		t.Fatalf("setup: read the assignment's salt: %v", err)
	}
	if err := os.WriteFile(rcon.SaltPath(root, rconPort), []byte(hex.EncodeToString(old)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := p.EnsureCurrent(ctx, srv); err != nil {
		t.Fatalf("EnsureCurrent: %v", err)
	}
	if n := eng.Creates("mc_a"); n != 2 {
		t.Fatalf("container created %d times, want 2 (recreated with the new password)", n)
	}
	after, _ := eng.Created("mc_a")
	if after.Env["RCON_PASSWORD"] == before.Env["RCON_PASSWORD"] {
		t.Fatalf("RCON_PASSWORD kept %q, the password of a salt that names no server", after.Env["RCON_PASSWORD"])
	}
	assertDialerDerives(t, root, rconPort, after.Env["RCON_PASSWORD"])
}

// Deleting a server forgets its port's salt: nothing is left under .rcon for
// whoever the port goes to next, however they get it. The server is passed the
// way every production caller passes it — id and container name, no addr
// (cluster.localNode.DeprovisionID, clustersvc.NodeServer.Deprovision) — so the
// salt has to be found by the server id it records, not by port.
func TestDeprovisionForgetsTheServersSalt(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := New(lifecycle.NewFakeEngine(), NewPortAllocator(25600, 25699), rconCfg(root, rconTestKey()), nil)
	srv := store.Server{ID: "a", Container: "mc_a", Type: "PAPER", Version: "1.20.6", RamMB: 2048}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	path := rcon.SaltPath(root, rconPortOf(t, addr))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("setup: no salt recorded at %s: %v", path, err)
	}
	if err := p.Deprovision(ctx, store.Server{ID: "a", Container: "mc_a"}); err != nil {
		t.Fatalf("Deprovision: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("salt of the deleted server's port after Deprovision: %v, want none", err)
	}
}

// Deleting a server never takes another server's salt with it. Here x's port
// has already gone to y through Provision (a new assignment, y's own salt) —
// say an agent re-provision moved x and the control DB still names x's old
// port. Removing y's salt would leave the platform unable to derive y's
// password: no console, no live stats, no save-all until y's next start.
func TestDeprovisionLeavesASaltDrawnForAnotherServer(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := New(lifecycle.NewFakeEngine(), NewPortAllocator(25600, 25699), rconCfg(root, rconTestKey()), nil)
	x := store.Server{ID: "x", Container: "mc_x", Type: "PAPER", Version: "1.20.6", RamMB: 2048}
	addrX, err := p.Provision(ctx, x, nil)
	if err != nil {
		t.Fatalf("provision x: %v", err)
	}
	portX, err := HostPort(addrX)
	if err != nil {
		t.Fatal(err)
	}
	p.ReleasePort(portX)
	y := store.Server{ID: "y", Container: "mc_y", Type: "PAPER", Version: "1.20.6", RamMB: 2048}
	addrY, err := p.Provision(ctx, y, nil)
	if err != nil {
		t.Fatalf("provision y: %v", err)
	}
	if addrY != addrX {
		t.Fatalf("setup: y got %s, x had %s — this test needs the port reused", addrY, addrX)
	}
	rconPort := rconPortOf(t, addrY)
	ySalt, err := rcon.ReadSalt(root, rconPort)
	if err != nil {
		t.Fatalf("setup: y's salt: %v", err)
	}

	if err := p.Deprovision(ctx, store.Server{ID: "x", Container: "mc_x"}); err != nil {
		t.Fatalf("Deprovision x: %v", err)
	}
	got, err := rcon.ReadSalt(root, rconPort)
	if err != nil || !bytes.Equal(got, ySalt) {
		t.Fatalf("y's salt after x was deleted = %x, %v; want y's %x kept", got, err, ySalt)
	}
}

// provisionAndStart provisions srv on p, persists its addr (releasing the port
// reservation, as the callers of Provision do) and runs the start path
// (EnsureCurrent) once. It returns the addr.
func provisionAndStart(t *testing.T, p *Provisioner, srv store.Server) string {
	t.Helper()
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("provision %s: %v", srv.ID, err)
	}
	port, err := HostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	p.ReleasePort(port)
	srv.Addr = addr
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("start %s: %v", srv.ID, err)
	}
	return addr
}

// rconPortOf is the RCON host port of a server at addr under rconCfg's offset.
func rconPortOf(t *testing.T, addr string) int {
	t.Helper()
	port, err := HostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	return port + 1000
}

// assertDialerDerives checks that the platform's dialer, which recomputes a
// server's password from the node key and the salt on disk (rcon.DialServer),
// arrives at want — otherwise the platform itself loses the server's RCON.
func assertDialerDerives(t *testing.T, root string, rconPort int, want string) {
	t.Helper()
	salt, err := rcon.ReadSalt(root, rconPort)
	if err != nil {
		t.Fatalf("the dialer finds no salt for port %d: %v", rconPort, err)
	}
	if got := rcon.ServerPassword(rconTestKey(), rconPort, salt); got != want {
		t.Fatalf("the dialer derives %q for port %d, the server was given %q", got, rconPort, want)
	}
}

var pumpkinPasswordLine = regexp.MustCompile(`(?m)^password = "([^"]*)"$`)

// pumpkinTomlPassword reads the RCON password out of server id's pumpkin.toml.
func pumpkinTomlPassword(t *testing.T, root, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, id, "pumpkin.toml"))
	if err != nil {
		t.Fatalf("read %s's pumpkin.toml: %v", id, err)
	}
	m := pumpkinPasswordLine.FindStringSubmatch(string(b))
	if m == nil {
		t.Fatalf("%s's pumpkin.toml has no password line:\n%s", id, b)
	}
	return m[1]
}
