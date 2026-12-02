//go:build linux

package provision

import (
	"os"
	"path/filepath"
	"testing"
)

// levelFixture is a real, non-hardcore level.dat (the fixture hardcore_test.go
// seeds worlds with) — a file patchLevelHardcore would happily patch.
func levelFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "levelnbt", "testdata", "level-hardcore-off.dat"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return b
}

// TestJailHardcoreRefusesSymlinkEscapes: applyHardcoreFlag runs on every start
// and wake of a server whose owner set the Hardcore toggle. Before the jail
// patchLevelHardcore os.Stat'ed and os.ReadFile'd <level>/level.dat through
// any symlink, wrote the ORIGINAL bytes to level.dat_mchost.bak with
// os.WriteFile and the patched ones to the predictable level.dat.tmp — both
// following a link planted on that name — then chowned and renamed. A link on
// level.dat copied another tenant's world file into the attacker's dir; a link
// on the world dir patched the other tenant's world in place; a link on either
// of our own names turned our write into a write anywhere.
func TestJailHardcoreRefusesSymlinkEscapes(t *testing.T) {
	patch := func(dataDir string) error {
		return patchLevelHardcore(filepath.Join(dataDir, "world", "level.dat"), dataDir, true)
	}
	levelLeak := func(t *testing.T) string { return string(levelFixture(t)) }

	runJailEscapeCases(t, jailDirs, []jailEscapeCase{
		{
			name: "level.dat is a relative link to another tenant's world",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFileBytes(t, filepath.Join(outside, "level.dat"), levelFixture(t))
				mkdirs(t, filepath.Join(dataDir, "world"))
				symlink(t, filepath.Join("..", "..", "outside", "level.dat"), filepath.Join(dataDir, "world", "level.dat"))
			},
			op:     patch,
			refuse: true,
			leak:   levelLeak,
		},
		{
			name: "level.dat is an absolute link to another tenant's world",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFileBytes(t, filepath.Join(outside, "level.dat"), levelFixture(t))
				mkdirs(t, filepath.Join(dataDir, "world"))
				symlink(t, filepath.Join(outside, "level.dat"), filepath.Join(dataDir, "world", "level.dat"))
			},
			op:     patch,
			refuse: true,
			leak:   levelLeak,
		},
		{
			name: "the world directory links to another tenant's world",
			plant: func(t *testing.T, dataDir, outside string) {
				writeFileBytes(t, filepath.Join(outside, "victimworld", "level.dat"), levelFixture(t))
				symlink(t, filepath.Join("..", "outside", "victimworld"), filepath.Join(dataDir, "world"))
			},
			op:     patch,
			refuse: true,
			absent: []string{filepath.Join("victimworld", "level.dat_mchost.bak")},
		},
		{
			name: "our backup name level.dat_mchost.bak is a link out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				seedWorld(t, dataDir, "world", false)
				writeFile(t, filepath.Join(outside, "victim"), jailCanary)
				symlink(t, filepath.Join("..", "..", "outside", "victim"), filepath.Join(dataDir, "world", "level.dat_mchost.bak"))
			},
			op:     patch,
			refuse: false,
			after: func(t *testing.T, dataDir string) {
				if !readHardcore(t, filepath.Join(dataDir, "world", "level.dat")) {
					t.Fatal("the world's own level.dat was not patched")
				}
				assertRegularFile(t, filepath.Join(dataDir, "world", "level.dat_mchost.bak"))
			},
		},
		{
			name: "the old predictable temp name level.dat.tmp is a link out of the data dir",
			plant: func(t *testing.T, dataDir, outside string) {
				seedWorld(t, dataDir, "world", false)
				writeFile(t, filepath.Join(outside, "victim"), jailCanary)
				symlink(t, filepath.Join("..", "..", "outside", "victim"), filepath.Join(dataDir, "world", "level.dat.tmp"))
			},
			op:     patch,
			refuse: false,
			after: func(t *testing.T, dataDir string) {
				level := filepath.Join(dataDir, "world", "level.dat")
				assertRegularFile(t, level)
				if !readHardcore(t, level) {
					t.Fatal("the world's own level.dat was not patched")
				}
			},
		},
	})
}

// TestJailHardcoreRefusesFIFOWithoutBlocking: a FIFO at level.dat passed the
// old size check (a FIFO stats as 0 bytes) and os.ReadFile then blocked forever
// waiting for a writer, inside PreStart. The write side had the same wedge: the
// pre-jail patch os.WriteFile'd level.dat_mchost.bak and the predictable
// level.dat.tmp, and opening a FIFO for writing blocks until a reader comes —
// which, with the game container stopped, is never.
func TestJailHardcoreRefusesFIFOWithoutBlocking(t *testing.T) {
	patch := func(dataDir string) error {
		return patchLevelHardcore(filepath.Join(dataDir, "world", "level.dat"), dataDir, true)
	}
	runJailFIFOCases(t, jailDirs, []jailFIFOCase{
		{
			name: "world/level.dat is a FIFO",
			plant: func(t *testing.T, dataDir string) string {
				return mkfifo(t, filepath.Join(dataDir, "world", "level.dat"))
			},
			op:      patch,
			wantErr: true,
		},
		{
			// Our own backup name: whatever sits there is replaced by a fresh
			// file, never opened, so the patch still lands.
			name: "our backup name level.dat_mchost.bak is a FIFO",
			plant: func(t *testing.T, dataDir string) string {
				seedWorld(t, dataDir, "world", false)
				return mkfifo(t, filepath.Join(dataDir, "world", "level.dat_mchost.bak"))
			},
			op:      patch,
			wantErr: false,
		},
		{
			// Not our name any more (the temp is unpredictable), so a FIFO
			// there is never opened.
			name: "the old predictable temp name level.dat.tmp is a FIFO",
			plant: func(t *testing.T, dataDir string) string {
				seedWorld(t, dataDir, "world", false)
				return mkfifo(t, filepath.Join(dataDir, "world", "level.dat.tmp"))
			},
			op:      patch,
			wantErr: false,
		},
	})
}
