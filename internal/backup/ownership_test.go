package backup

import (
	"os"
	"path/filepath"
	"testing"
)

// The control-plane and agent run as root inside their containers; a server's
// data dir is bind-mounted into the game container, which runs as its own uid
// (1000 for itzg images, 2613 for Pumpkin). Everything this package creates
// therefore lands owned by root — and after a restore that is the WHOLE tree.
//
// itzg hides the problem by chowning its mount at startup. Pumpkin never does,
// and its config seed is skipped whenever pumpkin.toml already exists — which
// it does, because the archive contained it. So a restored Pumpkin server
// cannot write its own world: the restore reports success and the server dies
// at the next start (audit 2026-08-27).
//
// internal/files already solved this for uploads; backup had no chown at all
// (grep across the package: none).
func TestReownTreeHandsEverythingToTheDataDirOwner(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "srv1")
	mustMkdirAll(t, filepath.Join(tree, "world", "region"))
	mustWrite(t, filepath.Join(tree, "server.properties"), "level-name=world\n")
	mustWrite(t, filepath.Join(tree, "world", "region", "r.0.0.mca"), "chunks")

	var chowned []string
	restore := swapChown(func(path string, uid, gid int) error {
		if uid != 2613 || gid != 2613 {
			t.Errorf("chown %s to %d:%d, want 2613:2613", path, uid, gid)
		}
		chowned = append(chowned, path)
		return nil
	})
	defer restore()

	if err := reownTree(tree, 2613, 2613); err != nil {
		t.Fatalf("reownTree: %v", err)
	}

	// Every entry, and the root itself: a root-owned DIRECTORY is the fatal
	// case — the container can read our files but cannot create anything in it.
	for _, want := range []string{
		tree,
		filepath.Join(tree, "server.properties"),
		filepath.Join(tree, "world"),
		filepath.Join(tree, "world", "region"),
		filepath.Join(tree, "world", "region", "r.0.0.mca"),
	} {
		found := false
		for _, got := range chowned {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s was not re-owned (chowned: %v)", want, chowned)
		}
	}
}

// Unknown ownership (non-Unix, or a data dir that is itself root-owned) must be
// a no-op, exactly as internal/files behaves: better to change nothing than to
// guess a uid and lock the tenant out of their own files.
func TestReownTreeSkipsWhenOwnerUnknown(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "srv1")
	mustMkdirAll(t, tree)

	called := 0
	restore := swapChown(func(string, int, int) error { called++; return nil })
	defer restore()

	if err := reownTree(tree, -1, -1); err != nil {
		t.Fatalf("reownTree: %v", err)
	}
	if called != 0 {
		t.Errorf("chown called %d times for unknown ownership, want 0", called)
	}
}

// A chown failure must not fail the restore: the data is already in place and
// correct. Losing the world because we could not adjust a uid would be a far
// worse outcome than a server that needs one manual fix.
func TestReownTreeIsBestEffort(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "srv1")
	mustMkdirAll(t, filepath.Join(tree, "world"))

	restore := swapChown(func(string, int, int) error { return os.ErrPermission })
	defer restore()

	if err := reownTree(tree, 1000, 1000); err != nil {
		t.Fatalf("reownTree must be best-effort, got: %v", err)
	}
}

func mustMkdirAll(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// swapChown replaces the package's chown seam and returns a restore func.
func swapChown(fn func(path string, uid, gid int) error) func() {
	prev := chownPath
	chownPath = fn
	return func() { chownPath = prev }
}
