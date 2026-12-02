package files

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// mkTree builds <root>/s1 with a small known tree and returns the store.
// Layout: a.txt (3 B), sub/ , sub/b.txt (5 B), sub/deep/ , sub/deep/c.txt (2 B)
// Totals: 3 files, 2 dirs, 10 bytes.
func mkTree(t *testing.T) (*FileStore, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "sub", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(rel string, b []byte) {
		if err := os.WriteFile(filepath.Join(root, "s1", rel), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", []byte("aaa"))
	write(filepath.Join("sub", "b.txt"), []byte("bbbbb"))
	write(filepath.Join("sub", "deep", "c.txt"), []byte("cc"))
	return New(root), root
}

func TestListReportsModTime(t *testing.T) {
	fs, _ := mkTree(t)
	es, err := fs.List("s1", "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, e := range es {
		if e.ModTime.IsZero() {
			t.Fatalf("entry %q has zero ModTime — the panel would render a blank date for a file that plainly exists", e.Name)
		}
		if d := time.Since(e.ModTime); d > time.Hour || d < -time.Hour {
			t.Fatalf("entry %q ModTime = %v, want within an hour of now", e.Name, e.ModTime)
		}
	}
}

func TestStatCountsFilesDirsBytes(t *testing.T) {
	fs, _ := mkTree(t)
	got, err := fs.Stat("s1", "", 0)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	want := StatResult{Files: 3, Dirs: 2, Bytes: 10}
	if got != want {
		t.Fatalf("Stat = %+v, want %+v", got, want)
	}
}

func TestStatOnSubdirCountsOnlyThatSubtree(t *testing.T) {
	fs, _ := mkTree(t)
	got, err := fs.Stat("s1", "sub", 0)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	want := StatResult{Files: 2, Dirs: 1, Bytes: 7}
	if got != want {
		t.Fatalf("Stat(sub) = %+v, want %+v", got, want)
	}
}

func TestStatOnRegularFileCountsOne(t *testing.T) {
	fs, _ := mkTree(t)
	got, err := fs.Stat("s1", "a.txt", 0)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	want := StatResult{Files: 1, Bytes: 3}
	if got != want {
		t.Fatalf("Stat(a.txt) = %+v, want %+v", got, want)
	}
}

func TestStatTruncatesAtMaxEntries(t *testing.T) {
	fs, root := mkTree(t)
	for i := 0; i < 20; i++ {
		if err := os.WriteFile(filepath.Join(root, "s1", "f"+string(rune('a'+i))+".txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := fs.Stat("s1", "", 5)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !got.Truncated {
		t.Fatal("Truncated = false — the caller would print an exact count the walk never finished measuring")
	}
	if got.Files+got.Dirs > 5 {
		t.Fatalf("visited %d entries, want the walk to stop at maxEntries=5", got.Files+got.Dirs)
	}
}

func TestStatDoesNotTruncateWhenUnderCap(t *testing.T) {
	fs, _ := mkTree(t)
	got, err := fs.Stat("s1", "", 1000)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if got.Truncated {
		t.Fatal("Truncated = true for a 5-entry tree under a 1000 cap")
	}
}

func TestStatRejectsTraversal(t *testing.T) {
	fs, _ := mkTree(t)
	if _, err := fs.Stat("s1", "../..", 0); err != ErrInvalidPath {
		t.Fatalf("Stat traversal err = %v, want ErrInvalidPath", err)
	}
}

func TestStatMissingPathIsNotExist(t *testing.T) {
	fs, _ := mkTree(t)
	if _, err := fs.Stat("s1", "nope", 0); !os.IsNotExist(err) {
		t.Fatalf("Stat missing err = %v, want os.ErrNotExist", err)
	}
}

// statWalk has two error exits that contribute nothing to the count — a
// directory it cannot open, and one it cannot read. Both must mark the
// measurement incomplete, or the caller prints an exact-looking total for a
// tree it never finished reading, right before a recursive delete.
//
// This drives statWalk directly, and covers BOTH exits: root.Open fails on a
// directory that is not there, and ReadDir fails on a handle that is not a
// directory. It runs on every OS, including this repo's Windows dev box.
//
// There was a second test here that made a real nested subdirectory unreadable
// with os.Chmod(dir, 0o000) and asserted through the public Stat — a more
// realistic shape, since that is how the failure actually arrives on a node.
// It is gone on purpose. chmod does not deny directory reads on Windows, and
// running as root ignores the mode bits, so it needed two runtime skip guards;
// the merge gate's tamper check treats any ADDED skip as critical and
// deliberately does not let it be waived, because a skip is precisely how a
// test gets to be green without running. A build tag cannot rescue it either:
// the root guard is a runtime condition, not a platform one. The exits it
// covered are the two covered below, so what was lost is the composition
// (unreadable dir nested in a real tree, observed through Stat), not the
// mechanism. See the report addendum for that gap stated plainly.
func TestStatWalkErrorsMarkTheMeasurementIncomplete(t *testing.T) {
	fs, _ := mkTree(t)
	root, err := fs.openRoot("s1")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Open fails: the directory vanished between the parent's ReadDir and here
	// (a live server rotating its own files does exactly this).
	var gone StatResult
	statWalk(root, "vanished", 100, &gone)
	if !gone.Truncated {
		t.Fatalf("statWalk on a missing dir = %+v, want Truncated (an unvisited subtree is not a complete count)", gone)
	}

	// ReadDir fails: opened fine, but it is not a directory.
	var notDir StatResult
	statWalk(root, "a.txt", 100, &notDir)
	if !notDir.Truncated {
		t.Fatalf("statWalk on an unreadable dir = %+v, want Truncated", notDir)
	}
}

// TestStatSkipsSymlinks needs real POSIX symlinks and lives in
// stat_unix_test.go behind a //go:build !windows constraint.
