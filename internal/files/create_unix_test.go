//go:build unix

// TestCreateRefusesExistingDirectory needs real POSIX O_EXCL semantics for a
// destination occupied by a directory. Tagged `unix` rather than `!windows`
// to match the reasoning in rename_unix_test.go: Windows' os.OpenFile with
// O_CREATE|O_EXCL on an existing directory returns "is a directory", not an
// os.ErrExist-wrapped error, so Create's EEXIST-based mapping to
// ErrDestinationExists does not fire there — confirmed by running this exact
// assertion on this repo's Windows dev box before moving it here (it failed
// with "openat adir: is a directory", not ErrDestinationExists). Since the
// boxes this ships to are Linux (see owner_other.go, rename_other.go for the
// same stance), a build tag removes this from the Windows build entirely
// rather than reporting green off a runtime skip that never exercised the
// real mapping. CI is ubuntu-latest (.github/workflows/ci.yml), so this
// compiles and runs there for real; the S2b-2b task that first established
// "O_EXCL gives EEXIST for a directory too" did so the same way — cross-
// compiled and executed under WSL against a real Linux kernel, not inferred.
package files

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestCreateRefusesExistingDirectory: O_EXCL reports EEXIST for a path
// occupied by a directory exactly as it does for a file (established
// against a real Linux kernel, S2b-2b — not inferred), so Create maps it to
// the same ErrDestinationExists without claiming which shape is actually in
// the way, and the directory (and its contents) must survive the refusal
// untouched.
func TestCreateRefusesExistingDirectory(t *testing.T) {
	fs, root := jail(t)
	if err := os.MkdirAll(filepath.Join(root, "s1", "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "adir/keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	if err := fs.Create("s1", "adir", []byte("clobber")); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("Create onto existing directory: err = %v, want ErrDestinationExists", err)
	}
	es, err := fs.List("s1", "adir")
	if err != nil || len(es) != 1 || es[0].Name != "keepme.txt" {
		t.Fatalf("adir contents after refused Create = %+v err=%v, want [keepme.txt]", es, err)
	}
}
