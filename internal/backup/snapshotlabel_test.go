package backup

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// R-N4 B6 (ADR-0102 §6): the offsite mirror takes each server's newest
// archive by mtime, so an operation's safety snapshot — the world a restore or
// a reset threw away — is written with SnapshotMtime, older than anything,
// and never becomes the server's copy in R2. Every other archive keeps the
// time it was written.

// newestByMtime is the scripts' pick (ls -1t | head -1) over dir's *.tar.gz:
// the newest modification time, ties by name.
func newestByMtime(t *testing.T, dir string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.tar.gz"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no archives in %s: %v", dir, err)
	}
	mtime := func(p string) time.Time {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime()
	}
	sort.SliceStable(paths, func(i, j int) bool {
		if mi, mj := mtime(paths[i]), mtime(paths[j]); !mi.Equal(mj) {
			return mi.After(mj)
		}
		return paths[i] < paths[j]
	})
	return paths[0]
}

func TestASafetySnapshotIsLabelledForTheOffsiteMirror(t *testing.T) {
	backupRoot := t.TempDir()
	m := New(platformDataRoot(t, "s1"), backupRoot, nil, 7)
	before := time.Now().Add(-time.Second) // filesystem timestamps may round
	regular, err := m.CreateFileOfKind(context.Background(), "s1", KindAuto)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := m.CreateFileOfKind(context.Background(), "s1", KindPreop)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(snap.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(SnapshotMtime) {
		t.Fatalf("snapshot mtime = %v, want the label %v", fi.ModTime(), SnapshotMtime)
	}
	if snap.CreatedAt.Before(before) {
		t.Fatalf("snapshot CreatedAt = %v — the row keeps the real time, only the file carries the label", snap.CreatedAt)
	}
	// The newer file is the snapshot, and the mirror still takes the backup.
	if got := newestByMtime(t, filepath.Join(backupRoot, "s1")); got != regular.Path {
		t.Fatalf("the newest archive by mtime is %s, want the backup %s, not the snapshot", got, regular.Path)
	}
}

func TestEveryOtherKindKeepsItsWriteTime(t *testing.T) {
	m := New(platformDataRoot(t, "s1"), t.TempDir(), nil, 7)
	for _, kind := range []string{"", KindAuto, KindManual, KindScheduled, KindReaped, KindAdopted, KindLegacy, "a-later-kind"} {
		before := time.Now().Add(-time.Second)
		b, err := m.CreateFileOfKind(context.Background(), "s1", kind)
		if err != nil {
			t.Fatalf("%q: %v", kind, err)
		}
		fi, err := os.Stat(b.Path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.ModTime().Before(before) {
			t.Errorf("%q: mtime = %v, want the time it was written", kind, fi.ModTime())
		}
	}
}

// The label works because of how the scripts pick; if a script stops picking
// the newest *.tar.gz by mtime, the label may stop keeping snapshots out of
// R2, and this says so. Both scripts, both of their loops (a server's
// directory and a set-aside one).
func TestTheOffsiteScriptsPickTheNewestArchiveByMtime(t *testing.T) {
	for script, picks := range map[string][]string{
		"../../deploy/backup-offsite.sh":       {`latest=$(ls -1t "$sdir"*.tar.gz 2>/dev/null | head -1)`, `olatest=$(ls -1t "$odir"*.tar.gz 2>/dev/null | head -1)`},
		"../../deploy/backup-offsite-agent.sh": {`latest=$(ls -1t "$sdir"*.tar.gz 2>/dev/null | head -1)`, `olatest=$(ls -1t "$odir"*.tar.gz 2>/dev/null | head -1)`},
	} {
		body, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		for _, pick := range picks {
			if !strings.Contains(string(body), pick) {
				t.Errorf("%s no longer picks with %s — check that backup.SnapshotMtime still keeps safety snapshots out of R2 (ADR-0102 §6)", script, pick)
			}
		}
	}
}

// A restore re-dates the archive it restored: the mirror then takes the world
// the server now runs, not the newest backup of the world the restore replaced
// (ADR-0102 §6, R-N4 B6 review, M2). The row keeps its time.
func TestRestoreRedatesTheRestoredArchiveForTheOffsiteMirror(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := platformDataRoot(t, "s1"), t.TempDir()
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)
	older, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	newer, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	// The newer one is the newest file; the restore takes the older one back.
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(older.Path, past, past); err != nil {
		t.Fatal(err)
	}
	if got := newestByMtime(t, filepath.Join(backupRoot, "s1")); got != newer.Path {
		t.Fatalf("setup: newest = %s, want %s", got, newer.Path)
	}
	if err := m.Restore(ctx, "s1", older.ID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := newestByMtime(t, filepath.Join(backupRoot, "s1")); got != older.Path {
		t.Fatalf("after the restore the newest archive is %s, want the restored %s", got, older.Path)
	}
	if !ms.rows[older.ID].CreatedAt.Equal(older.CreatedAt) {
		t.Fatal("the restore changed the restored backup's row")
	}
}
