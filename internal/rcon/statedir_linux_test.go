package rcon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A <dataRoot>/.rcon symlink is refused, not followed: whoever placed it chose
// where the node key would land.
func TestStateDirSymlinkIsRefused(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(root, ".rcon")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(KeyPath(root)); !errors.Is(err, ErrStateDir) {
		t.Fatalf("LoadOrCreateKey through a symlinked .rcon: %v, want ErrStateDir", err)
	}
	if err := AssignSalt(root, 26600, "a", testSalt); !errors.Is(err, ErrStateDir) {
		t.Fatalf("AssignSalt through a symlinked .rcon: %v, want ErrStateDir", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("the symlink's target now holds %d entries, want none", len(entries))
	}
}

// A .rcon open to group or others is not the directory this package makes
// (0700): Provision makes every server data dir 0755, so an empty one of those
// is exactly what a leading-dot server id would leave before its first boot.
func TestStateDirOpenToOthersIsRefused(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".rcon")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { // whatever the umask did
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(KeyPath(root)); !errors.Is(err, ErrStateDir) {
		t.Fatalf("LoadOrCreateKey in a 0755 .rcon: %v, want ErrStateDir", err)
	}
	if _, err := os.Lstat(KeyPath(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key written into a 0755 .rcon: %v", err)
	}
}
