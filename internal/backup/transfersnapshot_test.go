package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// newControlNodeShapedManager builds a Manager over a real filesystem whose
// metadata store is EMPTY and stays empty — the control node's real shape.
// There, the BackupStore is central Postgres: an id that was never inserted
// has no row and no filesystem-scan fallback to rescue it (unlike
// clustersvc.agentBackupStore on an agent node, whose GetBackup falls back to
// scanning backupRoot and therefore resolves an untracked id just fine — the
// asymmetry that made this bug invisible on agents and fatal on the control
// node).
func newControlNodeShapedManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "world", "level.dat"), []byte("live-world-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	return New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 5), backupRoot
}

// TestOpenFileReadsATransferSnapshotWithNoStoreRow is the regression test for
// the 2026-07-30 production failure of the very first node move
// (MigrateServer a11 na-1 -> na-2, HTTP 500, "download: backup not found").
//
// The node-move pipeline creates its throwaway transfer snapshot with
// CreateFile — deliberately store-free, so the snapshot never shows up in the
// customer's backup list and can never be pruned in place of a real backup.
// The download leg, however, went through Open, which resolves the archive
// through store.GetBackup FIRST. A transfer snapshot has no row by
// construction, so on the control node (central Postgres, no fs-scan
// fallback) Open returns ErrNotFound before it ever touches the disk, and
// every migration whose SOURCE is the control node dies at the first stream.
//
// OpenFile is CreateFile/DeleteFile's read-side counterpart: it goes straight
// to the canonical <backupRoot>/<serverID>/<backupID>.tar.gz path with no
// store round-trip at all. This test asserts both halves of the asymmetry —
// OpenFile returns the bytes, Open (correctly, for a store-tracked archive)
// does not — so a future edit that routes the transfer snapshot's download
// back through the store-dependent read fails here instead of in production.
func TestOpenFileReadsATransferSnapshotWithNoStoreRow(t *testing.T) {
	m, backupRoot := newControlNodeShapedManager(t)
	ctx := context.Background()

	// The exact call the move pipeline makes to produce the snapshot.
	b, err := m.CreateFile(ctx, "s1")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupRoot, "s1", b.ID+".tar.gz")); err != nil {
		t.Fatalf("archive must exist at the canonical path: %v", err)
	}

	rc, size, err := m.OpenFile(ctx, "s1", b.ID)
	if err != nil {
		t.Fatalf("OpenFile on a store-less transfer snapshot: %v — this is the production failure (MigrateServer a11: \"download: backup not found\")", err)
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(rc); err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if buf.Len() == 0 || int64(buf.Len()) != size {
		t.Fatalf("archive bytes = %d, reported size = %d — want equal and non-zero", buf.Len(), size)
	}

	// The other half of the asymmetry, pinned: the store-dependent read that
	// the pipeline used to call is a guaranteed failure for this same id.
	if _, _, err := m.Open(ctx, "s1", b.ID); err == nil {
		t.Fatal("Open must still fail for a store-less snapshot — if it starts succeeding, the store-free OpenFile leg above is no longer proving anything")
	}
}

// TestOpenFileRejectsUnsafePathComponents mirrors DeleteFile's guard
// (TestDeleteFileRejectsUnsafePathComponents): OpenFile builds a filesystem
// path straight from its arguments with no store round-trip to validate them
// first, and on the remote leg those ids arrive off a node-to-node RPC.
func TestOpenFileRejectsUnsafePathComponents(t *testing.T) {
	m, _ := newControlNodeShapedManager(t)
	for _, tc := range []struct{ serverID, backupID string }{
		{"../etc", "bk1"},
		{"s1", "../../etc/passwd"},
		{"", "bk1"},
		{"s1", ""},
	} {
		if _, _, err := m.OpenFile(context.Background(), tc.serverID, tc.backupID); !errors.Is(err, ErrInvalidID) {
			t.Fatalf("OpenFile(%q, %q): got %v, want ErrInvalidID", tc.serverID, tc.backupID, err)
		}
	}
}

// TestOpenFileMissingArchiveIsErrNotFound keeps the "no archive here" answer
// on the same error as the store-backed read, so callers (and the move
// pipeline's own error text) do not have to special-case a bare *PathError.
func TestOpenFileMissingArchiveIsErrNotFound(t *testing.T) {
	m, _ := newControlNodeShapedManager(t)
	if _, _, err := m.OpenFile(context.Background(), "s1", "never-existed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OpenFile on an absent archive: got %v, want ErrNotFound", err)
	}
}
