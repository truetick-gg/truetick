package rcon

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// tenantDataDir makes <root>/.rcon look like what it would be if a server's id
// were ".rcon" (a raw-API create from before files.ValidateServerID refused a
// leading dot): a Minecraft data dir. Mode 0700 and our own uid, so on Linux
// the refusal below has to come from the contents, not from the owner or mode.
func tenantDataDir(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, ".rcon")
	if err := os.MkdirAll(filepath.Join(dir, "world"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("rcon.password=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The node key is never written into — or read from — a <dataRoot>/.rcon that
// is some server's data dir (delta review, rcon-dir-precheck): its tenant owns
// the directory, so they could read or replace the key and the salts, and then
// compute every per-server password on the node. Such a directory is refused
// with ErrStateDir, and nothing is written into it.
func TestNodeKeyIsNeverKeptInAServersDataDir(t *testing.T) {
	root := t.TempDir()
	dir := tenantDataDir(t, root)
	if _, err := LoadOrCreateKey(KeyPath(root)); !errors.Is(err, ErrStateDir) {
		t.Fatalf("LoadOrCreateKey in a server's data dir: %v, want ErrStateDir", err)
	}
	if err := AssignSalt(root, 26600, "a", testSalt); !errors.Is(err, ErrStateDir) {
		t.Fatalf("AssignSalt in a server's data dir: %v, want ErrStateDir", err)
	}
	if _, err := EnsureSalt(root, 26600, "a", NewSalt); !errors.Is(err, ErrStateDir) {
		t.Fatalf("EnsureSalt in a server's data dir: %v, want ErrStateDir", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 2 || names[0] != "server.properties" || names[1] != "world" {
		t.Fatalf("the server's data dir now holds %q, want only its own server.properties and world", names)
	}
}

// A key planted in such a directory is not read either: loading it would hand
// the node every password its planter can compute.
func TestNodeKeyIsNotReadFromAServersDataDir(t *testing.T) {
	root := t.TempDir()
	dir := tenantDataDir(t, root)
	planted := bytes.Repeat([]byte{0xab}, 32)
	if err := os.WriteFile(filepath.Join(dir, "key"), []byte(hex.EncodeToString(planted)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := LoadOrCreateKey(KeyPath(root))
	if !errors.Is(err, ErrStateDir) {
		t.Fatalf("LoadOrCreateKey = %x, %v; want ErrStateDir", key, err)
	}
}

// A <dataRoot>/.rcon that is not a directory at all is refused, not written
// through or replaced.
func TestStateDirThatIsAFileIsRefused(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".rcon")
	if err := os.WriteFile(path, []byte("not a dir\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(KeyPath(root)); !errors.Is(err, ErrStateDir) {
		t.Fatalf("LoadOrCreateKey with .rcon a file: %v, want ErrStateDir", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "not a dir\n" {
		t.Fatalf(".rcon file = %q, want it untouched", b)
	}
}

// The directory is marked as the node's RCON state when it is created, so a
// later start can tell it from a directory someone else made.
func TestStateDirIsMarkedWhenCreated(t *testing.T) {
	root := t.TempDir()
	if _, err := LoadOrCreateKey(KeyPath(root)); err != nil {
		t.Fatalf("LoadOrCreateKey on a fresh node: %v", err)
	}
	fi, err := os.Lstat(filepath.Join(root, ".rcon", stateMarker))
	if err != nil {
		t.Fatalf("no marker in a freshly created .rcon: %v", err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("marker mode = %v, want a regular file", fi.Mode())
	}
}

// A .rcon from before the marker existed holds only what this package writes —
// the key, damaged keys moved aside, port salts, and temp files a crash left —
// so it is adopted: the key in it is the node's key and must load unchanged
// (a new key would cut the platform's RCON to every running server).
func TestUnmarkedStateDirOfOurOwnIsAdopted(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".rcon")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"key":                          hex.EncodeToString(testKey) + "\n",
		"key.damaged-20260923T120000Z": "storage-type: mysql\n",
		"port-26600":                   hex.EncodeToString(testSalt) + " a\n",
		"port-26601":                   hex.EncodeToString(otherSalt) + "\n",
		".port-26600-1234567":          "half a salt",
		".key-7654321":                 "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key, err := LoadOrCreateKey(KeyPath(root))
	if err != nil {
		t.Fatalf("LoadOrCreateKey over an unmarked state dir of our own: %v", err)
	}
	if !bytes.Equal(key, testKey) {
		t.Fatalf("key = %x, want the one already on disk %x", key, testKey)
	}
	if _, err := os.Lstat(filepath.Join(dir, stateMarker)); err != nil {
		t.Fatalf("adopted state dir was not marked: %v", err)
	}
}
