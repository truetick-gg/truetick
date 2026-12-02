//go:build linux

package provision

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

// TestJailGeyserSeedRefusesSymlinkEscapes: writeGeyserConfigSeed runs on every
// start and wake of a Paper/Purpur server with Bedrock crossplay on. Before the
// jail it os.Stat'ed plugins/Geyser-Spigot/config.yml and read "not found" —
// which is also what os.Stat says for a DANGLING symlink — as permission to
// seed: it then MkdirAll'd and os.WriteFile'd straight through the link and
// chowned the result to the game uid. A tenant got a file we created as root,
// handed to them, anywhere the control-plane can write (the secondary vector in
// rest:sec-01). A symlink on the file or on either parent directory must be
// refused with nothing created outside the data dir.
func TestJailGeyserSeedRefusesSymlinkEscapes(t *testing.T) {
	srv := store.Server{ID: "attacker", Type: "PAPER", BedrockCrossplay: true}
	seed := func(dataDir string) error { return writeGeyserConfigSeed(srv, Config{}, dataDir) }

	runJailEscapeCases(t, jailDirs, []jailEscapeCase{
		{
			name: "config.yml is a dangling relative link out of the data dir",
			plant: func(t *testing.T, dataDir, _ string) {
				dir := filepath.Join(dataDir, "plugins", "Geyser-Spigot")
				mkdirs(t, dir)
				symlink(t, filepath.Join("..", "..", "..", "outside", "planted.yml"), filepath.Join(dir, "config.yml"))
			},
			op:     seed,
			refuse: true,
			absent: []string{"planted.yml"},
		},
		{
			name: "config.yml is a dangling absolute link out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				dir := filepath.Join(dataDir, "plugins", "Geyser-Spigot")
				mkdirs(t, dir)
				symlink(t, filepath.Join(outside, "abs.yml"), filepath.Join(dir, "config.yml"))
			},
			op:     seed,
			refuse: true,
			absent: []string{"abs.yml"},
		},
		{
			name: "the Geyser-Spigot directory links out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				mkdirs(t, filepath.Join(outside, "geyserdir"))
				mkdirs(t, filepath.Join(dataDir, "plugins"))
				symlink(t, filepath.Join("..", "..", "outside", "geyserdir"), filepath.Join(dataDir, "plugins", "Geyser-Spigot"))
			},
			op:     seed,
			refuse: true,
			absent: []string{filepath.Join("geyserdir", "config.yml")},
		},
		{
			name: "the plugins directory links out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				mkdirs(t, filepath.Join(outside, "pluginsdir"))
				symlink(t, filepath.Join("..", "outside", "pluginsdir"), filepath.Join(dataDir, "plugins"))
			},
			op:     seed,
			refuse: true,
			absent: []string{filepath.Join("pluginsdir", "Geyser-Spigot")},
		},
	})
}

// TestJailGeyserSeedLeavesAnInJailDanglingLinkAlone: a dangling symlink that
// stays INSIDE the data dir is the tenant's own layout, not an escape. The seed
// is seed-once — something is at that name, so it is not ours to write — and it
// must neither write through the link (the pre-jail os.WriteFile created the
// link's target) nor fail the start over it.
func TestJailGeyserSeedLeavesAnInJailDanglingLinkAlone(t *testing.T) {
	dataDir, _ := jailDirs(t)
	dir := filepath.Join(dataDir, "plugins", "Geyser-Spigot")
	mkdirs(t, dir)
	symlink(t, "elsewhere.yml", filepath.Join(dir, "config.yml"))
	srv := store.Server{ID: "attacker", Type: "PAPER", BedrockCrossplay: true}

	if err := writeGeyserConfigSeed(srv, Config{}, dataDir); err != nil {
		t.Fatalf("an in-jail dangling link must not fail the seed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "elsewhere.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the seed wrote through the link and created its target (lstat err=%v)", err)
	}
	if target, err := os.Readlink(filepath.Join(dir, "config.yml")); err != nil || target != "elsewhere.yml" {
		t.Fatalf("the tenant's link was replaced: target=%q err=%v", target, err)
	}
}
