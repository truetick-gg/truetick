//go:build linux

// Symlink-jail rows for the Pumpkin config writers (B03 moved them onto the
// B01 jail). Same shape and helpers as jail_symlink_linux_test.go: a tenant's
// own code can plant a symlink at /data/pumpkin.toml, and the root-owned seed
// (Provision) and RCON re-stamp (EnsureCurrent, every start) must refuse it,
// leaving nothing outside the data dir read or changed. Run like the others:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  env GOFLAGS=-p=2 go test -count=1 ./internal/provision/ -run TestJailPumpkin -v
package provision

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

func TestJailPumpkinRefusesSymlinkEscapes(t *testing.T) {
	pk := store.Server{ID: "pk", Type: "PUMPKIN"}
	const pw = "9f7c8aa406fe5834607d0fb2ba430696"
	outsideRcon := "[networking.rcon]\npassword = \"" + jailCanary + "\"\n"

	cases := []struct {
		name    string
		plant   func(t *testing.T, dataDir, outside string) (external string)
		escaped func(dataDir string) bool
		absent  []string
		leak    func(t *testing.T) string
	}{
		{
			name: "seed: pumpkin.toml dangling -> relative ../ escape",
			plant: func(t *testing.T, dataDir, outside string) string {
				symlink(t, filepath.Join("..", "outside", "seeded.toml"), filepath.Join(dataDir, "pumpkin.toml"))
				return ""
			},
			escaped: func(dataDir string) bool {
				return writePumpkinConfigSeed(pk, Config{RconPassword: pw}, dataDir) == nil
			},
			absent: []string{"seeded.toml"},
		},
		{
			name: "re-stamp: pumpkin.toml -> an outside file with an rcon table",
			plant: func(t *testing.T, dataDir, outside string) string {
				victim := filepath.Join(outside, "victim.toml")
				writeFile(t, victim, outsideRcon)
				symlink(t, filepath.Join("..", "outside", "victim.toml"), filepath.Join(dataDir, "pumpkin.toml"))
				return victim
			},
			escaped: func(dataDir string) bool { return syncPumpkinRconPassword(pk, pw, dataDir) == nil },
		},
		{
			name: "re-stamp: pumpkin.toml -> /proc/self/environ (absolute)",
			plant: func(t *testing.T, dataDir, outside string) string {
				symlink(t, "/proc/self/environ", filepath.Join(dataDir, "pumpkin.toml"))
				return ""
			},
			escaped: func(dataDir string) bool { return syncPumpkinRconPassword(pk, pw, dataDir) == nil },
			leak:    environNeedle,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, outside := jailDirs(t)
			external := tc.plant(t, dataDir, outside)
			before := snapshotTree(t, outside)
			if tc.escaped(dataDir) {
				t.Fatal("op followed the symlink out of the jail instead of refusing it")
			}
			if dataDirContains(t, dataDir, jailCanary) {
				t.Fatal("an out-of-jail secret was copied into the data dir")
			}
			if external != "" {
				if b, err := os.ReadFile(external); err != nil || string(b) != outsideRcon {
					t.Fatalf("the external file was disturbed: %q (err %v)", b, err)
				}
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
		})
	}
}
