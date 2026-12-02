package provision

import (
	"context"
	"encoding/hex"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// rconTestKey is a fixed node RCON key, bytes 0x00..0x1f. With the port
// assignment salt pinned to bytes 0x00..0x0f (pinRconSalt), the passwords the
// tests below expect were computed outside this code (python hmac and openssl
// dgst -hmac agree), see internal/rcon/perserver_test.go:
//
//	RCON host port 26600 -> aef67d02b55a24b74d1d7c47b2c11fa4
//	RCON host port 26601 -> f070fe8acbdc42a3411df514e1ace498
func rconTestKey() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i)
	}
	return k
}

// pinRconSalt makes every port assignment in this test draw the same salt,
// bytes 0x00..0x0f, so the expected passwords can be literals computed outside
// this code (rconTestKey). Production draws a fresh random salt per assignment
// (rcon.NewSalt) — exactly what the port-reuse tests below rely on, so they
// never pin it.
func pinRconSalt(t *testing.T) {
	t.Helper()
	orig := rconSalt
	rconSalt = func() ([]byte, error) {
		s := make([]byte, 16)
		for i := range s {
			s[i] = byte(i)
		}
		return s, nil
	}
	t.Cleanup(func() { rconSalt = orig })
}

const legacyNodePassword = "legacy-node-pw"

func rconCfg(root string, key []byte) Config {
	return Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6",
		RconPassword: legacyNodePassword, RconKey: key,
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: root, BackupRoot: root,
	}
}

// api-01: two servers on one node must not share an RCON password, and neither
// may carry a node-wide secret (the node key, or the legacy node password that
// every container used to get) — reading your own RCON_PASSWORD must not open
// a neighbour's RCON.
func TestRconPasswordPerServer(t *testing.T) {
	pinRconSalt(t)
	eng := lifecycle.NewFakeEngine()
	key := rconTestKey()
	p := New(eng, NewPortAllocator(25600, 25699), rconCfg(t.TempDir(), key), nil)

	want := map[string]struct {
		rconPort int
		password string
	}{
		"mc_a": {26600, "aef67d02b55a24b74d1d7c47b2c11fa4"},
		"mc_b": {26601, "f070fe8acbdc42a3411df514e1ace498"},
	}
	for _, id := range []string{"a", "b"} {
		srv := store.Server{ID: id, Container: "mc_" + id, Type: "PAPER", Version: "1.20.6", RamMB: 4096}
		if _, err := p.Provision(context.Background(), srv, nil); err != nil {
			t.Fatalf("provision %s: %v", id, err)
		}
	}
	got := map[string]string{}
	for name, w := range want {
		spec, ok := eng.Created(name)
		if !ok {
			t.Fatalf("%s not created", name)
		}
		if spec.RconHostPort != w.rconPort {
			t.Fatalf("%s RCON host port = %d, want %d", name, spec.RconHostPort, w.rconPort)
		}
		pw := spec.Env["RCON_PASSWORD"]
		if pw != w.password {
			t.Errorf("%s RCON_PASSWORD = %q, want %q", name, pw, w.password)
		}
		if pw == legacyNodePassword || pw == hex.EncodeToString(key) {
			t.Errorf("%s RCON_PASSWORD %q is a node-wide secret", name, pw)
		}
		got[name] = pw
	}
	if got["mc_a"] == got["mc_b"] {
		t.Fatalf("two servers on one node share RCON password %q", got["mc_a"])
	}
}

// A node that has no key (none loaded) keeps today's behaviour exactly: the
// node-wide password, as configured. Nothing is derived from an empty key.
func TestSpecWithoutRconKeyKeepsNodePassword(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699), rconCfg(t.TempDir(), nil), nil)
	srv := store.Server{ID: "a", Container: "mc_a", Type: "PAPER", Version: "1.20.6", RamMB: 4096}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}
	spec, _ := eng.Created("mc_a")
	if got := spec.Env["RCON_PASSWORD"]; got != legacyNodePassword {
		t.Fatalf("RCON_PASSWORD = %q, want the configured node password %q", got, legacyNodePassword)
	}
}

// The rollout path: a container created before per-server passwords carries the
// node-wide password. RCON_PASSWORD is a managed env key, so the next
// EnsureCurrent (every start and wake) sees drift and recreates the container
// with the server's own password — no manual step per server.
func TestEnsureCurrentMovesLegacyContainerToItsOwnPassword(t *testing.T) {
	pinRconSalt(t)
	eng := lifecycle.NewFakeEngine()
	root := t.TempDir()
	srv := store.Server{ID: "a", Container: "mc_a", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}

	before := New(eng, NewPortAllocator(25600, 25699), rconCfg(root, nil), nil)
	addr, err := before.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	if spec, _ := eng.Created("mc_a"); spec.Env["RCON_PASSWORD"] != legacyNodePassword {
		t.Fatalf("setup: legacy container has RCON_PASSWORD %q", spec.Env["RCON_PASSWORD"])
	}

	after := New(eng, NewPortAllocator(25600, 25699), rconCfg(root, rconTestKey()), nil)
	if err := after.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("EnsureCurrent: %v", err)
	}
	if n := eng.Creates("mc_a"); n != 2 {
		t.Fatalf("container created %d times, want 2 (recreated for the new password)", n)
	}
	spec, _ := eng.Created("mc_a")
	if got := spec.Env["RCON_PASSWORD"]; got != "aef67d02b55a24b74d1d7c47b2c11fa4" {
		t.Fatalf("recreated RCON_PASSWORD = %q, want the server's own password", got)
	}
}
