//go:build !windows

// Stat tests that need real POSIX semantics — symlinks, and mode bits that
// actually deny a read. These live behind a build constraint rather than a
// runtime skip guard: a build tag removes them from the Windows build
// entirely, while a skip leaves behind a test that reports green without ever
// running. CI is ubuntu-latest with no container: on the go job
// (.github/workflows/ci.yml), so it runs as the non-root runner user and these
// compile and execute there for real.
package files

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStatSkipsSymlinks(t *testing.T) {
	fs, root := mkTree(t)
	// A symlink pointing OUT of the jail must contribute nothing: not a file,
	// not bytes, and above all not a followed path.
	if err := os.Symlink(filepath.Join(root, ".."), filepath.Join(root, "s1", "escape")); err != nil {
		t.Fatal(err)
	}
	got, err := fs.Stat("s1", "", 0)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	want := StatResult{Files: 3, Dirs: 2, Bytes: 10}
	if got != want {
		t.Fatalf("Stat with symlink = %+v, want %+v (symlink must be skipped, never followed)", got, want)
	}
}

// A subdirectory we cannot read is the production shape of an incomplete
// measurement: this repo has hit root-owned directories inside server data dirs
// more than once. It is the case the entry cap does not cover, and the one S2's
// delete dialog will get wrong if it regresses, because BOTH halves have to
// arrive together — a partial count AND the flag that says it is partial.
//
// Asserted as a strict undercount rather than exact numbers on purpose:
// (*os.File).ReadDir returns entries in directory order, not sorted, so whether
// a.txt is counted before the walk reaches the locked directory is not ours to
// fix. What must hold either way is that the two files under it were never
// counted and the result does not claim to be complete.
//
// There is no root guard. Under root the mode bits are ignored and this test
// FAILS with a message naming that cause — a red build that explains itself is
// honest, where a silent pass is not. CI runs as the non-root runner user.
func TestStatMarksTruncatedWhenASubdirIsUnreadable(t *testing.T) {
	fs, root := mkTree(t)
	locked := filepath.Join(root, "s1", "sub") // holds b.txt (5 B) and deep/c.txt (2 B)
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	// Restore before t.TempDir's own cleanup runs (cleanups are LIFO, and
	// mkTree registered that one first), or the temp tree cannot be removed.
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	if f, err := os.Open(locked); err == nil {
		f.Close()
		t.Fatalf("expected chmod 0000 to deny reads on %s; running as root? "+
			"this test measures what happens when a subtree is unreadable, and "+
			"cannot do that if everything is readable", locked)
	}

	got, err := fs.Stat("s1", "", 0)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	// Half one: the walk must not present this as a finished count.
	if !got.Truncated {
		t.Errorf("Stat = %+v, Truncated = false — the caller would render an exact "+
			"total for a tree it never finished reading, right before a recursive delete", got)
	}
	// Half two: it must in fact be short. The whole tree is 3 files / 10 bytes;
	// b.txt and deep/c.txt live under the locked directory and cannot have been
	// reached, so anything counting all 3 would mean the lock did nothing.
	if got.Files >= 3 || got.Bytes >= 10 {
		t.Errorf("Stat = %+v, want a strict undercount of the full tree "+
			"(3 files / 2 dirs / 10 bytes) — the 2 files under the unreadable "+
			"directory must not appear in the count", got)
	}
}
