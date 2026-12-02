//go:build unix && privileged

// Privileged, like internal/provision/pumpkin_owner_privileged_test.go: only a
// root process can hand a directory to a foreign uid — which is what itzg does
// to a server's /data on its first boot. Behind the build tag so an ordinary
// `go test ./...` never reports a pass it did not check. Run:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  go test -tags privileged ./internal/rcon/ -run TestStateDir -v

package rcon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A .rcon owned by another uid is refused even when it looks empty and private:
// its owner can replace anything placed in it, key included. uid 1000 is the
// game uid itzg hands a server's data dir to.
func TestStateDirOwnedByAnotherUIDIsRefused(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".rcon")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 1000, 1000); err != nil {
		t.Fatalf("chown (this test needs root): %v", err)
	}
	if _, err := LoadOrCreateKey(KeyPath(root)); !errors.Is(err, ErrStateDir) {
		t.Fatalf("LoadOrCreateKey in a .rcon owned by uid 1000: %v, want ErrStateDir", err)
	}
	if _, err := os.Lstat(KeyPath(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key written into a .rcon owned by uid 1000: %v", err)
	}
}
