//go:build linux

package provision

import (
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

// TestJailPresetSeedRefusesSymlinkEscapes: writePresetSeed runs from Provision,
// which a node-to-node move or a reprovision re-runs over a data dir the tenant
// has had write access to for as long as the server existed. It had the
// Geyser seed's shape — os.Stat "not found" on a dangling link, then
// os.MkdirAll + os.WriteFile through it and a chown of the result — for
// spigot.yml, bukkit.yml, purpur.yml and config/paper-world-defaults.yml.
func TestJailPresetSeedRefusesSymlinkEscapes(t *testing.T) {
	srv := store.Server{ID: "attacker", Type: "PAPER", PerfPreset: PresetV2}
	seed := func(dataDir string) error { return writePresetSeed(srv, dataDir) }

	runJailEscapeCases(t, jailDirs, []jailEscapeCase{
		{
			name: "spigot.yml is a dangling relative link out of the data dir",
			plant: func(t *testing.T, dataDir, _ string) {
				symlink(t, filepath.Join("..", "outside", "spigot.yml"), filepath.Join(dataDir, "spigot.yml"))
			},
			op:     seed,
			refuse: true,
			absent: []string{"spigot.yml"},
		},
		{
			name: "bukkit.yml is a dangling absolute link out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				symlink(t, filepath.Join(outside, "bukkit.yml"), filepath.Join(dataDir, "bukkit.yml"))
			},
			op:     seed,
			refuse: true,
			absent: []string{"bukkit.yml"},
		},
		{
			name: "the config directory links out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				mkdirs(t, filepath.Join(outside, "cfgdir"))
				symlink(t, filepath.Join("..", "outside", "cfgdir"), filepath.Join(dataDir, "config"))
			},
			op:     seed,
			refuse: true,
			absent: []string{filepath.Join("cfgdir", "paper-world-defaults.yml")},
		},
		{
			// purpur.yml is seeded only for PURPUR, so the PAPER rows above
			// never reach it.
			name: "purpur.yml is a dangling relative link out of the data dir (PURPUR)",
			plant: func(t *testing.T, dataDir, _ string) {
				symlink(t, filepath.Join("..", "outside", "purpur.yml"), filepath.Join(dataDir, "purpur.yml"))
			},
			op: func(dataDir string) error {
				return writePresetSeed(store.Server{ID: "attacker", Type: "PURPUR", PerfPreset: PresetV2}, dataDir)
			},
			refuse: true,
			absent: []string{"purpur.yml"},
		},
	})
}
