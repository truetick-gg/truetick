//go:build unix && privileged

// Privileged, like transfers_owner_unix_test.go: only a root process can hand a
// file to a foreign uid, which is exactly how the control-plane and agent run on
// the boxes. Behind the build tag so an ordinary `go test ./...` never reports a
// pass it did not check. Run:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  go test -tags privileged ./internal/provision/ -run TestPumpkin -v

package provision

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"mchost/internal/store"
)

// The re-stamped pumpkin.toml really lands on disk owned by Pumpkin's uid
// (2613), through the jail's Lchown and the rename — a root-owned config is one
// the game process cannot rewrite on boot.
func TestPumpkinRestampOwnedByGameUIDOnDisk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pumpkin.toml")
	if err := os.WriteFile(path, []byte("[networking.rcon]\npassword = \"legacy-node-pw\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syncPumpkinRconPassword(store.Server{ID: "pk", Type: "PUMPKIN"}, "9f7c8aa406fe5834607d0fb2ba430696", dir); err != nil {
		t.Fatalf("sync: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), `password = "9f7c8aa406fe5834607d0fb2ba430696"`) {
		t.Fatalf("pumpkin.toml = %q (err %v)", b, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if st.Uid != pumpkinUID || st.Gid != pumpkinGID {
		t.Fatalf("pumpkin.toml owned by %d:%d, want %d:%d", st.Uid, st.Gid, pumpkinUID, pumpkinGID)
	}
}
