package files

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chownCall is one recorded ownership change, in jail-relative path space.
type chownCall struct {
	name string
	uid  int
	gid  int
}

// fakeOwners installs the ownership seams so these tests run on any OS
// (os.Chown is unavailable on Windows dev boxes, and a test process cannot
// chown to a foreign uid even on Unix).
//
// owners maps jail-relative paths to their uid/gid. A path that is NOT in the
// map reads back as root-owned (0/0) — which is exactly what prod looks like:
// the control-plane and agent containers run as root, so every directory and
// file our file API creates lands as uid 0 unless we hand it back.
//
// Recorded chowns are also applied to owners, so a later lookup in the same
// test sees the new owner.
func fakeOwners(t *testing.T, owners map[string][2]int) *[]chownCall {
	t.Helper()
	origOwnerOf, origChownAt := ownerOf, chownAt
	calls := make([]chownCall, 0, 4)
	ownerOf = func(_ *os.Root, name string) (int, int, bool) {
		if o, ok := owners[name]; ok {
			return o[0], o[1], true
		}
		return 0, 0, true // created by us → root-owned, as in prod
	}
	chownAt = func(_ *os.Root, name string, uid, gid int) error {
		calls = append(calls, chownCall{name: name, uid: uid, gid: gid})
		owners[name] = [2]int{uid, gid}
		return nil
	}
	t.Cleanup(func() { ownerOf, chownAt = origOwnerOf, origChownAt })
	return &calls
}

// jail creates <root>/s1 and returns a FileStore over root.
func jail(t *testing.T) (*FileStore, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	return New(root), root
}

func hasChown(calls []chownCall, name string, uid, gid int) bool {
	for _, c := range calls {
		if c.name == name && c.uid == uid && c.gid == gid {
			return true
		}
	}
	return false
}

func hasChownPrefix(calls []chownCall, prefix string, uid, gid int) bool {
	for _, c := range calls {
		if strings.HasPrefix(c.name, prefix) && c.uid == uid && c.gid == gid {
			return true
		}
	}
	return false
}

func chownedNames(calls []chownCall) []string {
	out := make([]string, 0, len(calls))
	for _, c := range calls {
		out = append(out, c.name)
	}
	return out
}

// TestUploadCreatingModsDirHandsItToTheGameUID is the regression test for the
// 2026-07-29 titanevents incident: the first mod upload created /data/mods
// (the game server had never run as FABRIC, so itzg had not created it), the
// directory landed root-owned, and from then on every Modrinth install by the
// game container (uid 1000) failed with AccessDeniedException on
// "<jar>.download" — bricking the server AND blocking the owner from fixing it
// through the panel.
func TestUploadCreatingModsDirHandsItToTheGameUID(t *testing.T) {
	fs, _ := jail(t)
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}})

	if _, err := fs.WriteStream("s1", "mods/fzzy_config.jar", bytes.NewReader([]byte("PK\x03\x04jar")), 1<<20, 0); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if !hasChown(*calls, "mods", 1000, 1000) {
		t.Fatalf("created mods dir was not handed to the game uid; chowns = %v", chownedNames(*calls))
	}
	// The uploaded jar is chowned while still a part file, so the published
	// path never exists root-owned.
	if !hasChownPrefix(*calls, "mods/fzzy_config.jar.part-", 1000, 1000) {
		t.Fatalf("uploaded jar was not handed to the game uid; chowns = %v", chownedNames(*calls))
	}
}

// TestUploadRepairsPreexistingRootOwnedDir covers the boxes that already carry
// the damage: a mods/ that an earlier upload created as root must be repaired
// by the next upload rather than staying unwritable forever.
func TestUploadRepairsPreexistingRootOwnedDir(t *testing.T) {
	fs, root := jail(t)
	if err := os.MkdirAll(filepath.Join(root, "s1", "mods"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}, "mods": {0, 0}})

	if _, err := fs.WriteStream("s1", "mods/x.jar", bytes.NewReader([]byte("PK\x03\x04")), 1<<20, 0); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if !hasChown(*calls, "mods", 1000, 1000) {
		t.Fatalf("pre-existing root-owned mods dir not repaired; chowns = %v", chownedNames(*calls))
	}
}

// TestUploadLeavesForeignOwnedDirAlone: only root-owned (i.e. OUR leftovers)
// directories are repaired. A directory owned by some other uid — e.g. a
// Pumpkin server's data tree, which runs as 2613 — is left untouched.
func TestUploadLeavesForeignOwnedDirAlone(t *testing.T) {
	fs, root := jail(t)
	if err := os.MkdirAll(filepath.Join(root, "s1", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}, "plugins": {2613, 2613}})

	if _, err := fs.WriteStream("s1", "plugins/x.jar", bytes.NewReader([]byte("PK\x03\x04")), 1<<20, 0); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	for _, c := range *calls {
		if c.name == "plugins" {
			t.Fatalf("foreign-owned dir was chowned to %d:%d", c.uid, c.gid)
		}
	}
}

// TestWriteChownsCreatedDirAndFile covers the buffered Write path (config edits
// from the file manager), not just streamed uploads.
func TestWriteChownsCreatedDirAndFile(t *testing.T) {
	fs, _ := jail(t)
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}})

	if err := fs.Write("s1", "config/foo/bar.yml", []byte("a: 1\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	for _, want := range []string{"config", "config/foo", "config/foo/bar.yml"} {
		if !hasChown(*calls, want, 1000, 1000) {
			t.Fatalf("%q not chowned to the game uid; chowns = %v", want, chownedNames(*calls))
		}
	}
}

// TestMkdirChownsEachCreatedComponent: "new folder" in the file manager must
// produce game-owned directories at every level it creates, and must not touch
// a level that already existed with a valid owner.
func TestMkdirChownsEachCreatedComponent(t *testing.T) {
	fs, root := jail(t)
	if err := os.MkdirAll(filepath.Join(root, "s1", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}, "a": {1000, 1000}})

	if err := fs.Mkdir("s1", "a/b/c"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if !hasChown(*calls, "a/b", 1000, 1000) || !hasChown(*calls, "a/b/c", 1000, 1000) {
		t.Fatalf("created components not chowned; chowns = %v", chownedNames(*calls))
	}
	if hasChown(*calls, "a", 1000, 1000) {
		t.Fatalf("pre-existing, correctly-owned dir was chowned; chowns = %v", chownedNames(*calls))
	}
}

// TestRenameChownsCreatedParents: moving a file into a not-yet-existing folder
// creates that folder — it must be game-owned too.
func TestRenameChownsCreatedParents(t *testing.T) {
	fs, _ := jail(t)
	if err := fs.Write("s1", "a.jar", []byte("x")); err != nil {
		t.Fatal(err)
	}
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}})

	if err := fs.Rename("s1", "a.jar", "mods/a.jar"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if !hasChown(*calls, "mods", 1000, 1000) {
		t.Fatalf("created dest parent not chowned; chowns = %v", chownedNames(*calls))
	}
}

// TestCopyChownsCreatedTree: a recursive copy creates a whole subtree; every
// directory and file in it must belong to the game uid.
func TestCopyChownsCreatedTree(t *testing.T) {
	fs, root := jail(t)
	if err := os.MkdirAll(filepath.Join(root, "s1", "src", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "s1", "src", "sub", "f.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := fakeOwners(t, map[string][2]int{".": {1000, 1000}, "src": {1000, 1000}, "src/sub": {1000, 1000}})

	if _, err := fs.Copy("s1", "src", "dst/copy", 1<<20); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	for _, want := range []string{"dst", "dst/copy", "dst/copy/sub", "dst/copy/sub/f.txt"} {
		if !hasChown(*calls, want, 1000, 1000) {
			t.Fatalf("%q not chowned to the game uid; chowns = %v", want, chownedNames(*calls))
		}
	}
}

// TestUploadAbortsWhenChownFails: publishing a file the game container cannot
// replace is a failure mode that stays silent for days and then bricks a boot
// (incident 2026-07-20, elmsmp) — so a failed chown fails the upload and
// leaves nothing behind, including on overwrite (the previous file survives).
func TestUploadAbortsWhenChownFails(t *testing.T) {
	fs, root := jail(t)
	if err := os.MkdirAll(filepath.Join(root, "s1", "mods"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "s1", "mods", "keep.jar"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	origOwnerOf, origChownAt := ownerOf, chownAt
	ownerOf = func(_ *os.Root, name string) (int, int, bool) {
		if name == "." || name == "mods" {
			return 1000, 1000, true
		}
		return 0, 0, true
	}
	wantErr := errors.New("chown boom")
	chownAt = func(_ *os.Root, _ string, _, _ int) error { return wantErr }
	t.Cleanup(func() { ownerOf, chownAt = origOwnerOf, origChownAt })

	_, err := fs.WriteStream("s1", "mods/keep.jar", bytes.NewReader([]byte("new bytes")), 1<<20, 0)
	if !errors.Is(err, wantErr) {
		t.Fatalf("WriteStream err = %v, want %v", err, wantErr)
	}
	b, readErr := os.ReadFile(filepath.Join(root, "s1", "mods", "keep.jar"))
	if readErr != nil || string(b) != "old" {
		t.Fatalf("target file = %q (%v), want the untouched original", b, readErr)
	}
	ents, err := os.ReadDir(filepath.Join(root, "s1", "mods"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.Contains(e.Name(), ".part-") {
			t.Fatalf("part file left behind: %s", e.Name())
		}
	}
}

// TestWritesSkipChownWhenOwnershipUnavailable: on a platform with no Unix
// ownership (Windows dev boxes) the file API behaves exactly as before —
// directories and files are still created, nothing is chowned.
func TestWritesSkipChownWhenOwnershipUnavailable(t *testing.T) {
	fs, root := jail(t)
	origOwnerOf, origChownAt := ownerOf, chownAt
	ownerOf = func(_ *os.Root, _ string) (int, int, bool) { return 0, 0, false }
	chowned := 0
	chownAt = func(_ *os.Root, _ string, _, _ int) error { chowned++; return nil }
	t.Cleanup(func() { ownerOf, chownAt = origOwnerOf, origChownAt })

	if _, err := fs.WriteStream("s1", "mods/x.jar", bytes.NewReader([]byte("PK\x03\x04")), 1<<20, 0); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if chowned != 0 {
		t.Fatalf("chown called %d times with ownership unavailable", chowned)
	}
	if _, err := os.Stat(filepath.Join(root, "s1", "mods", "x.jar")); err != nil {
		t.Fatalf("upload did not land: %v", err)
	}
}

// TestWritesSkipChownWhenJailIsRootOwned: if the server's data dir itself is
// root-owned there is no game uid to hand anything to, and chowning to 0:0
// would be a no-op — so we make no calls at all.
func TestWritesSkipChownWhenJailIsRootOwned(t *testing.T) {
	fs, _ := jail(t)
	calls := fakeOwners(t, map[string][2]int{".": {0, 0}})

	if _, err := fs.WriteStream("s1", "mods/x.jar", bytes.NewReader([]byte("PK\x03\x04")), 1<<20, 0); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("chowns with a root-owned jail = %v, want none", chownedNames(*calls))
	}
}
