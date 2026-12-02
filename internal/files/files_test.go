package files

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFileStore(t *testing.T) {
	root := t.TempDir()
	// a secret OUTSIDE the server's jail (sibling of <root>/s1)
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)

	// write + read round-trip
	if err := fs.Write("s1", "server.properties", []byte("motd=hi")); err != nil {
		t.Fatal(err)
	}
	b, trunc, err := fs.Read("s1", "server.properties")
	if err != nil || trunc || string(b) != "motd=hi" {
		t.Fatalf("read: %q trunc=%v %v", b, trunc, err)
	}
	// list
	es, err := fs.List("s1", "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "server.properties") || !strings.Contains(strings.Join(names, ","), "world") {
		t.Fatalf("list = %v", names)
	}
	// path-jail: traversal must NOT read the sibling secret
	if _, _, err := fs.Read("s1", "../secret.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("traversal read err = %v, want ErrInvalidPath", err)
	}
	if _, err := fs.List("s1", "../.."); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("traversal list err = %v, want ErrInvalidPath", err)
	}
	// write cap
	if err := fs.Write("s1", "big.bin", make([]byte, WriteCap+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("write cap err = %v, want ErrTooLarge", err)
	}
	// read cap -> truncated
	_ = fs.Write("s1", "big.txt", make([]byte, DefaultReadCap+1)) // under WriteCap, over DefaultReadCap
	if _, trunc, _ := fs.Read("s1", "big.txt"); !trunc {
		t.Fatal("expected truncated for >ReadCap file")
	}
	// delete
	if err := fs.Delete("s1", "server.properties"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fs.Read("s1", "server.properties"); err == nil {
		t.Fatal("expected error reading deleted file")
	}
	// can't delete the jail root
	if err := fs.Delete("s1", ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("delete root err = %v, want ErrInvalidPath", err)
	}
}

// TestWriteRejectsExistingDirectoryTarget and TestMkdirRejectsExistingFileTarget
// pin what remains true of web/lib/files.ts's nameTakenError doc comment
// after two rounds of correction. Round 1 (whole-branch review, Important 5)
// established: Write/Mkdir only overwrote an existing entry OF THE SAME KIND
// in place with no server-side error (a file replacing a file; Mkdir onto an
// existing dir was a silent no-op) — a directory on the OTHER side was a
// real, if unmapped, server-side error, not a silent overwrite. Round 2
// (whole-branch review, I1) closed the Mkdir half of that gap: Mkdir onto an
// existing directory is no longer a no-op — see
// TestMkdirRefusesExistingDirectoryFinalComponent below — so as of this
// round, Write is the ONLY one of the two that still overwrites a same-kind
// entry in place with no server-side collision error; Mkdir now refuses
// every collision at its final component alike, same-kind or not. These
// tests characterize what is actually true of the code today so the comment
// cannot silently drift false again.
func TestWriteRejectsExistingDirectoryTarget(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "adir/keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	if err := fs.Write("s1", "adir", []byte("clobber")); err == nil {
		t.Fatal("Write onto an existing directory: got nil error, want a real error (EISDIR) — must not silently turn the directory into a file")
	}
	// Refused means untouched: the directory and its content survive.
	es, err := fs.List("s1", "adir")
	if err != nil || len(es) != 1 || es[0].Name != "keepme.txt" {
		t.Fatalf("adir contents after refused Write = %+v err=%v, want [keepme.txt]", es, err)
	}
}

func TestMkdirRejectsExistingFileTarget(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "afile.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	// Strengthened (whole-branch review, I1): this used to check only err !=
	// nil, which a repair-and-return-nil bug (mkdirAllOwned treating this
	// EEXIST as recoverable) would NOT have caught — Mkdir at the time
	// happened to return a real error here only because the pre-existing
	// entry failed the IsDir() check inside mkdirAllOwned's own repair path,
	// not because Mkdir had any collision guard of its own. Pinning the
	// SENTINEL closes that gap: a future refactor that made this case
	// silently succeed (as the sibling directory-collision case actually
	// did — see TestMkdirRefusesExistingDirectoryFinalComponent) would now
	// fail here too.
	if err := fs.Mkdir("s1", "afile.txt"); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("Mkdir onto an existing file: err = %v, want ErrDestinationExists", err)
	}
	// Refused means untouched: the file and its content survive.
	if b, _, err := fs.Read("s1", "afile.txt"); err != nil || string(b) != "precious" {
		t.Fatalf("afile.txt after refused Mkdir = %q err=%v, want %q", b, err, "precious")
	}
}

// TestMkdirOverFileBlockingAParentGetsSameAnswerAsBlockingTheFinalComponent
// is re-review Minor 5: mkdirAllOwned's own os.ErrExist branch (used for
// every PARENT component along the path — mkdirParentsOwned) returned the
// RAW, unmapped os error when a non-directory blocked a parent, landing on
// Internal/500 at the API layer — while Mkdir's own final-component check
// (TestMkdirRejectsExistingFileTarget above) already answers the identical
// mistake — a file where a directory needs to be — with ErrDestinationExists
// -> 409. Same collision, two different answers depending only on whether
// the file was the LAST path segment or an earlier one. This pins that both
// shapes now answer the same way.
func TestMkdirOverFileBlockingAParentGetsSameAnswerAsBlockingTheFinalComponent(t *testing.T) {
	fs, _ := jail(t)
	if err := fs.Write("s1", "afile.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	if err := fs.Mkdir("s1", "afile.txt/sub"); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("Mkdir with a file blocking a PARENT component: err = %v, want ErrDestinationExists", err)
	}
	// Refused means untouched: the file and its content survive, and
	// nothing was created under it.
	if b, _, err := fs.Read("s1", "afile.txt"); err != nil || string(b) != "precious" {
		t.Fatalf("afile.txt after refused Mkdir = %q err=%v, want %q", b, err, "precious")
	}
}

// TestWriteOverFileBlockingAParentIsDestinationExists pins that the same
// mkdirAllOwned fix (Minor 5) benefits every OTHER caller of
// mkdirParentsOwned, not just Mkdir — Write's own parent-creation path hits
// the identical shape and used to surface the same unmapped 500.
func TestWriteOverFileBlockingAParentIsDestinationExists(t *testing.T) {
	fs, _ := jail(t)
	if err := fs.Write("s1", "afile.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	if err := fs.Write("s1", "afile.txt/newfile.txt", []byte("x")); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("Write with a file blocking a PARENT component: err = %v, want ErrDestinationExists", err)
	}
}

// TestMkdirRefusesExistingDirectoryFinalComponent is the whole-branch review's
// I1: Mkdir used to delegate its ENTIRE path (including the final component
// being created) to mkdirAllOwned, whose os.ErrExist handling exists to make
// PARENT components idempotent (the common case: creating a nested folder
// under folders that already exist) — repair ownership if root-owned, then
// continue. Applied to the FINAL component too, that same repair-and-nil
// turned "New Folder" onto a stale listing into a silent no-op: the panel
// reported "Created X" (reloadThenReport) for a folder that already existed,
// and internal/api/files.go's Mkdir RPC recorded a file.mkdir audit row for
// a mutation that changed nothing. Both are now refused with the same
// ErrDestinationExists sentinel Create/Rename/Copy already use for their own
// unresolvable collisions.
func TestMkdirRefusesExistingDirectoryFinalComponent(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "plugins/keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	if err := fs.Mkdir("s1", "plugins"); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("Mkdir onto an existing directory: err = %v, want ErrDestinationExists", err)
	}
	// Refused means untouched: the directory's contents survive, unmodified.
	es, err := fs.List("s1", "plugins")
	if err != nil || len(es) != 1 || es[0].Name != "keepme.txt" {
		t.Fatalf("plugins/ contents after refused Mkdir = %+v err=%v, want [keepme.txt]", es, err)
	}
}

// TestMkdirStillCreatesNestedFolderWhenParentsAlreadyExist pins the half of
// I1's fix that must NOT change: mkdirAllOwned's repair-and-continue on
// os.ErrExist stays exactly as it was for PARENT path components — Mkdir
// still has to create "a/newsub" when "a" already exists, the ordinary case
// of adding one more folder under an existing tree. Only the FINAL
// component's own collision now refuses; the parents it walks through on the
// way there stay idempotent.
func TestMkdirStillCreatesNestedFolderWhenParentsAlreadyExist(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Mkdir("s1", "a/b"); err != nil {
		t.Fatalf("Mkdir a/b: %v", err)
	}
	// "a" already exists (created as a parent above); "c" is the new final
	// component. This must succeed, not refuse — "a" is a PARENT here, not
	// the collision target.
	if err := fs.Mkdir("s1", "a/c"); err != nil {
		t.Fatalf("Mkdir a/c with pre-existing parent a: %v, want success", err)
	}
	es, err := fs.List("s1", "a")
	if err != nil || len(es) != 2 {
		t.Fatalf("a/ contents = %+v err=%v, want [b, c]", es, err)
	}
}

// TestMkdirRepairsRootOwnedDirectoryOnCollision is re-review Important 1:
// the pre-I1 code path (mkdirAllOwned's os.ErrExist branch) healed a
// root-owned leftover directory (a pre-fix Mkdir, or a failed adopt from
// before this package chowned what it created) via repair before reporting
// success. The I1 rewrite's direct root.Mkdir dropped that healing — a
// collision on a root-owned directory now reports ErrDestinationExists
// ("nothing was changed") without ever attempting to fix the very brokenness
// that IS the game container's blocker (elmsmp class, 2026-07-20), and the
// panel's only self-heal for it is gone. repair is idempotent and only ever
// touches root-owned entries, so calling it here can never touch anything
// the tenant's own server process created.
func TestMkdirRepairsRootOwnedDirectoryOnCollision(t *testing.T) {
	fs, root := jail(t)
	// Pre-existing directory, left root-owned — as it would be from before
	// ownership enforcement existed, or from a Mkdir whose own adopt failed.
	if err := os.MkdirAll(filepath.Join(root, "s1", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}})

	if err := fs.Mkdir("s1", "plugins"); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("Mkdir onto root-owned existing dir: err = %v, want ErrDestinationExists", err)
	}
	if !hasChown(*calls, "plugins", 1000, 1000) {
		t.Fatalf("existing root-owned directory was not repaired; chowns = %v", chownedNames(*calls))
	}
}

// TestMkdirSurfacesRepairFailureInsteadOfDestinationExists: when repair
// itself cannot fix a root-owned collision (e.g. this process lacks
// permission to chown), the caller must see THAT error — the real,
// actionable, recurring problem — not ErrDestinationExists, which would
// falsely claim "nothing was changed" about a directory this package itself
// left broken. Matches the pre-I1 behavior of mkdirAllOwned's os.ErrExist
// branch, which propagated repair's own error rather than swallowing it.
func TestMkdirSurfacesRepairFailureInsteadOfDestinationExists(t *testing.T) {
	fs, root := jail(t)
	if err := os.MkdirAll(filepath.Join(root, "s1", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	origOwnerOf, origChownAt := ownerOf, chownAt
	ownerOf = func(_ *os.Root, name string) (int, int, bool) {
		if name == "." {
			return 1000, 1000, true
		}
		return 0, 0, true // the pre-existing entry reads back root-owned
	}
	wantErr := errors.New("chown boom")
	chownAt = func(_ *os.Root, _ string, _, _ int) error { return wantErr }
	t.Cleanup(func() { ownerOf, chownAt = origOwnerOf, origChownAt })

	err := fs.Mkdir("s1", "plugins")
	if !errors.Is(err, wantErr) {
		t.Fatalf("Mkdir onto root-owned existing dir with failing repair: err = %v, want %v", err, wantErr)
	}
	if errors.Is(err, ErrDestinationExists) {
		t.Fatal("must not report ErrDestinationExists when repair failed — that falsely claims nothing needs fixing")
	}
}

// TestMkdirRemovesFreshDirectoryWhenAdoptFails mirrors
// TestCreateRemovesFileWhenAdoptFails: root.Mkdir succeeding a moment ago IS
// the proof this call created rel (the same authorship reasoning Create's
// own O_EXCL open gives it), so rolling it back here can never delete
// something that was already there. Without this, a failed adopt leaves a
// freshly created, root-owned directory behind with no way to heal it —
// worse than Create's own version of this bug, because the pre-I1 Mkdir
// path at least self-healed on the NEXT attempt via repair; this one didn't
// even do that.
func TestMkdirRemovesFreshDirectoryWhenAdoptFails(t *testing.T) {
	fs, root := jail(t)
	origOwnerOf, origChownAt := ownerOf, chownAt
	ownerOf = func(_ *os.Root, name string) (int, int, bool) {
		if name == "." {
			return 1000, 1000, true
		}
		return 0, 0, true
	}
	wantErr := errors.New("chown boom")
	chownAt = func(_ *os.Root, _ string, _, _ int) error { return wantErr }
	t.Cleanup(func() { ownerOf, chownAt = origOwnerOf, origChownAt })

	err := fs.Mkdir("s1", "fresh")
	if !errors.Is(err, wantErr) {
		t.Fatalf("Mkdir err = %v, want %v", err, wantErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, "s1", "fresh")); !os.IsNotExist(statErr) {
		t.Fatalf("directory left behind after failed adopt: statErr = %v, want IsNotExist", statErr)
	}

	// The rollback must have actually freed the path: a second, identical
	// Mkdir must succeed rather than getting a permanent ErrDestinationExists
	// for a directory the caller was told never got created.
	ownerOf, chownAt = origOwnerOf, origChownAt
	if err := fs.Mkdir("s1", "fresh"); err != nil {
		t.Fatalf("Mkdir after rollback: %v, want nil (path should be free again)", err)
	}
}

// TestServerIDJailEscape covers issue #1: a malicious serverID must never let a
// tenant address files outside its own <root>/<serverID> subtree.
func TestServerIDJailEscape(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := New(root)

	bad := []string{"..", ".", "", "a/b", `a\b`, "../other", "s1/..", "with\x00nul"}
	for _, id := range bad {
		id := id
		t.Run("serverID="+strings.ReplaceAll(id, "\x00", "NUL"), func(t *testing.T) {
			if _, _, err := fs.Read(id, "x"); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Read: err = %v, want ErrInvalidPath", err)
			}
			if _, err := fs.List(id, ""); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("List: err = %v, want ErrInvalidPath", err)
			}
			if err := fs.Write(id, "x", []byte("z")); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Write: err = %v, want ErrInvalidPath", err)
			}
			if err := fs.Delete(id, "x"); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Delete: err = %v, want ErrInvalidPath", err)
			}
		})
	}

	// Sanity: nothing above leaked the secret. (If a serverID like ".." had
	// been accepted, "../secret.txt" relative to <root>/.. could surface it.)
	if _, _, err := fs.Read("..", "secret.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("escape Read err = %v, want ErrInvalidPath", err)
	}
}

// TestValidateServerIDRejectsDotPrefix pins that a serverID may not begin with a
// dot. filepath.Clean(".rcon") == ".rcon" and it has no separator, so the
// traversal checks alone let it through — yet the control-plane keeps its own
// state beside the server dirs under the SAME data root: the RCON node key at
// <dataRoot>/.rcon/key (internal/rcon.KeyPath, api-01), the SFTP host key at
// <dataRoot>/.sftp/host_ed25519, the cluster temp dir <dataRoot>/.tmp. A server
// whose id is one of those names would bind-mount that platform directory in as
// its own /data. Rejecting every leading-dot id closes the whole class at the
// one create/SFTP-auth gate, and is why internal/rcon can store the key beside
// the data it protects without a tenant ever mounting it.
func TestValidateServerIDRejectsDotPrefix(t *testing.T) {
	for _, id := range []string{".rcon", ".sftp", ".tmp", ".", "..", ".hidden", ".a"} {
		if err := ValidateServerID(id); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ValidateServerID(%q) = %v, want ErrInvalidPath (a leading-dot id collides with a platform state dir under the data root)", id, err)
		}
	}
	// Regression: ordinary DNS-label ids (what every real server has) still pass.
	for _, id := range []string{"survival", "smp1", "a", "my-server", "x0"} {
		if err := ValidateServerID(id); err != nil {
			t.Errorf("ValidateServerID(%q) = %v, want nil (a normal server id)", id, err)
		}
	}
}

// TestValidateServerIDRejectsDataRootResidents pins that a serverID may not name
// a directory the platform keeps in the data root WITHOUT a leading dot. na-1
// holds the live cluster CA and certificates in <dataRoot>/cluster
// (docs/ops/fleet.md: "untracked, load-bearing"), and Provision's MkdirAll takes
// an existing directory as-is — so a tenant server named "cluster" placed on
// na-1 would bind-mount that directory in as its own /data. Found by the
// pre-promote prod audit, 2026-09-23; no server has ever had the id.
func TestValidateServerIDRejectsDataRootResidents(t *testing.T) {
	for _, id := range []string{"cluster", "CLUSTER", "Cluster"} {
		if err := ValidateServerID(id); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ValidateServerID(%q) = %v, want ErrInvalidPath (<dataRoot>/cluster holds the cluster certificates on na-1)", id, err)
		}
	}
	// Regression: ids that merely contain the word stay valid.
	for _, id := range []string{"clusters", "my-cluster", "cluster1", "clustersmp"} {
		if err := ValidateServerID(id); err != nil {
			t.Errorf("ValidateServerID(%q) = %v, want nil (only the exact directory name is taken)", id, err)
		}
	}
}

// TestSymlinkEscapeBlocked covers issue #2: a symlink created inside the jail
// pointing at a host path outside it must NOT be followed by Read/List/Delete.
func TestSymlinkEscapeBlocked(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	jail := filepath.Join(root, "s1")
	if err := os.MkdirAll(jail, 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlink inside the jail pointing at the out-of-jail secret (absolute).
	link := filepath.Join(jail, "link")
	if err := os.Symlink(secret, link); err != nil {
		// On Windows, creating a symlink requires either Developer Mode or
		// admin privileges; skip THIS sub-case if unprivileged, but the
		// defence (os.OpenRoot refusing escaping symlinks) is still in place.
		if runtime.GOOS == "windows" {
			t.Skipf("skipping symlink escape test: cannot create symlink on Windows (needs Developer Mode/admin): %v", err)
		}
		t.Fatalf("os.Symlink: %v", err)
	}

	fs := New(root)

	// Read through the escaping symlink must NOT return the secret.
	b, _, err := fs.Read("s1", "link")
	if err == nil {
		t.Fatalf("Read followed escaping symlink: got %q, want error", b)
	}
	if string(b) == "TOP SECRET" {
		t.Fatalf("Read leaked secret via symlink: %q", b)
	}

	// Also via a relative symlink (../secret.txt) — equally must be refused.
	rellink := filepath.Join(jail, "rellink")
	if err := os.Symlink(filepath.Join("..", "secret.txt"), rellink); err != nil {
		t.Fatalf("os.Symlink relative: %v", err)
	}
	if b, _, err := fs.Read("s1", "rellink"); err == nil || string(b) == "TOP SECRET" {
		t.Fatalf("Read followed relative escaping symlink: got %q err=%v", b, err)
	}

	// Delete through the symlink must not remove (or recurse into) the target;
	// the root refuses to traverse out. The secret must survive.
	_ = fs.Delete("s1", "link")
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("Delete via symlink destroyed out-of-jail secret: %v", err)
	}
}

// TestReadCapTOCTOU covers issue #3: a non-regular file is refused, and a file
// larger than DefaultReadCap is reported truncated rather than read wholesale.
func TestReadCapTOCTOU(t *testing.T) {
	root := t.TempDir()
	jail := filepath.Join(root, "s1")
	if err := os.MkdirAll(jail, 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)

	// A directory is not a regular file -> ErrInvalidPath.
	if err := os.MkdirAll(filepath.Join(jail, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fs.Read("s1", "adir"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Read(dir) err = %v, want ErrInvalidPath", err)
	}

	// >DefaultReadCap regular file -> truncated=true, no bytes returned.
	if err := fs.Write("s1", "big.txt", make([]byte, DefaultReadCap+1)); err != nil {
		t.Fatal(err)
	}
	b, trunc, err := fs.Read("s1", "big.txt")
	if err != nil {
		t.Fatalf("Read big: %v", err)
	}
	if !trunc {
		t.Fatal("expected truncated=true for >ReadCap file")
	}
	if b != nil {
		t.Fatalf("expected no bytes on truncation, got %d", len(b))
	}

	// Exactly DefaultReadCap is returned in full (boundary).
	if err := fs.Write("s1", "exact.txt", make([]byte, DefaultReadCap)); err != nil {
		t.Fatal(err)
	}
	b, trunc, err = fs.Read("s1", "exact.txt")
	if err != nil || trunc || len(b) != DefaultReadCap {
		t.Fatalf("Read exact: len=%d trunc=%v err=%v", len(b), trunc, err)
	}
}

// TestMissingServerDir: Read/List of a missing (but lexically valid) server dir
// surfaces a not-exist error, not a jail/invalid-path error.
func TestMissingServerDir(t *testing.T) {
	fs := New(t.TempDir())
	if _, _, err := fs.Read("ghost", "x"); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Read(missing server) err = %v, want os.ErrNotExist", err)
	}
	if _, err := fs.List("ghost", ""); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("List(missing server) err = %v, want os.ErrNotExist", err)
	}
}

func TestReadCapConfigurable(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 3 MiB file: over a 1 MiB cap, under the 8 MiB default.
	big := make([]byte, 3<<20)
	if err := os.WriteFile(filepath.Join(root, "s1", "big.txt"), big, 0o644); err != nil {
		t.Fatal(err)
	}

	// Small cap → truncated.
	small := NewWithReadCap(root, 1<<20)
	if _, trunc, err := small.Read("s1", "big.txt"); err != nil || !trunc {
		t.Fatalf("small cap: got trunc=%v err=%v, want trunc=true nil", trunc, err)
	}
	// Default (New) → 8 MiB, returns inline.
	def := New(root)
	b, trunc, err := def.Read("s1", "big.txt")
	if err != nil || trunc || len(b) != len(big) {
		t.Fatalf("default cap: got len=%d trunc=%v err=%v, want len=%d trunc=false nil", len(b), trunc, err, len(big))
	}
	// Zero/negative cap falls back to default.
	if NewWithReadCap(root, 0).readCap != DefaultReadCap {
		t.Fatalf("zero cap should fall back to DefaultReadCap")
	}
}

func TestWriteStreamWritesAndCreatesSubdirs(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)
	n, err := s.WriteStream("srv1", "plugins/Foo.jar", bytes.NewReader([]byte("PK\x03\x04rest")), 1<<20, 0)
	if err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if n != 8 {
		t.Fatalf("n = %d, want 8", n)
	}
	got, err := os.ReadFile(filepath.Join(root, "srv1", "plugins", "Foo.jar"))
	if err != nil || string(got) != "PK\x03\x04rest" {
		t.Fatalf("file content = %q err %v", got, err)
	}
}

func TestWriteStreamRejectsOverflowAndCleansUp(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)
	_, err := s.WriteStream("srv1", "mods/big.jar", bytes.NewReader(make([]byte, 11)), 10, 0)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "srv1", "mods", "big.jar")); !os.IsNotExist(statErr) {
		t.Fatalf("partial file not cleaned up: %v", statErr)
	}
}

func TestWriteStreamRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)
	if _, err := s.WriteStream("srv1", "../escape.jar", bytes.NewReader([]byte("x")), 1<<20, 0); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("err = %v, want ErrInvalidPath", err)
	}
}

// TestWriteStreamAtomic verifies that WriteStream is atomic: on success, the
// final target file appears with the correct content and no .part file is left;
// on overflow, the target file does NOT exist (never partially visible).
func TestWriteStreamAtomic(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)

	// Success path: final file has correct content, no .part files remain.
	payload := []byte("hello atomic world")
	n, err := s.WriteStream("srv1", "data/hello.bin", bytes.NewReader(payload), 1<<20, 0)
	if err != nil {
		t.Fatalf("WriteStream success: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("n = %d, want %d", n, len(payload))
	}
	got, err := os.ReadFile(filepath.Join(root, "srv1", "data", "hello.bin"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("content = %q, want %q", got, payload)
	}
	// No .part files should remain in the parent dir.
	entries, _ := os.ReadDir(filepath.Join(root, "srv1", "data"))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".part") {
			t.Errorf("leftover .part file after success: %s", e.Name())
		}
	}

	// Overflow path: target file must NOT exist (atomicity guarantees no partial).
	_, err = s.WriteStream("srv1", "data/overflow.bin", bytes.NewReader(make([]byte, 11)), 10, 0)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("overflow err = %v, want ErrTooLarge", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "srv1", "data", "overflow.bin")); !os.IsNotExist(statErr) {
		t.Fatal("target file present after overflow — atomicity violated")
	}
	// No .part files remain either.
	entries, _ = os.ReadDir(filepath.Join(root, "srv1", "data"))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".part") {
			t.Errorf("leftover .part file after overflow: %s", e.Name())
		}
	}
}

func TestOpenStreamsAndJails(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte("x"), 5<<20) // 5 MiB — over any inline cap
	if err := os.WriteFile(filepath.Join(root, "s1", "logs", "latest.log"), want, 0o644); err != nil {
		t.Fatal(err)
	}
	fs := New(root)

	rc, size, err := fs.Open("s1", "logs/latest.log")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if size != int64(len(want)) {
		t.Fatalf("size = %d, want %d", size, len(want))
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("stream mismatch: len(got)=%d err=%v", len(got), err)
	}

	// Traversal rejected.
	if _, _, err := fs.Open("s1", "../secret.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("traversal: got %v, want ErrInvalidPath", err)
	}
	// Directory rejected.
	if _, _, err := fs.Open("s1", "logs"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("dir: got %v, want ErrInvalidPath", err)
	}
	// Jail root rejected.
	if _, _, err := fs.Open("s1", ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("root: got %v, want ErrInvalidPath", err)
	}
	// Missing file → os.ErrNotExist.
	if _, _, err := fs.Open("s1", "nope.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing: got %v, want os.ErrNotExist", err)
	}
}

func TestRenameAndMkdir(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)

	if err := fs.Write("s1", "a.txt", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	// Rename within root.
	if err := fs.Rename("s1", "a.txt", "b.txt"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if b, _, _ := fs.Read("s1", "b.txt"); string(b) != "hi" {
		t.Fatalf("renamed content = %q, want hi", b)
	}
	// Move into a new (auto-created) subdir.
	if err := fs.Rename("s1", "b.txt", "sub/c.txt"); err != nil {
		t.Fatalf("move: %v", err)
	}
	if b, _, _ := fs.Read("s1", "sub/c.txt"); string(b) != "hi" {
		t.Fatalf("moved content = %q, want hi", b)
	}
	// Mkdir (nested).
	if err := fs.Mkdir("s1", "world/region"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	es, err := fs.List("s1", "world")
	if err != nil || len(es) != 1 || es[0].Name != "region" || !es[0].IsDir {
		t.Fatalf("mkdir result: %+v err=%v", es, err)
	}
	// Jail: traversal rejected on both args.
	if err := fs.Rename("s1", "../x", "y"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("rename traversal from: %v", err)
	}
	if err := fs.Rename("s1", "sub/c.txt", "../escape"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("rename traversal to: %v", err)
	}
	if err := fs.Mkdir("s1", "../evil"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("mkdir traversal: %v", err)
	}
	// Cannot rename/mkdir the jail root itself.
	if err := fs.Rename("s1", "", "x"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("rename root: %v", err)
	}
	if err := fs.Mkdir("s1", ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("mkdir root: %v", err)
	}
}

// TestRenameOntoDirectoryCollisionRefusesConsistentlyWithCopy is the review
// round-2 fix (Important 4): before it, Rename had no pre-flight guard at
// all — a directory-involving collision reached the OS's raw rename() error
// unwrapped, which internal/api's fileErr maps to Internal ("internal
// error"), while Copy for the IDENTICAL shape already returned
// ErrDestinationExists -> AlreadyExists. Same mistake, two different
// answers. This test covers the TYPE-MISMATCH shapes specifically (file onto
// an existing dir, dir onto an existing file, and — still allowed — file
// onto an existing file): Rename refuses those up front with the same
// sentinel Copy uses, before ever calling the OS rename(). It does NOT cover
// dir onto an existing dir — a same-type collision a later round narrowed
// this guard to stop pre-refusing (see files_test.go's
// TestRenameDirectoryOntoExistingEmptyDirectorySucceeds and
// TestRenameDirectoryOntoExistingNonEmptyDirectoryGivesDestinationExists,
// rename_unix_test.go, and Rename's own doc comment in files.go for why).
func TestRenameOntoDirectoryCollisionRefusesConsistentlyWithCopy(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "afile.txt", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "adir/keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	// FILE renamed onto an existing DIRECTORY.
	if err := fs.Rename("s1", "afile.txt", "adir"); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("rename file onto existing dir: got %v, want ErrDestinationExists", err)
	}
	// The source is untouched — a refused rename must not have moved it.
	if b, _, err := fs.Read("s1", "afile.txt"); err != nil || string(b) != "hi" {
		t.Fatalf("afile.txt = %q err=%v, want %q (rename must not have proceeded)", b, err, "hi")
	}
	// Neither is the destination.
	if b, _, err := fs.Read("s1", "adir/keepme.txt"); err != nil || string(b) != "precious" {
		t.Fatalf("adir/keepme.txt = %q err=%v, want %q", b, err, "precious")
	}

	// DIRECTORY renamed onto an existing FILE — the mirror shape.
	if err := fs.Rename("s1", "adir", "afile.txt"); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("rename dir onto existing file: got %v, want ErrDestinationExists", err)
	}
	if b, _, err := fs.Read("s1", "afile.txt"); err != nil || string(b) != "hi" {
		t.Fatalf("afile.txt = %q err=%v, want %q (rename must not have proceeded)", b, err, "hi")
	}
	if b, _, err := fs.Read("s1", "adir/keepme.txt"); err != nil || string(b) != "precious" {
		t.Fatalf("adir/keepme.txt = %q err=%v, want %q (dir must not have been renamed away)", b, err, "precious")
	}

	// FILE renamed onto an existing FILE — still allowed (the OS's own
	// atomic rename() overwrite, unaffected by this guard).
	if err := fs.Write("s1", "bfile.txt", []byte("stale")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Rename("s1", "afile.txt", "bfile.txt"); err != nil {
		t.Fatalf("rename file onto existing file: %v", err)
	}
	if b, _, err := fs.Read("s1", "bfile.txt"); err != nil || string(b) != "hi" {
		t.Fatalf("bfile.txt = %q err=%v, want %q", b, err, "hi")
	}
}

// TestRenameDirectoryOntoExistingEmptyDirectorySucceeds is the regression
// test for the S2b review finding (whole-branch review, Important 4):
// TestRenameOntoDirectoryCollisionRefusesConsistentlyWithCopy above widened
// the guard to refuse ANY destination-exists collision with a directory on
// either side — including dir renamed onto an existing EMPTY dir, which
// rename(2) has always allowed on Linux (POSIX rename() replaces an empty
// destination directory). Before that guard existed at all, a deploy script
// that pre-creates a target folder and renames into it worked; the guard's
// first cut broke it with a 409 and no deprecation. Only a TYPE mismatch
// (file vs. dir) is refused up front now — a same-type dir/dir collision is
// left to the OS rename() call itself, the same way file/file already was.
func TestRenameDirectoryOntoExistingEmptyDirectorySucceeds(t *testing.T) {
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

	if err := fs.Rename("s1", "src", "dst"); err != nil {
		t.Fatalf("rename dir onto existing EMPTY dir: got %v, want nil (POSIX-legal move)", err)
	}
	// The source is gone…
	if _, err := os.Stat(filepath.Join(root, "s1", "src")); !os.IsNotExist(err) {
		t.Fatalf("src still exists after rename: err=%v", err)
	}
	// …and its content is now living under the destination name.
	if b, _, err := fs.Read("s1", "dst/marker.txt"); err != nil || string(b) != "from src" {
		t.Fatalf("dst/marker.txt = %q err=%v, want %q", b, err, "from src")
	}
}

func TestCopyRecursiveAndCap(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "src", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "src/a.txt", []byte("aaaa")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "src/sub/b.txt", []byte("bbbb")); err != nil {
		t.Fatal(err)
	}

	// Copy a directory tree (8 bytes total) under a generous cap.
	n, err := fs.Copy("s1", "src", "dst", 1<<20)
	if err != nil {
		t.Fatalf("copy dir: %v", err)
	}
	if n != 8 {
		t.Fatalf("copied = %d, want 8", n)
	}
	if b, _, _ := fs.Read("s1", "dst/a.txt"); string(b) != "aaaa" {
		t.Fatalf("dst/a.txt = %q", b)
	}
	if b, _, _ := fs.Read("s1", "dst/sub/b.txt"); string(b) != "bbbb" {
		t.Fatalf("dst/sub/b.txt = %q", b)
	}

	// Copy a single file.
	if _, err := fs.Copy("s1", "src/a.txt", "copy_a.txt", 1<<20); err != nil {
		t.Fatalf("copy file: %v", err)
	}
	if b, _, _ := fs.Read("s1", "copy_a.txt"); string(b) != "aaaa" {
		t.Fatalf("copy_a.txt = %q", b)
	}

	// Cap exceeded → ErrTooLarge, and the partial destination is removed.
	if _, err := fs.Copy("s1", "src", "toobig", 4); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("cap: got %v, want ErrTooLarge", err)
	}
	if _, err := fs.List("s1", "toobig"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial dst should be removed, got err=%v", err)
	}

	// Jail: traversal rejected.
	if _, err := fs.Copy("s1", "../x", "y", 1<<20); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("copy traversal from: %v", err)
	}
	if _, err := fs.Copy("s1", "src", "../y", 1<<20); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("copy traversal to: %v", err)
	}
	// Cannot copy a dir into itself.
	if _, err := fs.Copy("s1", "src", "src/inner", 1<<20); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("copy into self: %v", err)
	}
}

// TestCopyOntoExistingDirectoryPreservesIt guards a Critical found in review
// (S2b-2b Task 2, 2026-08-13): the ORIGINAL cleanup path on a copyTree
// error — unconditional root.RemoveAll(toRel), under the comment "clean up
// whatever partial tree we created" — was only true when copyTree actually
// created something. For a directory source landing on a destination that
// already existed, copyTree's FIRST action was root.Mkdir(dst, 0o755),
// which failed immediately with EEXIST — nothing had been created yet — so
// the "partial tree" cleanup instead deleted the caller's PRE-EXISTING
// destination directory and everything inside it, then reported only the
// Mkdir error.
//
// Today, this ordinary (non-racing) case never reaches that code at all:
// Copy's own Stat-based pre-check (the toExisted/IsDir test, before copyRoot
// is ever called) refuses it up front with ErrDestinationExists — see
// TestCopyRootIgnoresStaleToExistedDir for the narrower, race-only path that
// still reaches copyRoot's own root.Mkdir/EEXIST handling. This test copies
// a directory onto an existing, non-empty directory and asserts the
// existing directory and its content survive the failed copy.
func TestCopyOntoExistingDirectoryPreservesIt(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "src/a.txt", []byte("new")); err != nil {
		t.Fatal(err)
	}
	// The pre-existing destination: a directory with its own file in it.
	if err := fs.Mkdir("s1", "dst"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "dst/keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	_, copyErr := fs.Copy("s1", "src", "dst", 1<<20)

	// Survival is asserted FIRST and with Fatalf: on a regression, this is
	// the headline finding (a pre-existing directory silently destroyed),
	// and the test output must lead with THAT, not with an unrelated
	// error-value mismatch two checks below it (round-2 review finding).
	b, _, readErr := fs.Read("s1", "dst/keepme.txt")
	if readErr != nil {
		t.Fatalf("dst/keepme.txt was destroyed by the failed copy: %v", readErr)
	}
	if string(b) != "precious" {
		t.Fatalf("dst/keepme.txt = %q, want %q", b, "precious")
	}

	if copyErr == nil {
		t.Fatal("copy dir onto existing dir: got nil error, want a refusal")
	} else if !errors.Is(copyErr, ErrDestinationExists) {
		t.Fatalf("copy dir onto existing dir: got %v, want ErrDestinationExists", copyErr)
	}
	// The copy did not happen either — src's file must not have landed.
	if _, _, err := fs.Read("s1", "dst/a.txt"); err == nil {
		t.Fatal("dst/a.txt should not exist — the copy must not have partially succeeded")
	}
}

// TestCopyFileOntoExistingDirectoryRefusedNotDestroyed is the other
// destructive shape from the same review finding: a FILE source landing on
// an existing DIRECTORY. Before the fix, copyTree's leaf branch called
// root.Create(dst), which failed when dst is a directory (EISDIR) — nothing
// copied — and the old cleanup then removed the whole pre-existing
// directory anyway. Copy's pre-check (the Stat-based toExisted/IsDir test in
// Copy, before copyRoot is ever called) now catches this shape up front and
// returns ErrDestinationExists directly — copyRoot's own O_CREATE|O_EXCL
// EISDIR path (see TestCopyRootIgnoresStaleToExistedFile) is what a RACED-in
// directory hits instead, not this ordinary, non-racing case.
func TestCopyFileOntoExistingDirectoryRefusedNotDestroyed(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", "dst"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "a.txt", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "dst/keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	_, copyErr := fs.Copy("s1", "a.txt", "dst", 1<<20)

	// Survival first — see the comment on the same ordering in
	// TestCopyOntoExistingDirectoryPreservesIt above.
	b, _, readErr := fs.Read("s1", "dst/keepme.txt")
	if readErr != nil {
		t.Fatalf("dst/keepme.txt was destroyed by the failed copy: %v", readErr)
	}
	if string(b) != "precious" {
		t.Fatalf("dst/keepme.txt = %q, want %q", b, "precious")
	}

	if copyErr == nil {
		t.Fatal("copy file onto existing dir: got nil error, want a refusal")
	} else if !errors.Is(copyErr, ErrDestinationExists) {
		t.Fatalf("copy file onto existing dir: got %v, want ErrDestinationExists", copyErr)
	}
}

// TestCopyFileOntoExistingFileStillOverwrites locks in the one collision
// shape Copy CAN resolve safely: a plain file replacing an existing plain
// file. root.Create truncates the destination in place — the same
// overwrite-in-place behavior root.Rename already gets from the OS — so this
// must keep working exactly as it did before the fix above.
func TestCopyFileOntoExistingFileStillOverwrites(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "a.txt", []byte("new-content")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "b.txt", []byte("stale-content-that-should-be-gone")); err != nil {
		t.Fatal(err)
	}

	if _, err := fs.Copy("s1", "a.txt", "b.txt", 1<<20); err != nil {
		t.Fatalf("copy file onto existing file: %v", err)
	}
	if b, _, err := fs.Read("s1", "b.txt"); err != nil || string(b) != "new-content" {
		t.Fatalf("b.txt = %q err=%v, want %q", b, err, "new-content")
	}
}

// TestCopyOverCapOntoExistingFileLeavesItUntouched pins Copy's destructive
// direction for the one collision it allows (file replacing file), which no
// prior test actually exercised: `if created { RemoveAll }` (files.go, the
// cleanup gate) was reachable-but-unverified for toExisted==true — every
// existing test either never reached that error path for an existing
// destination (TestCopyFileOntoExistingFileStillOverwrites has no error),
// returned before copyRoot for the directory-collision cases, or only
// exercised created==true (TestCopyRecursiveAndCap's cap-exceeded case,
// where the destination is fresh). Review, round 3: a mutation to
// `if created || toExisted { RemoveAll }` — the exact shape a future
// "restore the old cleanup" edit would take — passed the entire suite
// before this test existed, silently reintroducing the original data loss
// for exactly this case.
//
// The reachable shape is ordinary, not exotic: CopyPath derives maxBytes
// from remaining disk quota, so "copy a large file onto an existing file
// while near quota" happens in production. copyRoot's maxBytes check runs
// BEFORE the destination is ever opened (let alone truncated) — see the
// file leaf branch — so today the destination is untouched either way; this
// test is what makes that fact load-bearing instead of merely true by
// inspection.
func TestCopyOverCapOntoExistingFileLeavesItUntouched(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "a.txt", []byte("this content is well over the cap")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "b.txt", []byte("original content — must survive untouched")); err != nil {
		t.Fatal(err)
	}

	_, copyErr := fs.Copy("s1", "a.txt", "b.txt", 4) // cap far below a.txt's size

	if copyErr == nil {
		t.Fatal("copy over cap onto existing file: got nil error, want ErrTooLarge")
	} else if !errors.Is(copyErr, ErrTooLarge) {
		t.Fatalf("copy over cap onto existing file: got %v, want ErrTooLarge", copyErr)
	}
	if b, _, err := fs.Read("s1", "b.txt"); err != nil || string(b) != "original content — must survive untouched" {
		t.Fatalf("b.txt = %q err=%v, want %q (a copy that never opened the destination must not have touched it)", b, err, "original content — must survive untouched")
	}
}

// TestCopyRootIgnoresStaleToExistedFile guards a round-2 review finding: the
// first fix gated Copy's destructive cleanup on toExisted, a Stat taken
// immediately before the copy — safe against the ORIGINAL bug, but not
// against a race, because the tenant's own server process writes into this
// same bind-mounted /data tree. A file (or directory) can appear at dst in
// the gap between that Stat and the copy attempt itself: Stat said absent,
// but the creation syscall then fails EEXIST because something real is
// there — and a cleanup still trusting the STALE "absent" snapshot deletes
// it anyway, the original data loss through a smaller door.
//
// This cannot be reproduced through Copy with true concurrency in a
// deterministic test, so it calls copyRoot directly (same package, internal
// API) with toExisted=false — exactly what a Stat taken a moment too early
// would have reported — while dst already exists on disk, exactly what a
// race would have produced by the time the creation syscall actually runs.
// Asserts: the destination survives, nothing is copied, and created comes
// back false so a caller could never justify deleting it.
func TestCopyRootIgnoresStaleToExistedFile(t *testing.T) {
	root := t.TempDir()
	jail := filepath.Join(root, "s1")
	if err := os.MkdirAll(jail, 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "src.txt", []byte("new")); err != nil {
		t.Fatal(err)
	}
	// What a race would have created behind Copy's Stat's back.
	if err := fs.Write("s1", "dst.txt", []byte("precious, raced in")); err != nil {
		t.Fatal(err)
	}

	osRoot, err := os.OpenRoot(jail)
	if err != nil {
		t.Fatal(err)
	}
	defer osRoot.Close()
	srcInfo, err := osRoot.Stat("src.txt")
	if err != nil {
		t.Fatal(err)
	}

	var copied int64
	// toExisted=false: the stale belief a Stat taken too early would have
	// produced, even though dst.txt is really sitting there right now.
	created, copyErr := copyRoot(osRoot, "src.txt", "dst.txt", srcInfo, false, 1<<20, &copied, jailOwner(osRoot))

	// Survival first (see the ordering comment on the Copy-level tests above).
	b, err := os.ReadFile(filepath.Join(jail, "dst.txt"))
	if err != nil {
		t.Fatalf("dst.txt (raced in) was destroyed: %v", err)
	}
	if string(b) != "precious, raced in" {
		t.Fatalf("dst.txt = %q, want %q", b, "precious, raced in")
	}

	if created {
		t.Fatal("created = true for a destination this call did not make — a caller would delete it on cleanup")
	}
	if copyErr == nil {
		t.Fatal("copyRoot with a stale toExisted: got nil error, want a refusal")
	} else if !errors.Is(copyErr, ErrDestinationExists) {
		t.Fatalf("copyRoot with a stale toExisted: got %v, want ErrDestinationExists", copyErr)
	}
}

// TestCopyRootIgnoresStaleToExistedDir is the directory-source mirror of
// TestCopyRootIgnoresStaleToExistedFile: a directory races into existence at
// dst, root.Mkdir's own EEXIST is what must be trusted, and created must
// come back false regardless of what a preceding Stat believed.
func TestCopyRootIgnoresStaleToExistedDir(t *testing.T) {
	root := t.TempDir()
	jail := filepath.Join(root, "s1")
	if err := os.MkdirAll(filepath.Join(jail, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs := New(root)
	if err := fs.Write("s1", "src/a.txt", []byte("new")); err != nil {
		t.Fatal(err)
	}
	// What a race would have created behind Copy's Stat's back.
	if err := fs.Mkdir("s1", "dst"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write("s1", "dst/keepme.txt", []byte("precious, raced in")); err != nil {
		t.Fatal(err)
	}

	osRoot, err := os.OpenRoot(jail)
	if err != nil {
		t.Fatal(err)
	}
	defer osRoot.Close()
	srcInfo, err := osRoot.Stat("src")
	if err != nil {
		t.Fatal(err)
	}

	var copied int64
	created, copyErr := copyRoot(osRoot, "src", "dst", srcInfo, false, 1<<20, &copied, jailOwner(osRoot))

	b, err := os.ReadFile(filepath.Join(jail, "dst", "keepme.txt"))
	if err != nil {
		t.Fatalf("dst/keepme.txt (raced in) was destroyed: %v", err)
	}
	if string(b) != "precious, raced in" {
		t.Fatalf("dst/keepme.txt = %q, want %q", b, "precious, raced in")
	}

	if created {
		t.Fatal("created = true for a destination this call did not make — a caller would delete it on cleanup")
	}
	if copyErr == nil {
		t.Fatal("copyRoot with a stale toExisted: got nil error, want a refusal")
	} else if !errors.Is(copyErr, ErrDestinationExists) {
		t.Fatalf("copyRoot with a stale toExisted: got %v, want ErrDestinationExists", copyErr)
	}
}

// TestWriteStreamAtomicOverwriteIsClean verifies that WriteStream successfully
// overwrites an existing file: the old content is replaced atomically.
func TestWriteStreamAtomicOverwriteIsClean(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)

	// Write initial content.
	if _, err := s.WriteStream("srv1", "Foo.jar", bytes.NewReader([]byte("old")), 1<<20, 0); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	// Overwrite with new content.
	if _, err := s.WriteStream("srv1", "Foo.jar", bytes.NewReader([]byte("new content here")), 1<<20, 0); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "srv1", "Foo.jar"))
	if err != nil || string(got) != "new content here" {
		t.Fatalf("overwrite content = %q err %v", got, err)
	}
}

func TestWriteStreamRejectsShortUpload(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)
	// Declare 10 bytes but only deliver 6 → truncated upload.
	_, err := s.WriteStream("srv1", "plugins/a.jar", bytes.NewReader([]byte("PK\x03\x04ab")), 1<<20, 10)
	if !errors.Is(err, ErrIncompleteUpload) {
		t.Fatalf("err = %v, want ErrIncompleteUpload", err)
	}
	// Target must not exist and no .part- leftovers.
	if _, statErr := os.Stat(filepath.Join(root, "srv1", "plugins", "a.jar")); !os.IsNotExist(statErr) {
		t.Fatalf("truncated upload was committed: %v", statErr)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "srv1", "plugins"))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".part-") {
			t.Fatalf("leftover part file: %s", e.Name())
		}
	}
}

func TestWriteStreamAcceptsExactSize(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(root)
	payload := []byte("PK\x03\x04rest")
	n, err := s.WriteStream("srv1", "plugins/ok.jar", bytes.NewReader(payload), 1<<20, int64(len(payload)))
	if err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("n = %d, want %d", n, len(payload))
	}
	got, _ := os.ReadFile(filepath.Join(root, "srv1", "plugins", "ok.jar"))
	if string(got) != string(payload) {
		t.Fatalf("content = %q", got)
	}
}

// TestCreateRefusesExistingFileAndLeavesItIntact is the store-level guard for
// "New File" in the panel — this slice's own claim was that Create was the
// only one of the four name-collision inputs with a live client-side refusal
// but no server-side one; whole-branch review I1 found that claim FALSE
// (Mkdir had the identical gap — see TestMkdirRefusesExistingDirectoryFinalComponent
// above, closed in the same review round) so a stale listing snapshot let
// either Create silently truncate an existing file, or Mkdir silently no-op
// onto an existing folder, and still report success either way. The refusal
// itself (ErrDestinationExists) is the cheap half of this test; the second
// assertion — the pre-existing content survived byte-for-byte — is the half
// this project has repeatedly found unpinned (Copy's own rollback bug,
// S2b-2b Task 2).
func TestCreateRefusesExistingFileAndLeavesItIntact(t *testing.T) {
	fs, _ := jail(t)
	if err := fs.Write("s1", "keepme.txt", []byte("precious")); err != nil {
		t.Fatal(err)
	}

	if err := fs.Create("s1", "keepme.txt", []byte("clobber")); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("Create onto existing file: err = %v, want ErrDestinationExists", err)
	}
	b, _, err := fs.Read("s1", "keepme.txt")
	if err != nil || string(b) != "precious" {
		t.Fatalf("keepme.txt after refused Create = %q err=%v, want %q", b, err, "precious")
	}
}

// TestCreateMakesParentsAndAdoptsOwnership mirrors Write's ownership contract
// (owner.go): a directory this package creates must be handed to the game
// uid, or the game container can no longer create anything inside it
// (incident 2026-07-20, elmsmp — a root-owned file the game container
// could not overwrite).
func TestCreateMakesParentsAndAdoptsOwnership(t *testing.T) {
	fs, _ := jail(t)
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}})

	if err := fs.Create("s1", "config/foo/bar.yml", []byte("a: 1\n")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	for _, want := range []string{"config", "config/foo", "config/foo/bar.yml"} {
		if !hasChown(*calls, want, 1000, 1000) {
			t.Fatalf("%q not chowned to the game uid; chowns = %v", want, chownedNames(*calls))
		}
	}
	b, _, err := fs.Read("s1", "config/foo/bar.yml")
	if err != nil || string(b) != "a: 1\n" {
		t.Fatalf("Read after Create = %q err=%v", b, err)
	}
}

// TestCreateRemovesFileWhenAdoptFails: authorship of rel is not in doubt —
// the O_EXCL open succeeding IS the proof this call created it, the same
// reasoning copyRoot uses for its own created-vs-toExisted split (files.go,
// copyRoot's doc comment) — so a failure AFTER the open (write, close, or
// adopt) must not leave that file behind. Without a rollback here, a failed
// adopt is the elmsmp hazard (2026-07-20) twice over: the file is both
// left behind AND still root-owned, and every later identical Create then
// gets a PERMANENT, misleading ErrDestinationExists for a path the caller
// was told never got created.
func TestCreateRemovesFileWhenAdoptFails(t *testing.T) {
	fs, root := jail(t)
	origOwnerOf, origChownAt := ownerOf, chownAt
	ownerOf = func(_ *os.Root, name string) (int, int, bool) {
		if name == "." {
			return 1000, 1000, true
		}
		return 0, 0, true
	}
	wantErr := errors.New("chown boom")
	chownAt = func(_ *os.Root, _ string, _, _ int) error { return wantErr }
	t.Cleanup(func() { ownerOf, chownAt = origOwnerOf, origChownAt })

	err := fs.Create("s1", "fresh.txt", []byte("hello"))
	if !errors.Is(err, wantErr) {
		t.Fatalf("Create err = %v, want %v", err, wantErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, "s1", "fresh.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("file left behind after failed adopt: statErr = %v, want IsNotExist", statErr)
	}

	// The rollback must have actually freed the path, not just removed the
	// bytes: a second, identical Create must succeed rather than getting a
	// permanent ErrDestinationExists for a file the caller was told never
	// got created.
	ownerOf, chownAt = origOwnerOf, origChownAt
	if err := fs.Create("s1", "fresh.txt", []byte("hello")); err != nil {
		t.Fatalf("Create after rollback: %v, want nil (path should be free again)", err)
	}
}

// TestCreateStillRefusesPathEscape: Create must not weaken CleanRel's
// invariants — traversal, absolute paths, and a leading backslash (which
// CleanRel's own explicit strings.HasPrefix(p, `\`) check rejects
// regardless of GOOS, unlike a drive-letter shape like "C:\evil", which
// only filepath.IsAbs recognises and only on Windows — verified by running
// this exact case against a real Linux kernel via `docker run golang:1.25`,
// where it is accepted as an ordinary (if odd) file name, not rejected; so
// it is deliberately not asserted here) are rejected exactly as every other
// file operation rejects them.
func TestCreateStillRefusesPathEscape(t *testing.T) {
	fs, _ := jail(t)

	for _, p := range []string{"../escape.txt", "/etc/passwd", `\evil`, "s1/../../escape"} {
		if err := fs.Create("s1", p, []byte("x")); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Create(%q): err = %v, want ErrInvalidPath", p, err)
		}
	}
	// Jail root itself.
	if err := fs.Create("s1", "", []byte("x")); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Create(root): err = %v, want ErrInvalidPath", err)
	}
	// Write cap still applies.
	if err := fs.Create("s1", "big.bin", make([]byte, WriteCap+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Create over WriteCap: err = %v, want ErrTooLarge", err)
	}
}
