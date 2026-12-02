package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func archivesIn(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tar.gz") {
			n++
		}
	}
	return n
}

func unchangedFixture(t *testing.T) (m *Manager, dataRoot, backupRoot string) {
	t.Helper()
	dataRoot, backupRoot = t.TempDir(), t.TempDir()
	seedSizedWorld(t, dataRoot, "s1", 4096)
	return New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 3), dataRoot, backupRoot
}

// A sleeping server's daily backup, with nothing changed since the last one,
// is not taken again (ADR-0107): no second archive of the same files.
func TestAutoBackupOfUnchangedFilesIsSkipped(t *testing.T) {
	m, _, backupRoot := unchangedFixture(t)
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); !errors.Is(err, ErrUnchanged) {
		t.Fatalf("second automatic backup of the same files: %v, want ErrUnchanged", err)
	}
	if n := archivesIn(t, filepath.Join(backupRoot, "s1")); n != 1 {
		t.Fatalf("%d archives, want 1", n)
	}
}

// Any change under the data directory brings the next backup: a write, a new
// file, a deletion, a rename — a sleeping server's files change without it
// running (file manager, SFTP, a restore, a world import).
func TestAnyChangeBringsTheNextAutoBackup(t *testing.T) {
	for name, change := range map[string]func(dataRoot string) error{
		"write": func(d string) error {
			p := filepath.Join(d, "s1", "world", "region", "r.0.0.mca")
			if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
				return err
			}
			later := time.Now().Add(time.Minute) // same size: only the mtime tells
			return os.Chtimes(p, later, later)
		},
		"new file": func(d string) error {
			return os.WriteFile(filepath.Join(d, "s1", "ops.json"), []byte("[]"), 0o644)
		},
		"delete": func(d string) error {
			return os.Remove(filepath.Join(d, "s1", "world", "region", "r.0.0.mca"))
		},
		"rename": func(d string) error {
			return os.Rename(filepath.Join(d, "s1", "world"), filepath.Join(d, "s1", "world_old"))
		},
	} {
		m, dataRoot, backupRoot := unchangedFixture(t)
		if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
			t.Fatal(err)
		}
		if err := change(dataRoot); err != nil {
			t.Fatal(err)
		}
		if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
			t.Fatalf("%s: %v, want a new backup", name, err)
		}
		if n := archivesIn(t, filepath.Join(backupRoot, "s1")); n != 2 {
			t.Fatalf("%s: %d archives, want 2", name, n)
		}
	}
}

// The newest automatic archive deleted since (by hand, or by retention): the
// files are not backed up as they are any more, so the backup is taken.
func TestAutoBackupIsTakenWhenItsArchiveIsGone(t *testing.T) {
	m, _, backupRoot := unchangedFixture(t)
	b, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
		t.Fatalf("after the archive was deleted: %v, want a new backup", err)
	}
	if n := archivesIn(t, filepath.Join(backupRoot, "s1")); n != 1 {
		t.Fatalf("%d archives, want 1", n)
	}
}

// Only the automatic kind is skipped: a backup the owner asks for, a schedule's
// and the snapshots that protect an operation are always taken — and they do
// not count as the newest automatic one either.
func TestOnlyAutomaticBackupsAreSkipped(t *testing.T) {
	m, _, backupRoot := unchangedFixture(t)
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{KindManual, KindScheduled, KindPreop, KindReaped, ""} {
		if _, err := m.CreateFileOfKind(context.Background(), "s1", kind); err != nil {
			t.Fatalf("kind %q over unchanged files: %v, want it taken", kind, err)
		}
	}
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); !errors.Is(err, ErrUnchanged) {
		t.Fatalf("automatic after the others: %v, want ErrUnchanged", err)
	}
	if n := archivesIn(t, filepath.Join(backupRoot, "s1")); n != 6 {
		t.Fatalf("%d archives, want 6", n)
	}
}

// The record is not an archive to anything that scans backup directories: the
// store's listing (memStore here; the agent's and na-1's scanners match the
// same *.tar.gz suffix) and the stale-part sweep, which must not remove it.
func TestTheFingerprintRecordIsNotAnArchive(t *testing.T) {
	m, _, backupRoot := unchangedFixture(t)
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(backupRoot, "s1", autoFingerprintFile)
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(rec, old, old); err != nil {
		t.Fatal(err)
	}
	if n, err := RemoveStaleParts(backupRoot, time.Hour, time.Now()); err != nil || n != 0 {
		t.Fatalf("stale-part sweep removed %d (%v), want 0", n, err)
	}
	if _, err := os.Stat(rec); err != nil {
		t.Fatalf("record gone after the stale-part sweep: %v", err)
	}
	if n := archivesIn(t, filepath.Join(backupRoot, "s1")); n != 1 {
		t.Fatalf("%d archives, want 1", n)
	}
}

// The fingerprint is taken BEFORE the archive is written: a file changed while
// the archive was being written is not in it, and the next automatic backup
// must be taken. Recording the fingerprint after the archive would skip it —
// a change no backup holds.
func TestAChangeDuringTheArchiveBringsTheNextOne(t *testing.T) {
	m, dataRoot, _ := unchangedFixture(t)
	rename := m.rename
	m.rename = func(from, to string) error { // the archive is written, not yet promoted
		if err := os.WriteFile(filepath.Join(dataRoot, "s1", "late.txt"), []byte("x"), 0o644); err != nil {
			return err
		}
		return rename(from, to)
	}
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
		t.Fatal(err)
	}
	m.rename = rename
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
		t.Fatalf("after a change during the archive: %v, want a new backup", err)
	}
}

// A restore rewrites the world: the next automatic backup is taken. A change
// of mode alone counts too.
func TestRestoreAndModeChangeBringTheNextAutoBackup(t *testing.T) {
	ctx := context.Background()
	m, dataRoot, _ := unchangedFixture(t)
	b, err := m.Create(ctx, "s1") // a backup to restore, through the store
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFileOfKind(ctx, "s1", KindAuto); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(ctx, "s1", b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFileOfKind(ctx, "s1", KindAuto); err != nil {
		t.Fatalf("after a restore: %v, want a new backup", err)
	}
	if err := os.Chmod(filepath.Join(dataRoot, "s1", "world", "region", "r.0.0.mca"), 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFileOfKind(ctx, "s1", KindAuto); err != nil {
		t.Fatalf("after a mode change: %v, want a new backup", err)
	}
}

// The archive the record names, at another size than it was written —
// truncated, replaced — is not a copy to skip on.
func TestAnArchiveOfAnotherSizeIsNotSkippedOn(t *testing.T) {
	m, _, _ := unchangedFixture(t)
	b, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(b.Path, b.SizeBytes/2); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto); err != nil {
		t.Fatalf("after the archive was truncated: %v, want a new backup", err)
	}
}
