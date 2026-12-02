//go:build unix && privileged

// Privileged tests: real-syscall reproductions that only mean anything when the
// test process can chown to a foreign uid, i.e. when it runs as root — exactly
// how the control-plane and agent run on the boxes. They are behind a build tag
// rather than a runtime skip so that an ordinary `go test ./...` compiles and
// reports honestly instead of printing a SKIP that reads like coverage.
//
// Run them the way they were verified for incident 2026-07-20:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  go test -tags privileged ./internal/provision/ -run TestAcceptsTransfers -v
//
// Without the ownership fix in transfers.go both tests fail with "owned by 0:0".

package provision

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"mchost/internal/store"
)

// End-to-end reproduction of incident 2026-07-20: the seam-level tests in
// transfers_test.go prove we *call* chown, this proves the file on disk really
// survives the rename still owned by the game uid. The data dir is owned by uid
// 1000, exactly as itzg leaves it.
func TestAcceptsTransfersPreservesOwnerOnDisk(t *testing.T) {
	const gameUID, gameGID = 1000, 1000

	dir := t.TempDir()
	if err := os.Chown(dir, gameUID, gameGID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "server.properties")
	if err := os.WriteFile(path, []byte("motd=hi\naccepts-transfers=false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, gameUID, gameGID); err != nil {
		t.Fatal(err)
	}

	if err := writeAcceptsTransfers(store.Server{Type: "PAPER", Version: "1.21.11"}, dir); err != nil {
		t.Fatal(err)
	}

	uid, gid := ownerOnDisk(t, path)
	if uid != gameUID || gid != gameGID {
		t.Fatalf("server.properties is now owned by %d:%d, want %d:%d — the game "+
			"container can no longer write it (itzg set-properties would exit 1)",
			uid, gid, gameUID, gameGID)
	}
}

// The same guarantee for a file we create from scratch: a fresh
// server.properties dropped into an itzg-owned data dir must not land as root.
func TestAcceptsTransfersFreshFileOwnerOnDisk(t *testing.T) {
	const gameUID, gameGID = 1000, 1000

	dir := t.TempDir()
	if err := os.Chown(dir, gameUID, gameGID); err != nil {
		t.Fatal(err)
	}
	if err := writeAcceptsTransfers(store.Server{Type: "PAPER", Version: "1.21.11"}, dir); err != nil {
		t.Fatal(err)
	}

	uid, gid := ownerOnDisk(t, filepath.Join(dir, "server.properties"))
	if uid != gameUID || gid != gameGID {
		t.Fatalf("fresh server.properties owned by %d:%d, want %d:%d", uid, gid, gameUID, gameGID)
	}
}

func ownerOnDisk(t *testing.T, path string) (uid, gid int) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no Stat_t on %T", fi.Sys())
	}
	return int(st.Uid), int(st.Gid)
}
