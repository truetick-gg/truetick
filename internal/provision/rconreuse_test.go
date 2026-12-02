package provision

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/rcon"
	"mchost/internal/store"
)

// api-01, fix round 1: host ports are reused. DeleteServer hard-deletes the
// row, so the port drops out of `used`, and Allocate hands out the lowest free
// port — the very next server created on (or moved onto) the node gets it. Its
// RCON password must not be the one the port's previous holder read in its own
// env (or server.properties): with that, the previous holder's second server on
// the node would open the newcomer's RCON over the shared bridge. Real random
// salts here, nothing pinned.
func TestRconPasswordNotInheritedThroughAReusedPort(t *testing.T) {
	ctx := context.Background()
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699), rconCfg(t.TempDir(), rconTestKey()), nil)

	x := store.Server{ID: "attacker", Container: "mc_attacker", Type: "PAPER", Version: "1.20.6", RamMB: 2048, State: "hibernated"}
	addrX, err := p.Provision(ctx, x, nil)
	if err != nil {
		t.Fatalf("provision X: %v", err)
	}
	portX, err := HostPort(addrX)
	if err != nil {
		t.Fatal(err)
	}
	p.ReleasePort(portX) // the addr is persisted
	x.Addr = addrX
	// X starts (EnsureCurrent runs before every start): the env it runs with
	// now is what its tenant reads.
	if err := p.EnsureCurrent(ctx, x); err != nil {
		t.Fatalf("start X: %v", err)
	}
	specX, _ := eng.Created("mc_attacker")

	// X is deleted: container and data dir removed, row hard-deleted — so the
	// next provision's `used` no longer holds X's port.
	if err := p.Deprovision(ctx, x); err != nil {
		t.Fatalf("deprovision X: %v", err)
	}

	y := store.Server{ID: "victim", Container: "mc_victim", Type: "PAPER", Version: "1.20.6", RamMB: 2048}
	addrY, err := p.Provision(ctx, y, nil)
	if err != nil {
		t.Fatalf("provision Y: %v", err)
	}
	if addrY != addrX {
		t.Fatalf("setup: Y got %s, X had %s — this test needs the port reused", addrY, addrX)
	}
	specY, _ := eng.Created("mc_victim")
	pwX, pwY := specX.Env["RCON_PASSWORD"], specY.Env["RCON_PASSWORD"]
	if pwX == "" || pwY == "" {
		t.Fatalf("setup: RCON_PASSWORD X=%q Y=%q, want both set", pwX, pwY)
	}
	if pwX == pwY {
		t.Fatalf("Y on the reused port %s got X's RCON password %q", addrY, pwY)
	}
}

// The same for Pumpkin, whose RCON password lives in pumpkin.toml rather than
// the env. Provision renders that seed BEFORE it builds the container spec, so
// the new assignment's salt has to be recorded before the seed is written — a
// seed rendered from the previous holder's salt would hand the newcomer the
// previous holder's password.
func TestPumpkinRconPasswordNotInheritedThroughAReusedPort(t *testing.T) {
	noPumpkinChown(t)
	ctx := context.Background()
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	p := pumpkinProv(t, eng, root, rconTestKey())
	passwordLine := regexp.MustCompile(`(?m)^password = "([^"]*)"$`)
	seeded := func(id string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, id, "pumpkin.toml"))
		if err != nil {
			t.Fatalf("read %s's pumpkin.toml: %v", id, err)
		}
		m := passwordLine.FindStringSubmatch(string(b))
		if m == nil {
			t.Fatalf("%s's pumpkin.toml has no password line:\n%s", id, b)
		}
		return m[1]
	}

	x := store.Server{ID: "pkx", Container: "mc_pkx", Type: "PUMPKIN", RamMB: 4096, State: "hibernated"}
	addrX, err := p.Provision(ctx, x, nil)
	if err != nil {
		t.Fatalf("provision X: %v", err)
	}
	portX, err := HostPort(addrX)
	if err != nil {
		t.Fatal(err)
	}
	p.ReleasePort(portX)
	x.Addr = addrX
	seedX := seeded("pkx")
	// X starts: EnsureCurrent re-stamps the password line to the port's current
	// salt. What the file holds after that is what X's tenant reads — and a
	// fresh seed must already hold it, or the seed was rendered from a salt the
	// assignment then replaced.
	if err := p.EnsureCurrent(ctx, x); err != nil {
		t.Fatalf("start X: %v", err)
	}
	pwX := seeded("pkx")
	if pwX != seedX {
		t.Fatalf("X's first start moved its RCON password from %q to %q: the seed was not rendered from its own assignment", seedX, pwX)
	}
	if err := p.Deprovision(ctx, x); err != nil {
		t.Fatalf("deprovision X: %v", err)
	}

	y := store.Server{ID: "pky", Container: "mc_pky", Type: "PUMPKIN", RamMB: 4096}
	addrY, err := p.Provision(ctx, y, nil)
	if err != nil {
		t.Fatalf("provision Y: %v", err)
	}
	if addrY != addrX {
		t.Fatalf("setup: Y got %s, X had %s — this test needs the port reused", addrY, addrX)
	}
	if pwY := seeded("pky"); pwY == pwX {
		t.Fatalf("Y's pumpkin.toml on the reused port %s carries X's RCON password %q", addrY, pwY)
	}
}

// Once a port is assigned, its server's password stays put. EnsureCurrent runs
// before every start and wake; a password that moved there would recreate the
// container on every start (RCON_PASSWORD is a managed env key).
func TestEnsureCurrentKeepsTheAssignedPassword(t *testing.T) {
	ctx := context.Background()
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699), rconCfg(t.TempDir(), rconTestKey()), nil)
	srv := store.Server{ID: "a", Container: "mc_a", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(ctx, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	first, _ := eng.Created("mc_a")
	for i := 0; i < 2; i++ {
		if err := p.EnsureCurrent(ctx, srv); err != nil {
			t.Fatalf("EnsureCurrent #%d: %v", i+1, err)
		}
	}
	if n := eng.Creates("mc_a"); n != 1 {
		t.Fatalf("container created %d times, want 1 (nothing changed between starts)", n)
	}
	if now, _ := eng.Created("mc_a"); now.Env["RCON_PASSWORD"] != first.Env["RCON_PASSWORD"] {
		t.Fatalf("RCON_PASSWORD moved from %q to %q across starts", first.Env["RCON_PASSWORD"], now.Env["RCON_PASSWORD"])
	}
}

// A node without a key keeps today's behaviour with no new state on disk: no
// salt is recorded for a port whose password is the node-wide one anyway.
func TestProvisionWithoutRconKeyRecordsNoSalt(t *testing.T) {
	root := t.TempDir()
	p := New(lifecycle.NewFakeEngine(), NewPortAllocator(25600, 25699), rconCfg(root, nil), nil)
	srv := store.Server{ID: "a", Container: "mc_a", Type: "PAPER", Version: "1.20.6", RamMB: 4096}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".rcon")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("keyless provision left %s: %v", filepath.Join(root, ".rcon"), err)
	}
}

// The provisioner bakes a server's password into its container; the dialer
// (rcon.DialServer — console, stats, save-all before stop and backup)
// recomputes it from the address it dials and the salt on disk. They have to
// agree, which a real TCP round trip through DialServer proves: one password
// offered, accepted.
func TestDialerOpensAProvisionedServersRCON(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	rconPort := ln.Addr().(*net.TCPAddr).Port

	cfg := rconCfg(t.TempDir(), rconTestKey())
	cfg.RconPortOffset = rconPort / 2 // any offset works; this one puts the RCON port on the listener
	gamePort := rconPort - cfg.RconPortOffset
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(gamePort, gamePort), cfg, nil)
	addr, err := p.Provision(context.Background(), store.Server{ID: "a", Container: "mc_a", Type: "PAPER", Version: "1.20.6", RamMB: 2048}, nil)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	spec, _ := eng.Created("mc_a")
	if spec.RconHostPort != rconPort {
		t.Fatalf("setup: RCON host port = %d, want the listener's %d", spec.RconHostPort, rconPort)
	}
	offered := serveRconAuth(ln, spec.Env["RCON_PASSWORD"])

	ra, err := RconAddr(addr, cfg.RconPortOffset)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := rcon.DialServer(ra, rcon.Credentials{Key: cfg.RconKey, DataRoot: cfg.DataRoot, Legacy: cfg.RconPassword}, 2*time.Second)
	if err != nil {
		t.Fatalf("DialServer to the provisioned server: %v", err)
	}
	conn.Close()
	if got := offered(); len(got) != 1 || got[0] != spec.Env["RCON_PASSWORD"] {
		t.Fatalf("passwords offered = %q, want exactly the container's own", got)
	}
}

// serveRconAuth answers RCON auth packets on ln the way Paper does — the
// request id when the password is accept, -1 (then hang up) when it is not —
// and returns a func listing every password offered so far.
func serveRconAuth(ln net.Listener, accept string) func() []string {
	var mu sync.Mutex
	var offered []string
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var hdr [12]byte // size, request id, type
				if _, err := io.ReadFull(c, hdr[:]); err != nil {
					return
				}
				size := binary.LittleEndian.Uint32(hdr[0:4])
				if size < 10 || size > 4096 {
					return
				}
				body := make([]byte, size-8) // payload + two NULs
				if _, err := io.ReadFull(c, body); err != nil {
					return
				}
				pw := string(bytes.TrimRight(body, "\x00"))
				mu.Lock()
				offered = append(offered, pw)
				mu.Unlock()
				id := binary.LittleEndian.Uint32(hdr[4:8])
				if pw != accept {
					id = 0xFFFFFFFF // -1: wrong password
				}
				var out [14]byte
				binary.LittleEndian.PutUint32(out[0:4], 10)
				binary.LittleEndian.PutUint32(out[4:8], id)
				binary.LittleEndian.PutUint32(out[8:12], 2)
				c.Write(out[:])
			}(c)
		}
	}()
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), offered...)
	}
}
