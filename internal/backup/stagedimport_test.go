package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A world import in two phases (R-N4 B7b): staging extracts and validates the
// archive beside /data and leaves /data alone — the platform snapshots it
// next — and only the commit replaces it.
func TestStagedImportLeavesDataUntilCommitted(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "world.zip")
	writeZipArchive(t, arch, map[string]string{
		"world/":            "",
		"world/level.dat":   "LEVEL",
		"server.properties": "motd=imported",
	})
	ctx := context.Background()

	if err := m.StageArchive(ctx, "s1", arch); err != nil {
		t.Fatalf("StageArchive: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dataRoot, "s1", "old.txt")); err != nil || string(got) != "old" {
		t.Fatalf("staging touched /data: old.txt = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(dataRoot, "s1.import", "world", "level.dat")); err != nil || string(got) != "LEVEL" {
		t.Fatalf("staged world/level.dat = %q, %v", got, err)
	}

	if err := m.CommitStaged(ctx, "s1"); err != nil {
		t.Fatalf("CommitStaged: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1", "old.txt")); err == nil {
		t.Fatal("old content survived the commit")
	}
	if got, err := os.ReadFile(filepath.Join(dataRoot, "s1", "world", "level.dat")); err != nil || string(got) != "LEVEL" {
		t.Fatalf("world/level.dat after the commit = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1.import")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging dir after the commit: %v, want gone", err)
	}
}

// A commit with nothing staged — never staged here, or discarded — changes
// nothing: /data stays.
func TestCommitWithoutAStagedImportLeavesData(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	ctx := context.Background()
	if err := m.CommitStaged(ctx, "s1"); !errors.Is(err, ErrNoStagedImport) {
		t.Fatalf("CommitStaged with nothing staged: %v, want ErrNoStagedImport", err)
	}
	assertOldWorldSurvives(t, dataRoot)

	// A plain file where the staging directory would be is not an import.
	if err := os.WriteFile(filepath.Join(dataRoot, "s1.import"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.CommitStaged(ctx, "s1"); !errors.Is(err, ErrNoStagedImport) {
		t.Fatalf("CommitStaged over a file: %v, want ErrNoStagedImport", err)
	}
	if got, err := os.ReadFile(filepath.Join(dataRoot, "s1", "old.txt")); err != nil || string(got) != "old" {
		t.Fatalf("old.txt = %q, %v", got, err)
	}
}

// Discarding drops the staged files and leaves /data; a commit after it has
// nothing to commit. Discarding twice, or with nothing staged, is fine.
func TestDiscardStagedDropsTheStagedImport(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "world.tar.gz")
	writeTarGzArchive(t, arch, map[string]string{"world/": "", "world/level.dat": "LEVEL"})
	ctx := context.Background()
	if err := m.StageArchive(ctx, "s1", arch); err != nil {
		t.Fatalf("StageArchive: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := m.DiscardStaged(ctx, "s1"); err != nil {
			t.Fatalf("DiscardStaged #%d: %v", i+1, err)
		}
	}
	assertOldWorldSurvives(t, dataRoot)
	if err := m.CommitStaged(ctx, "s1"); !errors.Is(err, ErrNoStagedImport) {
		t.Fatalf("CommitStaged after a discard: %v, want ErrNoStagedImport", err)
	}
}

// An archive that fails validation is refused at staging, with the reason,
// and leaves neither a staging directory nor a changed /data.
func TestStagingRefusesABadArchive(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(arch, []byte("this is not an archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := m.StageArchive(context.Background(), "s1", arch)
	if !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "unsupported archive format") {
		t.Fatalf("StageArchive: %v, want ErrBadArchive (unsupported format)", err)
	}
	assertOldWorldSurvives(t, dataRoot)
}

// Staging keeps the user-upload ceilings: it is the customer's archive.
func TestStagingKeepsTheUploadCaps(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	m.extractCap = 16
	arch := filepath.Join(t.TempDir(), "big.tar.gz")
	writeTarGzArchive(t, arch, map[string]string{"world/": "", "world/level.dat": strings.Repeat("L", 64)})
	if err := m.StageArchive(context.Background(), "s1", arch); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("StageArchive over the cap: %v, want ErrTooLarge", err)
	}
	assertOldWorldSurvives(t, dataRoot)
}

// Every entry point checks the id before it joins it onto a path it removes.
func TestStagedImportRejectsPathTraversalServerID(t *testing.T) {
	m, dataRoot := newImportManager(t)
	victim := filepath.Join(filepath.Dir(dataRoot), "victim.import")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(victim)
	ctx := context.Background()
	arch := filepath.Join(t.TempDir(), "world.zip")
	writeZipArchive(t, arch, map[string]string{"world/": "", "world/level.dat": "LEVEL"})
	for name, call := range map[string]func() error{
		"stage":   func() error { return m.StageArchive(ctx, "../victim", arch) },
		"commit":  func() error { return m.CommitStaged(ctx, "../victim") },
		"discard": func() error { return m.DiscardStaged(ctx, "../victim") },
	} {
		if err := call(); !errors.Is(err, ErrInvalidID) {
			t.Fatalf("%s with ../victim: %v, want ErrInvalidID", name, err)
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("a directory outside the data root was touched: %v", err)
	}
}

// A swap that removed the old files but could not move the staged ones into
// place says so (ErrSwapIncomplete) and leaves the staged files where they are
// — they are the import, and nothing else holds them (B7b review, M6).
func TestASwapThatStopsHalfWayKeepsTheStagedFiles(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "world.zip")
	writeZipArchive(t, arch, map[string]string{"world/": "", "world/level.dat": "LEVEL"})
	ctx := context.Background()
	if err := m.StageArchive(ctx, "s1", arch); err != nil {
		t.Fatalf("StageArchive: %v", err)
	}
	m.rename = func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: errors.New("device busy")}
	}
	if err := m.CommitStaged(ctx, "s1"); !errors.Is(err, ErrSwapIncomplete) {
		t.Fatalf("CommitStaged: %v, want ErrSwapIncomplete", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("/data after the failed move: %v — the error says the old files are gone", err)
	}
	if got, err := os.ReadFile(filepath.Join(dataRoot, "s1.import", "world", "level.dat")); err != nil || string(got) != "LEVEL" {
		t.Fatalf("the staged files after a half-way swap: %q, %v — want them kept", got, err)
	}
}

// A removal of the old files that fails part-way is a half-way swap too: the
// staged files are kept. A one-step import (a server move's ImportNodeArchive)
// drops them, as it always did.
func TestAWipeThatStopsPartWay(t *testing.T) {
	ctx := context.Background()
	arch := filepath.Join(t.TempDir(), "world.zip")
	writeZipArchive(t, arch, map[string]string{"world/": "", "world/level.dat": "LEVEL"})
	failWipe := func(m *Manager, dataRoot string) {
		m.removeAll = func(p string) error {
			if p == filepath.Join(dataRoot, "s1") {
				return errors.New("unlinkat s1/region: device busy")
			}
			return os.RemoveAll(p)
		}
	}

	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	if err := m.StageArchive(ctx, "s1", arch); err != nil {
		t.Fatalf("StageArchive: %v", err)
	}
	failWipe(m, dataRoot)
	if err := m.CommitStaged(ctx, "s1"); !errors.Is(err, ErrSwapIncomplete) {
		t.Fatalf("CommitStaged: %v, want ErrSwapIncomplete", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1.import", "world", "level.dat")); err != nil {
		t.Fatalf("the staged files after a failed wipe: %v — want them kept", err)
	}

	m, dataRoot = newImportManager(t)
	seedOldWorld(t, dataRoot)
	failWipe(m, dataRoot)
	if err := m.ImportNodeArchive(ctx, "s1", arch); err == nil || errors.Is(err, ErrSwapIncomplete) {
		t.Fatalf("ImportNodeArchive: %v, want the wipe's own error", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1.import")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a one-step import left its staging behind: %v", err)
	}
}
