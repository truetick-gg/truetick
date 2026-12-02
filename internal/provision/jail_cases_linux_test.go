//go:build linux

// Shared harness for the per-writer jail tables of batch B02 (findings sec-01 /
// rest:sec-01, part 2): the writers and readers B01 did not migrate — the
// Geyser seed, the perf-preset seed, hardcore's level.dat patch, the voice chat
// config, the network forwarding render (config/paper-global.yml,
// server.properties, velocity.toml, the wiring receipt) and forwarding.secret.
// B01's TestJailRefusesSymlinkEscapes keeps the fixed paths B01 migrated; each
// B02 writer gets its own TestJail* table in jail_<writer>_linux_test.go built
// on the runners below, so one writer's refusal can never satisfy another's row.
//
// Linux-only for the same reasons as B01's table (real symlinks and FIFOs; the
// boxes are Linux). Run with:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  env GOFLAGS=-p=2 go test -count=1 ./internal/provision/ -run TestJail -v
package provision

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// jailEscapeCase is one row of a per-writer escape table: plant a trap in the
// tenant's own data dir, run the root-side writer or reader, and prove nothing
// outside the data dir was read into it or changed.
type jailEscapeCase struct {
	name string
	// plant builds the trap under dataDir (the tenant's bind-mounted /data) and
	// outside (a sibling standing in for another tenant's dir or the
	// control-plane filesystem).
	plant func(t *testing.T, dataDir, outside string)
	// op runs the writer/reader the way Provision/EnsureCurrent would.
	op func(dataDir string) error
	// refuse: the trap is a symlink on a path the op must read or write, so the
	// jail has to refuse the op with an error. false: the trap sits on a name
	// only this package uses (the old predictable "<file>.tmp", hardcore's own
	// backup name) and the op must succeed WITHOUT going through it.
	refuse bool
	// absent lists paths, relative to outside, that the op would create if it
	// followed the link; none may exist afterwards.
	absent []string
	// leak returns out-of-jail content, beyond jailCanary, that must never be
	// copied into the data dir.
	leak func(t *testing.T) string
	// after runs extra checks on the data dir once the op returned — e.g. that
	// the in-jail file still got its update when the trap was only ignored.
	after func(t *testing.T, dataDir string)
}

// runJailEscapeCases runs each row in a fresh pair of dirs from dirs.
func runJailEscapeCases(t *testing.T, dirs func(*testing.T) (dataDir, outside string), cases []jailEscapeCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, outside := dirs(t)
			tc.plant(t, dataDir, outside)
			before := snapshotTree(t, outside)
			err := tc.op(dataDir)
			switch {
			case tc.refuse && err == nil:
				t.Fatal("op returned nil: it followed the escaping symlink instead of refusing it")
			case !tc.refuse && err != nil:
				t.Fatalf("op must succeed by leaving a trap on a name only we use alone, got: %v", err)
			}
			if dataDirContains(t, dataDir, jailCanary) {
				t.Fatal("an out-of-jail secret was copied into the data dir")
			}
			for _, rel := range tc.absent {
				if _, err := os.Lstat(filepath.Join(outside, rel)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the op created %s outside the data dir (lstat err=%v)", rel, err)
				}
			}
			if diff := diffTrees(before, snapshotTree(t, outside)); diff != "" {
				t.Fatalf("the op changed the tree outside the data dir:\n%s", diff)
			}
			if tc.leak != nil {
				if needle := tc.leak(t); dataDirContains(t, dataDir, needle) {
					t.Fatalf("out-of-jail content %q was copied into the data dir", needle)
				}
			}
			if tc.after != nil {
				tc.after(t, dataDir)
			}
		})
	}
}

// jailFIFOCase is one row of a per-writer FIFO table. A tenant's jar runs as
// the game uid with /data writable, so it can replace any fixed path with a
// FIFO. An open without O_NONBLOCK then parks the root-owned op forever —
// during PreStart the game container is stopped and nobody opens the other
// end — holding the per-server lock with the server counted as starting (the
// class B01 closed for the proxy-protocol patch).
type jailFIFOCase struct {
	name string
	// plant prepares the data dir and returns the FIFO's path.
	plant func(t *testing.T, dataDir string) (fifo string)
	op    func(dataDir string) error
	// wantErr: the op must refuse the FIFO. false where the FIFO sits on a
	// name the op may legitimately drop instead (the unwire's own receipt).
	wantErr bool
}

// runJailFIFOCases requires every op to return within 5s.
func runJailFIFOCases(t *testing.T, dirs func(*testing.T) (dataDir, outside string), cases []jailFIFOCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, _ := dirs(t)
			fifo := tc.plant(t, dataDir)
			done := make(chan error, 1)
			go func() { done <- tc.op(dataDir) }()
			select {
			case err := <-done:
				if tc.wantErr && err == nil {
					t.Fatal("op returned nil on a planted FIFO; want an error")
				}
				if !tc.wantErr && err != nil {
					t.Fatalf("op must drop the planted FIFO and carry on, got: %v", err)
				}
			case <-time.After(5 * time.Second):
				// O_RDWR on a FIFO never blocks and counts as both ends, so it
				// releases the op whichever side it is parked on; then report.
				if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
					_ = f.Close()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
					}
				}
				t.Fatal("op blocked on a planted FIFO: the open needs O_NONBLOCK and a regular-file check")
			}
		})
	}
}

// mkdirs creates dir and its parents, failing the test on error.
func mkdirs(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

// mkfifo creates a FIFO at path (parents included) and returns path.
func mkfifo(t *testing.T, path string) string {
	t.Helper()
	mkdirs(t, filepath.Dir(path))
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatalf("mkfifo %s: %v", path, err)
	}
	return path
}

// writeFileBytes writes b to path (creating parents), failing the test on error.
func writeFileBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	mkdirs(t, filepath.Dir(path))
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// assertRegularFile fails unless path is a regular file (not a symlink, FIFO
// or directory) — a trap on the name must have been replaced, not kept.
func assertRegularFile(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("%s is %s, want a regular file", path, fi.Mode())
	}
}
