package sftp

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/sftp"
)

// chownCall records one rootChown invocation, in the order it happened, so
// tests can pin both the value and the top-down ordering (every ancestor
// directory before the leaf).
type chownCall struct {
	name     string
	uid, gid int
}

// fakeOwnership swaps both ownership seams for the duration of a test. When
// ok is false, rootStatOwner reports no ownership info at all — simulating a
// platform with no Unix ownership (Windows dev) — and reconcileOwner must
// become a complete no-op. chownErr, when non-nil, is returned by every
// rootChown call, used to prove a failed chown aborts the operation instead
// of silently publishing a root-owned entry (incident class
// server-properties-root-owner, 2026-07-20, one directory deeper).
func fakeOwnership(t *testing.T, uid, gid int, ok bool, chownErr error) *[]chownCall {
	t.Helper()
	origStat, origChown := rootStatOwner, rootChown
	t.Cleanup(func() { rootStatOwner, rootChown = origStat, origChown })

	var calls []chownCall
	rootStatOwner = func(_ *os.Root, _ string) (int, int, bool) {
		if !ok {
			return 0, 0, false
		}
		return uid, gid, true
	}
	rootChown = func(_ *os.Root, name string, u, g int) error {
		calls = append(calls, chownCall{name: name, uid: u, gid: g})
		return chownErr
	}
	return &calls
}

func TestFilewriteChownsNewFileAndEveryNewParentDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s1")
	root := openRootAt(t, dir)
	calls := fakeOwnership(t, 1000, 1000, true, nil)
	h := newHandlers(root)

	w, err := h.FilePut.Filewrite(&sftp.Request{Method: "Put", Filepath: "/plugins/LuckPerms/libs/hikari.jar"})
	if err != nil {
		t.Fatalf("filewrite: %v", err)
	}
	if c, ok := w.(io.Closer); ok {
		c.Close()
	}

	want := []string{"plugins", "plugins/LuckPerms", "plugins/LuckPerms/libs", "plugins/LuckPerms/libs/hikari.jar"}
	if len(*calls) != len(want) {
		t.Fatalf("chown calls = %+v, want paths %v", *calls, want)
	}
	for i, name := range want {
		if (*calls)[i].name != name || (*calls)[i].uid != 1000 || (*calls)[i].gid != 1000 {
			t.Fatalf("call %d = %+v, want name=%s uid=1000 gid=1000", i, (*calls)[i], name)
		}
	}
}

func TestFilewriteAbortsAndRemovesFileOnChownFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s1")
	root := openRootAt(t, dir)
	wantErr := errors.New("chown boom")
	fakeOwnership(t, 1000, 1000, true, wantErr)
	h := newHandlers(root)

	_, err := h.FilePut.Filewrite(&sftp.Request{Method: "Put", Filepath: "/a.txt"})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "a.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("a.txt should have been removed after chown failure, stat err = %v", statErr)
	}
}

func TestFilecmdMkdirChownsCreatedDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s1")
	root := openRootAt(t, dir)
	calls := fakeOwnership(t, 1000, 1000, true, nil)
	h := newHandlers(root)

	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Mkdir", Filepath: "/plugins/NewPlugin"}); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	want := []string{"plugins", "plugins/NewPlugin"}
	if len(*calls) != len(want) {
		t.Fatalf("chown calls = %+v, want %v", *calls, want)
	}
	for i, name := range want {
		if (*calls)[i].name != name {
			t.Fatalf("call %d = %+v, want name=%s", i, (*calls)[i], name)
		}
	}
}

func TestFilecmdRenameChownsNewParentDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s1")
	root := openRootAt(t, dir)

	// Create the source file with ownership enforcement off, so only the
	// rename's own new-parent-dir chown is under test. newHandlers captures
	// the reference owner once at construction (it doesn't change over a
	// session), so setup and the operation under test need separate handler
	// instances built under their own fake.
	fakeOwnership(t, 0, 0, false, nil)
	setupH := newHandlers(root)
	w, err := setupH.FilePut.Filewrite(&sftp.Request{Method: "Put", Filepath: "/a.txt"})
	if err != nil {
		t.Fatalf("filewrite: %v", err)
	}
	if c, ok := w.(io.Closer); ok {
		c.Close()
	}

	calls := fakeOwnership(t, 1000, 1000, true, nil)
	h := newHandlers(root)
	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Rename", Filepath: "/a.txt", Target: "/moved/b.txt"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	want := []string{"moved"}
	if len(*calls) != len(want) {
		t.Fatalf("chown calls = %+v, want %v", *calls, want)
	}
}

func TestFilewriteSkipsChownWhenOwnerUnknown(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s1")
	root := openRootAt(t, dir)
	calls := fakeOwnership(t, 0, 0, false, nil)
	h := newHandlers(root)

	w, err := h.FilePut.Filewrite(&sftp.Request{Method: "Put", Filepath: "/plugins/a.txt"})
	if err != nil {
		t.Fatalf("filewrite: %v", err)
	}
	if c, ok := w.(io.Closer); ok {
		c.Close()
	}
	if len(*calls) != 0 {
		t.Fatalf("expected no chown calls when owner unknown, got %+v", *calls)
	}
}
