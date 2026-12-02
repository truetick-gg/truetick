//go:build unix

// Rename tests that need real POSIX rename(2) semantics for a non-empty
// destination directory (and, below, a symlink standing in for one). Tagged
// `unix`, matching the implementation split in rename_unix.go/
// rename_other.go exactly (whole-branch re-review: this used to say
// `!windows`, a broader set than what isRenameDestinationCollisionErr's
// real-errno implementation actually covers — harmless while the only two
// build targets in practice are linux and windows, but a mismatch against
// the split it exists to test). Same reasoning as stat_unix_test.go for WHY
// a build tag rather than a runtime skip: it removes this from the Windows
// build entirely, because Windows' own rename path answers this exact
// collision with a different, ambiguous error (see rename_other.go's
// isRenameDestinationCollisionErr) — a runtime skip would report green
// having never exercised the mapping this test exists to pin down. CI is
// ubuntu-latest (.github/workflows/ci.yml), so this compiles and runs there
// for real.
package files

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestRenameDirectoryOntoExistingNonEmptyDirectoryGivesDestinationExists is
// the other half of the whole-branch review regression test (Important 4):
// TestRenameDirectoryOntoExistingEmptyDirectorySucceeds (files_test.go)
// pins the case that must start working again; this pins the case that must
// STAY refused — a non-empty destination directory, which rename(2) itself
// refuses with ENOTEMPTY. Before this guard, that OS error reached the api
// layer unwrapped and fileErr's default mapped it to Internal ("internal
// error"); after, it is mapped to the same ErrDestinationExists (409) every
// other directory-involving collision already gets.
func TestRenameDirectoryOntoExistingNonEmptyDirectoryGivesDestinationExists(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "s1", "dst"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "src/marker.txt", []byte("from src")); err != nil {
		t.Fatal(err)
	}
	// The destination is NOT empty — this is the only thing distinguishing
	// this test from TestRenameDirectoryOntoExistingEmptyDirectorySucceeds.
	if err := fs.Write("s1", "dst/keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	if err := fs.Rename("s1", "src", "dst"); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("rename dir onto existing NON-EMPTY dir: got %v, want ErrDestinationExists", err)
	}
	// Refused means untouched: the source is still there…
	if b, _, err := fs.Read("s1", "src/marker.txt"); err != nil || string(b) != "from src" {
		t.Fatalf("src/marker.txt = %q err=%v, want %q (rename must not have proceeded)", b, err, "from src")
	}
	// …and so is the destination's own content.
	if b, _, err := fs.Read("s1", "dst/keepme.txt"); err != nil || string(b) != "precious" {
		t.Fatalf("dst/keepme.txt = %q err=%v, want %q (must not have been touched)", b, err, "precious")
	}
}

// TestRenameDirectoryOntoSymlinkToDirectoryGivesDestinationExists pins the
// gap the whole-branch re-review found (cheap item alongside Important 4):
// Rename's type-mismatch pre-check Stats the destination, which FOLLOWS
// symlinks — a destination that is a symlink pointing at a real directory
// reports IsDir()=true there, matching a directory source, so the pre-check
// sees no mismatch and lets it through. rename(2) itself checks the
// destination path's own type (the symlink, not its target) when the
// source is a directory, and fails ENOTDIR — a real, if rare, way to reach
// the exact "something is already at this name" shape ErrDestinationExists
// exists for, through a path the Stat-based pre-check cannot see. Before
// mapping ENOTDIR (isRenameDestinationCollisionErr, rename_unix.go), this
// degraded to the raw, unmapped OS error (Internal).
func TestRenameDirectoryOntoSymlinkToDirectoryGivesDestinationExists(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(root, "s1", "real-target")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Join(root, "s1", "link-to-dir")); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "src/marker.txt", []byte("from src")); err != nil {
		t.Fatal(err)
	}

	err := fs.Rename("s1", "src", "link-to-dir")
	if !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("rename dir onto symlink-to-dir: got %v, want ErrDestinationExists", err)
	}
	// Refused means untouched: source survives...
	if b, _, err := fs.Read("s1", "src/marker.txt"); err != nil || string(b) != "from src" {
		t.Fatalf("src/marker.txt = %q err=%v, want %q", b, err, "from src")
	}
	// ...and the symlink itself is exactly as it was (still a symlink, not
	// replaced by the directory that was being renamed).
	fi, statErr := os.Lstat(filepath.Join(root, "s1", "link-to-dir"))
	if statErr != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link-to-dir must still be a symlink: fi=%+v err=%v", fi, statErr)
	}
}
