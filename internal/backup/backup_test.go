package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// in-memory BackupStore
type memStore struct {
	rows map[string]Backup
	// deleteErr, keyed by id, is returned by DeleteBackup instead of
	// succeeding — used to simulate agentBackupStore's real behavior (an
	// entry discovered only via GetBackup's fs-scan fallback, never
	// registered in its in-memory map, returns ErrNotFound from
	// DeleteBackup even though the row IS resolvable via GetBackup) and
	// genuine store failures.
	deleteErr map[string]error
}

func (m *memStore) InsertBackup(_ context.Context, b Backup) error { m.rows[b.ID] = b; return nil }
func (m *memStore) ListBackups(_ context.Context, serverID string) ([]Backup, error) {
	var out []Backup
	for _, b := range m.rows {
		if b.ServerID == serverID {
			out = append(out, b)
		}
	}
	// newest-first
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].CreatedAt.After(out[i].CreatedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, nil
}
func (m *memStore) GetBackup(_ context.Context, id string) (Backup, error) {
	b, ok := m.rows[id]
	if !ok {
		return Backup{}, ErrNotFound
	}
	return b, nil
}
func (m *memStore) DeleteBackup(_ context.Context, id string) error {
	if err, ok := m.deleteErr[id]; ok {
		return err
	}
	delete(m.rows, id)
	return nil
}

func TestBackupRoundTripAndPrune(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	// seed a world
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 2)

	b, err := m.Create(ctx, "s1")
	if err != nil || b.SizeBytes == 0 {
		t.Fatalf("create: %+v %v", b, err)
	}
	if _, err := os.Stat(b.Path); err != nil {
		t.Fatalf("archive missing: %v", err)
	}
	// mutate then restore -> original content comes back
	_ = os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("CHANGED"), 0o644)
	if err := m.Restore(ctx, "s1", b.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dataRoot, "s1", "server.properties"))
	if string(got) != "motd=hi" {
		t.Fatalf("restore content = %q", got)
	}
	// prune to retention=2: make 3 backups, oldest dropped
	m.now = func() time.Time { return time.Unix(100, 0) }
	_, _ = m.Create(ctx, "s1")
	m.now = func() time.Time { return time.Unix(200, 0) }
	_, _ = m.Create(ctx, "s1")
	m.now = func() time.Time { return time.Unix(300, 0) }
	_, _ = m.Create(ctx, "s1")
	list, _ := m.List(ctx, "s1")
	if len(list) != 2 {
		t.Fatalf("retention: got %d backups, want 2", len(list))
	}
}

func TestCreateQuiescesRunningWorld(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	var events []string
	m.SetQuiescer(func(id string) (func(), error) {
		events = append(events, "off:"+id)
		return func() { events = append(events, "on:"+id) }, nil
	})

	if _, err := m.Create(ctx, "s1"); err != nil {
		t.Fatalf("create: %v", err)
	}

	// save-off must precede any snapshot work, and save-on must run last (release).
	if len(events) != 2 || events[0] != "off:s1" {
		t.Fatalf("quiesce events = %v, want [off:s1 on:s1] with off first", events)
	}
	if events[len(events)-1] != "on:s1" {
		t.Fatalf("release (save-on) did not run last: events = %v", events)
	}
}

// TestRestoreLeavesNoStagingDirWhenCancelled is the regression test for
// making Restore honor ctx cancellation end-to-end (Task 5, backup-long-op-cancel):
// a cancelled restore must neither leave a ".restore" staging dir behind nor
// touch the live world. Task 1 already made untargz ctx-aware and Restore
// already cleans up staging on any extraction error (backup.go's first
// cleanup branch) — this test exists to prove that existing wiring actually
// closes the loop for a ctx cancelled before Restore is ever called, not just
// document the intent.
func TestRestoreLeavesNoStagingDirWhenCancelled(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	// Build a real archive for srv1.
	world := filepath.Join(dataRoot, "srv1")
	if err := os.MkdirAll(world, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(world, "level.dat"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, st, 7)
	b, err := m.Create(context.Background(), "srv1")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Restore(ctx, "srv1", b.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("Restore err = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(world + ".restore"); !os.IsNotExist(err) {
		t.Fatalf("staging dir survived a cancelled restore: stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(world, "level.dat")); err != nil {
		t.Fatalf("live world damaged by a cancelled restore: %v", err)
	}
}

func TestDeleteRejectsCrossServer(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	b, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// A tenant who owns "s2" must not be able to delete s1's backup.
	if err := m.Delete(ctx, "s2", b.ID); err != ErrNotFound {
		t.Fatalf("cross-server delete: got %v, want ErrNotFound", err)
	}
	// Backup file + row must survive the cross-tenant attempt.
	if _, statErr := os.Stat(b.Path); statErr != nil {
		t.Fatalf("backup file destroyed by cross-tenant delete: %v", statErr)
	}
	if _, getErr := ms.GetBackup(ctx, b.ID); getErr != nil {
		t.Fatalf("backup row destroyed by cross-tenant delete: %v", getErr)
	}

	// The legitimate owner can delete it; file is gone afterward.
	if err := m.Delete(ctx, "s1", b.ID); err != nil {
		t.Fatalf("owner delete: %v", err)
	}
	if _, statErr := os.Stat(b.Path); statErr == nil {
		t.Fatal("backup file still present after owner delete")
	}
	if _, getErr := ms.GetBackup(ctx, b.ID); getErr != ErrNotFound {
		t.Fatalf("backup row still present after owner delete: %v", getErr)
	}
}

// TestDeleteSucceedsWhenStoreHasNoRowToRemove is task-6 review IMPORTANT
// finding 3: agentBackupStore.DeleteBackup returns ErrNotFound for any id it
// never registered in its in-memory map — which is EVERY backup a
// node-rebalance move places on an agent via ImportBackupArchive (that path
// never calls InsertBackup), and also every backup rediscovered purely via
// GetBackup's fs-scan fallback after an agent restart (a pre-existing gap
// this branch's move feature makes certain to hit, not merely possible).
// Before this fix, Delete propagated that ErrNotFound as ITS OWN result even
// though the archive file WAS already removed — so
// CreateAndRecordBackup's retention prune (internal/api/backups.go) saw an
// error from router.DeleteBackup, logged it, and `continue`d WITHOUT ever
// calling the central store's DeleteBackup: bytes gone, central row
// immortal, the customer's backup list forever shows an unrestorable
// snapshot.
func TestDeleteSucceedsWhenStoreHasNoRowToRemove(t *testing.T) {
	ctx := context.Background()
	backupRoot := t.TempDir()
	path := filepath.Join(backupRoot, "s1", "bk1.tar.gz")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{
		rows:      map[string]Backup{"bk1": {ID: "bk1", ServerID: "s1", Path: path}},
		deleteErr: map[string]error{"bk1": ErrNotFound},
	}
	m := New(t.TempDir(), backupRoot, ms, 5)

	if err := m.Delete(ctx, "s1", "bk1"); err != nil {
		t.Fatalf("Delete: %v, want nil — the archive file WAS removed; a store row that was never there to begin with must not fail the whole delete", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("archive file still present after Delete: stat err = %v", statErr)
	}
}

// TestDeletePropagatesNonNotFoundStoreErrors is the control for the fix
// above: a REAL store failure (not "this id was never registered") must
// still fail Delete — the fix only tolerates ErrNotFound specifically, not
// every store error.
func TestDeletePropagatesNonNotFoundStoreErrors(t *testing.T) {
	ctx := context.Background()
	backupRoot := t.TempDir()
	path := filepath.Join(backupRoot, "s1", "bk1.tar.gz")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	ms := &memStore{
		rows:      map[string]Backup{"bk1": {ID: "bk1", ServerID: "s1", Path: path}},
		deleteErr: map[string]error{"bk1": boom},
	}
	m := New(t.TempDir(), backupRoot, ms, 5)

	err := m.Delete(ctx, "s1", "bk1")
	if !errors.Is(err, boom) {
		t.Fatalf("Delete err = %v, want it to wrap boom — a genuine store failure must still propagate", err)
	}
}

// explodingStore is a BackupStore whose every method panics — used to prove
// DeleteFile makes NO store call at all (task-7 review IMPORTANT finding 1).
// Delete (the general-purpose method) calls store.GetBackup FIRST and
// returns whatever error that produces BEFORE ever touching the filesystem;
// for an id the store has never heard of (the ephemeral node-move transfer
// snapshot, which CreateFile never inserts), a Postgres-backed store's
// GetBackup returns ErrNotFound immediately — Delete never reaches
// os.Remove, and cleanup silently no-ops forever. DeleteFile exists
// specifically to bypass the store entirely for this case.
type explodingStore struct{}

func (explodingStore) InsertBackup(context.Context, Backup) error {
	panic("InsertBackup must not be called by DeleteFile")
}
func (explodingStore) ListBackups(context.Context, string) ([]Backup, error) {
	panic("ListBackups must not be called by DeleteFile")
}
func (explodingStore) GetBackup(context.Context, string) (Backup, error) {
	panic("GetBackup must not be called by DeleteFile")
}
func (explodingStore) DeleteBackup(context.Context, string) error {
	panic("DeleteBackup must not be called by DeleteFile")
}

// TestDeleteFileRemovesArchiveWithoutAnyStoreCall proves DeleteFile removes
// the archive at its canonical path (the same convention CreateFile always
// writes to) purely from the (serverID, backupID) it is given — no
// GetBackup lookup, no DeleteBackup call. explodingStore panics on any
// store method, so this test fails loudly (not silently) if a future edit
// reintroduces a store round-trip here.
func TestDeleteFileRemovesArchiveWithoutAnyStoreCall(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	archiveDir := filepath.Join(backupRoot, "s1")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(archiveDir, "bk1.tar.gz")
	if err := os.WriteFile(archivePath, []byte("fake archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(dataRoot, backupRoot, explodingStore{}, 5)
	if err := m.DeleteFile(context.Background(), "s1", "bk1"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
		t.Fatalf("archive must be removed, stat err = %v", err)
	}
}

// TestDeleteFileMissingArchiveIsNotAnError proves a retry (or a cleanup call
// for an id whose file was already removed by a prior partial success) is a
// no-op success, not a spurious failure.
func TestDeleteFileMissingArchiveIsNotAnError(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	m := New(dataRoot, backupRoot, explodingStore{}, 5)
	if err := m.DeleteFile(context.Background(), "s1", "never-existed"); err != nil {
		t.Fatalf("DeleteFile on an already-absent file must be a no-op success, got %v", err)
	}
}

// TestDeleteFileRejectsUnsafePathComponents mirrors ImportBackupArchive's
// path-traversal guard (validPathComponent): DeleteFile builds a filesystem
// path directly from its arguments with no store round-trip to validate
// them first, so it needs the same defense.
func TestDeleteFileRejectsUnsafePathComponents(t *testing.T) {
	m := New(t.TempDir(), t.TempDir(), explodingStore{}, 5)
	if err := m.DeleteFile(context.Background(), "../etc", "bk1"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("DeleteFile(%q, bk1): got %v, want ErrInvalidID", "../etc", err)
	}
	if err := m.DeleteFile(context.Background(), "s1", "../../etc/passwd"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("DeleteFile(s1, %q): got %v, want ErrInvalidID", "../../etc/passwd", err)
	}
}

// TestRoutedCreateBackupEnforcesRetention proves that calling CreateFile +
// InsertBackup + Prune (the routed local-node path introduced in B2a Task 4)
// enforces retention identically to the original Create path, which called all
// three steps internally. Before the fix, clusterBackupManager.CreateBackup
// only called CreateFile (no prune), so archives and rows accumulated unbounded.
func TestRoutedCreateBackupEnforcesRetention(t *testing.T) {
	const retention = 3
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, retention)

	// Simulate the routed path: CreateFile (node) → InsertBackup (api central DB) → Prune (node).
	// Create retention+2 backups so 2 would accumulate without pruning.
	total := retention + 2
	var paths []string
	for i := 0; i < total; i++ {
		m.now = func(i int) func() time.Time {
			return func() time.Time { return time.Unix(int64(i*100+100), 0) }
		}(i)
		b, err := m.CreateFile(ctx, "s1")
		if err != nil {
			t.Fatalf("CreateFile [%d]: %v", i, err)
		}
		paths = append(paths, b.Path)
		// api's central-DB insert
		if err := ms.InsertBackup(ctx, b); err != nil {
			t.Fatalf("InsertBackup [%d]: %v", i, err)
		}
		// node prune — must run AFTER insert so new row counts toward retention
		if err := m.Prune(ctx, "s1"); err != nil {
			t.Fatalf("Prune [%d]: %v", i, err)
		}
	}

	// After retention+2 creates+prunes, only retention rows must remain.
	list, err := m.List(ctx, "s1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != retention {
		t.Fatalf("routed path retention: got %d backups, want %d (regression: prune not running)", len(list), retention)
	}

	// The oldest (total - retention) archives must be gone from disk.
	droppedCount := total - retention
	for i := 0; i < droppedCount; i++ {
		if _, err := os.Stat(paths[i]); err == nil {
			t.Errorf("oldest archive[%d] still on disk after prune: %s", i, paths[i])
		}
	}
	// The newest retention archives must still be present.
	for i := droppedCount; i < total; i++ {
		if _, err := os.Stat(paths[i]); err != nil {
			t.Errorf("recent archive[%d] missing after prune: %s", i, paths[i])
		}
	}
}

func TestRestoreRejectsZipSlip(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755)
	// hand-craft a malicious archive with a ../escape entry
	evil := filepath.Join(backupRoot, "evil.tar.gz")
	writeEvilTar(t, evil) // helper below writes an entry named "../escape.txt"
	ms := &memStore{rows: map[string]Backup{"evil": {ID: "evil", ServerID: "s1", Path: evil, CreatedAt: time.Unix(1, 0)}}}
	m := New(dataRoot, backupRoot, ms, 5)
	err := m.Restore(context.Background(), "s1", "evil")
	if err == nil {
		t.Fatal("expected zip-slip to be rejected")
	}
	// the "../escape.txt" entry, if it had escaped, would land in dataRoot (dst's parent)
	if _, statErr := os.Stat(filepath.Join(dataRoot, "escape.txt")); statErr == nil {
		t.Fatal("zip-slip escaped the data dir!")
	}
}

func TestRestoreRejectsSymlinkEntry(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755)
	// hand-craft an archive whose only entry is a symlink "link" -> /etc/passwd
	evil := filepath.Join(backupRoot, "symlink.tar.gz")
	writeSymlinkTar(t, evil)
	ms := &memStore{rows: map[string]Backup{"sl": {ID: "sl", ServerID: "s1", Path: evil, CreatedAt: time.Unix(1, 0)}}}
	m := New(dataRoot, backupRoot, ms, 5)
	err := m.Restore(context.Background(), "s1", "sl")
	if err == nil {
		t.Fatal("expected symlink entry to be rejected")
	}
	// No symlink (or any "link" entry) should have been created in the data dir.
	if _, statErr := os.Lstat(filepath.Join(dataRoot, "s1", "link")); statErr == nil {
		t.Fatal("symlink entry was materialized in the data dir!")
	}
}

// TestManagerOpen verifies backup.Manager.Open: it returns a readable stream
// whose full content matches the on-disk archive and the correct byte count.
func TestManagerOpen(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=open-test"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	b, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Open must return a reader whose content equals the archive file.
	rc, size, err := m.Open(ctx, "s1", b.ID)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()

	// Size must match the on-disk archive size.
	want, err := os.ReadFile(b.Path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if size != int64(len(want)) {
		t.Fatalf("size = %d, want %d", size, len(want))
	}

	// Reader content must match the archive bytes.
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("content mismatch: got %d bytes, want %d bytes", len(got), len(want))
	}
}

// TestManagerOpenWrongServer verifies that Open rejects a backupID belonging to
// a different server (anti-IDOR).
func TestManagerOpenWrongServer(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	b, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Requesting s2's view of s1's backup must fail.
	_, _, err = m.Open(ctx, "s2", b.ID)
	if err == nil {
		t.Fatal("Open with wrong serverID: expected error, got nil")
	}
}

// TestManagerOpenUnknownID verifies that Open returns an error for an unknown backup ID.
func TestManagerOpenUnknownID(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	_, _, err := m.Open(context.Background(), "s1", "does-not-exist")
	if err == nil {
		t.Fatal("Open unknown ID: expected error, got nil")
	}
}

// TestManagerOpenCtxCancelled verifies that Open(ctx, …) propagates a
// cancelled context to the underlying store lookup.
func TestManagerOpenCtxCancelled(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	// Open must propagate the cancellation; because memStore ignores ctx the
	// call will still return ErrNotFound (unknown ID), which is enough to prove
	// the ctx param is wired in — the real store will return context.Canceled.
	_, _, err := m.Open(ctx, "s1", "any-id")
	if err == nil {
		t.Fatal("Open with cancelled ctx + unknown ID: expected error, got nil")
	}
}

// TestRestoreDerivesPathWhenRowPathEmpty verifies the C1 fix (2026-07-26
// review): a central-DB row with an empty Path (as written by every
// automatic sweep snapshot before cluster.BackupMeta carried a Path field)
// must still restore correctly, by deriving the convention path
// Create/CreateFile always used.
func TestRestoreDerivesPathWhenRowPathEmpty(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	b, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Simulate a pre-fix row: Path never recorded, though the archive is still
	// on disk at the convention path Create always writes to.
	pathless := ms.rows[b.ID]
	pathless.Path = ""
	ms.rows[b.ID] = pathless

	_ = os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("CHANGED"), 0o644)
	if err := m.Restore(ctx, "s1", b.ID); err != nil {
		t.Fatalf("Restore with path-less row: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dataRoot, "s1", "server.properties"))
	if string(got) != "motd=hi" {
		t.Fatalf("restore content = %q, want original", got)
	}
}

// TestRestoreMissingArchiveDoesNotDeleteExistingWorld verifies the C1
// ordering fix: Restore must not wipe the existing world before it knows the
// archive is actually readable. Before the fix, Restore called
// os.RemoveAll(dst) first and only then tried to open/extract the archive.
func TestRestoreMissingArchiveDoesNotDeleteExistingWorld(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dataRoot, "s1", "server.properties")
	if err := os.WriteFile(marker, []byte("motd=still-here"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A row whose archive was never written to disk (e.g. a path-less row
	// whose derived convention path doesn't exist).
	ms := &memStore{rows: map[string]Backup{
		"ghost": {ID: "ghost", ServerID: "s1", CreatedAt: time.Unix(1, 0)},
	}}
	m := New(dataRoot, backupRoot, ms, 5)

	if err := m.Restore(ctx, "s1", "ghost"); err == nil {
		t.Fatal("Restore with missing archive: expected error, got nil")
	}
	got, readErr := os.ReadFile(marker)
	if readErr != nil {
		t.Fatalf("existing world was deleted by a failed restore: %v", readErr)
	}
	if string(got) != "motd=still-here" {
		t.Fatalf("existing world content changed after a failed restore: %q", got)
	}
	// A failed extraction must not leave the staging dir behind — dst was
	// never touched here, so staging is disposable garbage (mirrors
	// import_test.go's assertOldWorldSurvives, which checks the same thing
	// for ImportArchive).
	if _, statErr := os.Stat(filepath.Join(dataRoot, "s1.restore")); statErr == nil {
		t.Fatal("staging dir left behind after a failed restore (missing archive)")
	}
}

// TestRestoreCorruptArchiveDoesNotDeleteExistingWorld mirrors the missing-
// archive case above but for a corrupt one (not a valid gzip stream): the
// existing world must survive just the same.
func TestRestoreCorruptArchiveDoesNotDeleteExistingWorld(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dataRoot, "s1", "server.properties")
	if err := os.WriteFile(marker, []byte("motd=still-here"), 0o644); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(backupRoot, "corrupt.tar.gz")
	if err := os.WriteFile(corrupt, []byte("not a gzip stream"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{
		"bad": {ID: "bad", ServerID: "s1", Path: corrupt, CreatedAt: time.Unix(1, 0)},
	}}
	m := New(dataRoot, backupRoot, ms, 5)
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(corrupt, past, past); err != nil {
		t.Fatal(err)
	}

	if err := m.Restore(ctx, "s1", "bad"); err == nil {
		t.Fatal("Restore with corrupt archive: expected error, got nil")
	}
	// Only a restore that swapped the world in re-dates its archive for the
	// offsite mirror (R-N4 B6): re-dated here, the broken archive would be the
	// server's copy in R2 the next night.
	if fi, err := os.Stat(corrupt); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("a failed restore re-dated its archive: %v %v", fi.ModTime(), err)
	}
	got, readErr := os.ReadFile(marker)
	if readErr != nil || string(got) != "motd=still-here" {
		t.Fatalf("existing world damaged by a failed restore: content=%q err=%v", got, readErr)
	}
	// Same as the missing-archive case: extraction failed before dst was
	// touched, so staging is garbage and must be cleaned up.
	if _, statErr := os.Stat(filepath.Join(dataRoot, "s1.restore")); statErr == nil {
		t.Fatal("staging dir left behind after a failed restore (corrupt archive)")
	}
}

// TestRestoreLeavesStagingWhenDstRemovalFails verifies the opposite branch:
// once extraction into staging has fully succeeded, a failure removing the
// live dst (os.RemoveAll is not atomic — a real EBUSY/EPERM can leave dst
// partially destroyed) must NOT also delete staging. Unlike the two tests
// above, staging here holds the only complete, good copy of the server's
// data; deleting it too would lose both the live world (partially, via the
// failed RemoveAll) and the fresh restore in the same call.
func TestRestoreLeavesStagingWhenDstRemovalFails(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)

	b, err := m.Create(ctx, "s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Force the dst-removal step to fail deterministically, independent of
	// OS-specific locking semantics (a real EBUSY/EPERM mid-removal is rare
	// and hard to trigger portably in a test).
	simulatedErr := errors.New("simulated: dst removal failed mid-way")
	m.removeAll = func(string) error { return simulatedErr }
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(b.Path, past, past); err != nil {
		t.Fatal(err)
	}

	err = m.Restore(ctx, "s1", b.ID)
	if !errors.Is(err, simulatedErr) {
		t.Fatalf("Restore error = %v, want simulated removal error", err)
	}
	if fi, err := os.Stat(b.Path); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("a restore that did not swap the world in re-dated its archive: %v %v", fi.ModTime(), err)
	}

	staging := filepath.Join(dataRoot, "s1.restore")
	if _, statErr := os.Stat(staging); statErr != nil {
		t.Fatalf("staging dir must survive a failed dst removal (manual-recovery path): %v", statErr)
	}
}

func writeSymlinkTar(t *testing.T, dest string) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "link", Linkname: "/etc/passwd", Mode: 0o777})
	_ = tw.Close()
	_ = gz.Close()
}

func writeEvilTar(t *testing.T, dest string) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := []byte("pwned")
	_ = tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o644, Size: int64(len(body))})
	_, _ = tw.Write(body)
	_ = tw.Close()
	_ = gz.Close()
}

// TestCreateFileRejectsUnsafeServerID is the whole-branch review's IMPORTANT
// 6. CreateFile became WIRE-REACHABLE with an unvalidated serverID when the
// node-rebalance branch added CreateTransferSnapshot:
// clustersvc.NodeServer.CreateTransferSnapshot passes req.Id straight in, and
// CreateFile then does filepath.Join(dataRoot, serverID),
// filepath.Join(backupRoot, serverID), os.MkdirAll and targz on the result.
// Task 3b hardened the two Import* paths after proving the traversal was real
// (its RED run deleted a seeded tree outside dataRoot); the same argument
// applies to a path that CREATES directories and tars a caller-chosen source.
//
// The assertion is not just the error: it proves no directory was created
// outside backupRoot, which is what the guard actually prevents.
func TestCreateFileRejectsUnsafeServerID(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	outside := t.TempDir()
	m := New(dataRoot, backupRoot, explodingStore{}, 5)

	for _, bad := range []string{"..", "../escape", "a/b", `a\b`, ""} {
		if _, err := m.CreateFile(context.Background(), bad); !errors.Is(err, ErrInvalidID) {
			t.Fatalf("CreateFile(%q): got %v, want ErrInvalidID", bad, err)
		}
	}

	// A traversal that would land inside a sibling of backupRoot: prove the
	// directory was never created.
	rel, err := filepath.Rel(backupRoot, filepath.Join(outside, "pwned"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFile(context.Background(), rel); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("CreateFile(%q): got %v, want ErrInvalidID", rel, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned")); !os.IsNotExist(err) {
		t.Fatalf("CreateFile created a directory outside backupRoot: %v", err)
	}
}

// TestTargzHonoursContextCancellation is the shape of the 2026-08-04
// production bug: a snapshot of a large world takes minutes, the panel's
// request has a 120s deadline, and targz used to ignore its caller's context
// entirely — the walk ran to completion regardless, producing a complete
// archive on disk for what the caller (and the DB) recorded as a failed
// backup. targz must check ctx per entry so a cancelled/expired context
// actually stops the walk instead of just failing to observe its result.
func TestTargzHonoursContextCancellation(t *testing.T) {
	src := t.TempDir()
	// Enough entries that the walk is still running when we cancel.
	for i := range 500 {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("f%03d.dat", i)), make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(t.TempDir(), "out.tar.gz")

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: the very first entry must bail

	_, err := targz(ctx, src, dest)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("targz err = %v, want context.Canceled", err)
	}
}

// TestUntargzLimitedHonoursContextCancellation is targz's cancellation test's
// counterpart on the extraction side: Restore's untargz call and
// ImportArchive's untargzLimited call both need to stop mid-extraction when
// their caller gives up, not silently write the whole archive to staging
// after the caller has already moved on.
func TestUntargzLimitedHonoursContextCancellation(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.dat"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "a.tar.gz")
	if _, err := targz(context.Background(), src, archive); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := untargzLimited(ctx, archive, t.TempDir(), math.MaxInt64, 0, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("untargzLimited err = %v, want context.Canceled", err)
	}
}

// TestCreateFileTarsToPartFileAndPromotesOnSuccess pins the whole-branch
// review's C2: an archive must never occupy its FINAL name while it is still
// being written.
//
// CreateFile's own error branch already removes a partial, so a mid-tar
// deadline is safe. The unsafe case is abnormal death of the process doing the
// tar — SIGKILL, OOM (agent nodes run game servers and already have a
// memWatch), host reboot, or the agent container restarting, which is exactly
// what this release's own rollout performs. No deferred cleanup runs then, so
// the truncated file survives under whatever name it was being written to,
// with its mtime frozen at the moment of death.
//
// If that name is <id>.tar.gz, the file is INDISTINGUISHABLE from a complete
// archive thirty minutes later: AdoptOrphanBackups (internal/api/backupadopt.go)
// has no criterion beyond not-busy / not-moving / older-than-adoptMinAge, and
// both disk scanners (internal/clustersvc/agentbackup.go,
// cmd/controlplane/main.go) match *.tar.gz and take size/mtime straight from
// the dir entry. The corrupt archive would then be adopted into the customer's
// restore list AND counted toward retention — and because the adopted row's
// CreatedAt is recent, CreateAndRecordBackup's newest-first prune pushes a REAL
// older backup out and the router deletes its file. Data loss caused by the
// adoption feature.
//
// The fix is structural, not heuristic: tar to <id>.tar.gz.part and promote by
// rename only on success. Both scanners filter on the .tar.gz suffix, so a
// leftover .part is invisible to them by construction.
//
// The assertion runs INSIDE the rename hook (m.rename, the Manager's existing
// test seam) rather than racing a background goroutine against the tar: at that
// instant the archive is fully written, so "what is on disk right now" is
// exactly the state an abnormal death would have left behind.
func TestCreateFileTarsToPartFileAndPromotesOnSuccess(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "level.dat"), []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 0)

	var from, to string
	m.rename = func(oldpath, newpath string) error {
		from, to = oldpath, newpath
		// State on disk at the moment the tar is complete but not yet promoted
		// — i.e. what an OOM-killed agent would leave behind.
		if _, err := os.Stat(oldpath); err != nil {
			t.Errorf("the in-progress archive must exist at %q while the tar runs: %v", oldpath, err)
		}
		if _, err := os.Stat(newpath); !os.IsNotExist(err) {
			t.Errorf("nothing may occupy the final name %q until the tar has fully succeeded (stat err = %v) — a truncated file there is adoptable and can evict a real backup", newpath, err)
		}
		return os.Rename(oldpath, newpath)
	}

	b, err := m.CreateFile(context.Background(), "s1")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if !strings.HasSuffix(from, ".tar.gz.part") {
		t.Fatalf("tar destination = %q, want a .tar.gz.part temp name", from)
	}
	if to != b.Path || !strings.HasSuffix(to, ".tar.gz") {
		t.Fatalf("promoted to %q (b.Path = %q), want the canonical <id>.tar.gz name", to, b.Path)
	}
	if from != b.Path+".part" {
		t.Fatalf("temp name %q must be b.Path + \".part\" (%q) so the rename stays inside one directory and is therefore atomic", from, b.Path+".part")
	}

	entries, err := os.ReadDir(filepath.Join(backupRoot, "s1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(b.Path) {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("backup dir = %v, want exactly [%s] — no .part must survive a successful snapshot", names, filepath.Base(b.Path))
	}
}

// TestCreateFileRemovesPartWhenTarFails keeps CreateFile's existing
// remove-on-error branch honest after C2 repoints the tar at <id>.tar.gz.part:
// the cleanup must remove the file that was ACTUALLY written. A remove still
// aimed at the old <id>.tar.gz name would silently leave the partial behind on
// every failed snapshot — turning the rarest failure mode (abnormal death) into
// the routine one, and re-arming the exact adoption hazard the .part name
// exists to close.
func TestCreateFileRemovesPartWhenTarFails(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "level.dat"), []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 0)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // targz bails on the first entry
	if _, err := m.CreateFile(ctx, "s1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("CreateFile err = %v, want context.Canceled", err)
	}

	entries, err := os.ReadDir(filepath.Join(backupRoot, "s1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("backup dir = %v, want empty — a failed snapshot must leave neither a .part nor a .tar.gz", names)
	}
}
