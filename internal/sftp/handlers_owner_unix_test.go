//go:build unix && privileged

// Privileged tests: real-syscall reproductions that only mean anything when
// the test process can chown to a foreign uid, i.e. when it runs as root —
// exactly how the SFTP daemon runs inside the control-plane/agent
// containers. They are behind a build tag rather than a runtime skip so that
// an ordinary `go test ./...` compiles and reports honestly instead of
// printing a SKIP that reads like coverage.
//
// Run them the way transfers_owner_unix_test.go was verified for incident
// 2026-07-20:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  go test -tags privileged ./internal/sftp/ -run TestSftp -v
//
// Without the ownership fix in handlers.go, every path below lands owned by
// 0:0 (root) — a customer's SFTP upload silently breaking the moment
// anything (e.g. a plugin's own dependency downloader) needs to write into
// it, exactly the "lobby"/LuckPerms incident this test class guards against.

package sftp

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/pkg/sftp"
)

const sftpTestGameUID, sftpTestGameGID = 1000, 1000

func ownerOnDiskSftp(t *testing.T, path string) (uid, gid int) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no Stat_t on %T", fi.Sys())
	}
	return int(st.Uid), int(st.Gid)
}

// End-to-end reproduction: the seam-level tests in handlers_owner_test.go
// prove we *call* chown; this proves a file the daemon creates several
// directories deep — exactly the LuckPerms libs/ case — really lands on disk
// owned by the game uid, not by the root uid the daemon process itself runs
// as.
func TestSftpFilewriteRealChownDeepPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chown(dir, sftpTestGameUID, sftpTestGameGID); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	h := newHandlers(root)
	w, err := h.FilePut.Filewrite(&sftp.Request{Method: "Put", Filepath: "/plugins/LuckPerms/libs/hikari.jar"})
	if err != nil {
		t.Fatalf("filewrite: %v", err)
	}
	if _, err := w.WriteAt([]byte("jar bytes"), 0); err != nil {
		t.Fatal(err)
	}
	if c, ok := w.(interface{ Close() error }); ok {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}

	for _, rel := range []string{
		"plugins",
		"plugins/LuckPerms",
		"plugins/LuckPerms/libs",
		"plugins/LuckPerms/libs/hikari.jar",
	} {
		uid, gid := ownerOnDiskSftp(t, filepath.Join(dir, rel))
		if uid != sftpTestGameUID || gid != sftpTestGameGID {
			t.Fatalf("%s owned by %d:%d, want %d:%d — the game process can no longer "+
				"write here (this is the LuckPerms libs/ AccessDeniedException)",
				rel, uid, gid, sftpTestGameUID, sftpTestGameGID)
		}
	}
}

// Same guarantee for a directory created directly via the SFTP Mkdir
// command (no accompanying file write).
func TestSftpMkdirRealChown(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chown(dir, sftpTestGameUID, sftpTestGameGID); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	h := newHandlers(root)
	if err := h.FileCmd.Filecmd(&sftp.Request{Method: "Mkdir", Filepath: "/plugins/NewPlugin"}); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	for _, rel := range []string{"plugins", "plugins/NewPlugin"} {
		uid, gid := ownerOnDiskSftp(t, filepath.Join(dir, rel))
		if uid != sftpTestGameUID || gid != sftpTestGameGID {
			t.Fatalf("%s owned by %d:%d, want %d:%d", rel, uid, gid, sftpTestGameUID, sftpTestGameGID)
		}
	}
}
