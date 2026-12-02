package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/rcon"
)

// captureLog sends the standard logger to a buffer for the rest of the test:
// the ALERT lines below are what the runbook (docs/ops/deploy.md
// §rcon-per-server) tells an operator to act on, so they are the behaviour.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return &buf
}

// A node key that went missing while port salts remain is recreated — the
// process still starts — but loudly (delta review, rcon-key-missing-silent): the
// new key derives a new password from every existing salt, and every container
// already running still carries the old one, so the platform has no RCON to any
// of them (console, live stats, save-all before a stop or a backup) until each
// one's next start. That is the restart wave of the runbook, and this line is
// what triggers it — the same as the damaged-key ALERT. The key goes missing
// by hand, or when .rcon is restored or copied without it (only port-*, say).
func TestLoadRconKeyAlertsWhenTheKeyWentMissingUnderExistingSalts(t *testing.T) {
	root := t.TempDir()
	var running config
	running.DataPlane.DataRoot = root
	if err := loadRconKey(&running); err != nil {
		t.Fatalf("first start: %v", err)
	}
	salt := bytes.Repeat([]byte{0x5a}, 16)
	for port, id := range map[int]string{26600: "a", 26601: "b"} {
		if err := rcon.AssignSalt(root, port, id, salt); err != nil {
			t.Fatalf("AssignSalt(%d): %v", port, err)
		}
	}
	if err := os.Remove(rcon.KeyPath(root)); err != nil {
		t.Fatal(err)
	}

	logs := captureLog(t)
	var c config
	c.DataPlane.DataRoot = root
	if err := loadRconKey(&c); err != nil {
		t.Fatalf("loadRconKey with the key gone: %v (want a new key, not a startup failure)", err)
	}
	if len(c.DataPlane.rconKey) != 32 || bytes.Equal(c.DataPlane.rconKey, running.DataPlane.rconKey) {
		t.Fatalf("key after the restart = %x, want a new 32-byte key", c.DataPlane.rconKey)
	}
	out := logs.String()
	if !strings.Contains(out, "ALERT rcon key was missing and has been recreated") {
		t.Fatalf("no ALERT for a key recreated under existing salts; log:\n%s", out)
	}
	if !strings.Contains(out, "2 port salts") {
		t.Fatalf("the ALERT does not say how many salts the new key orphans; log:\n%s", out)
	}
}

// The other way a key goes missing under its salts: .rcon comes back (a
// restore, a copy) with only the port-* files, no key and no marker. Such a
// directory still holds nothing but RCON state, so it is adopted rather than
// refused. The new key orphans every salt in it, and the ALERT names them, as
// for a key deleted by hand.
func TestLoadRconKeyAlertsWhenTheStateDirCameBackWithoutTheKey(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".rcon")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"port-26600", "port-26601"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("5a", 16)+" a\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	logs := captureLog(t)
	var c config
	c.DataPlane.DataRoot = root
	if err := loadRconKey(&c); err != nil {
		t.Fatalf("loadRconKey over a .rcon that came back without its key: %v (want a new key, not a startup failure)", err)
	}
	if len(c.DataPlane.rconKey) != 32 {
		t.Fatalf("key = %x, want a new 32-byte key", c.DataPlane.rconKey)
	}
	out := logs.String()
	if !strings.Contains(out, "ALERT rcon key was missing and has been recreated") || !strings.Contains(out, "2 port salts") {
		t.Fatalf("no ALERT naming the 2 salts the new key orphans; log:\n%s", out)
	}
}

// No ALERT where nothing is orphaned: a fresh node creates its key with no
// salts around, and a normal restart finds the key where it left it.
func TestLoadRconKeyStaysQuietOnAFreshNodeAndOnARestart(t *testing.T) {
	root := t.TempDir()
	logs := captureLog(t)
	for _, start := range []string{"fresh node", "restart"} {
		var c config
		c.DataPlane.DataRoot = root
		if err := loadRconKey(&c); err != nil {
			t.Fatalf("%s: %v", start, err)
		}
		if start == "fresh node" {
			if err := rcon.AssignSalt(root, 26600, "a", bytes.Repeat([]byte{0x5a}, 16)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if out := logs.String(); strings.Contains(out, "ALERT") {
		t.Fatalf("ALERT on a fresh node or a plain restart; log:\n%s", out)
	}
}

// A <dataRoot>/.rcon that is not this node's RCON state dir — here, a server's
// data dir — fails the start, loudly, and nothing is written into it (delta
// review, rcon-dir-precheck). Carrying on without the key would silently put
// every server of the node back on the shared legacy password at its next
// start; carrying on with a key kept in a tenant's directory would let that
// tenant compute every password on the node. Fail closed.
func TestLoadRconKeyFailsClosedOnAForeignStateDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".rcon")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("rcon.password=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	logs := captureLog(t)
	var c config
	c.DataPlane.DataRoot = root
	err := loadRconKey(&c)
	if !errors.Is(err, rcon.ErrStateDir) {
		t.Fatalf("loadRconKey over a server's data dir: %v, want ErrStateDir (a failed start)", err)
	}
	if c.DataPlane.rconKey != nil {
		t.Fatalf("a key was loaded from a refused state dir: %x", c.DataPlane.rconKey)
	}
	if _, err := os.Lstat(rcon.KeyPath(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key written into a server's data dir: %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "ALERT rcon state dir refused") {
		t.Fatalf("no ALERT for a refused state dir; log:\n%s", out)
	}
}
