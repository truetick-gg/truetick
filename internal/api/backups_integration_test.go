package api

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/store"
)

// memBackupStore is a minimal in-memory backup.BackupStore used by
// TestSweepCreatesBackupForLocalAndRemoteServers below for BOTH roles: the
// local backup.Manager's own store, and the central-DB store that
// CreateAndRecordBackup writes to. This mirrors production wiring
// (cmd/controlplane/main.go wires the local Manager and api.Service's
// backupStore off the very same *store.Store), so a real Restore/Open/Delete
// on the local leg would see exactly what CreateAndRecordBackup wrote.
type memBackupStore struct {
	rows  map[string]backup.Backup
	order map[string][]string // serverID -> backupIDs, newest-first
}

func newMemBackupStore() *memBackupStore {
	return &memBackupStore{rows: map[string]backup.Backup{}, order: map[string][]string{}}
}

func (s *memBackupStore) InsertBackup(_ context.Context, b backup.Backup) error {
	s.rows[b.ID] = b
	s.order[b.ServerID] = append([]string{b.ID}, s.order[b.ServerID]...)
	return nil
}

func (s *memBackupStore) ListBackups(_ context.Context, serverID string) ([]backup.Backup, error) {
	var out []backup.Backup
	for _, id := range s.order[serverID] {
		out = append(out, s.rows[id])
	}
	return out, nil
}

func (s *memBackupStore) GetBackup(_ context.Context, id string) (backup.Backup, error) {
	b, ok := s.rows[id]
	if !ok {
		return backup.Backup{}, backup.ErrNotFound
	}
	return b, nil
}

func (s *memBackupStore) DeleteBackup(_ context.Context, id string) error {
	delete(s.rows, id)
	return nil
}

func (s *memBackupStore) SetBackupPinned(_ context.Context, serverID, id string, at *time.Time) error {
	b, ok := s.rows[id]
	if !ok || b.ServerID != serverID {
		return backup.ErrNotFound
	}
	b.PinnedAt = at
	s.rows[id] = b
	return nil
}

// testLocalBackupAdapter adapts a real *backup.Manager to
// cluster.LocalBackupManager, mirroring cmd/controlplane's
// clusterBackupManager (which lives in package main and is unreachable from
// internal/api) closely enough to exercise the same seam the production
// local-node path uses.
//
// backupRoot mirrors clusterBackupManager's own backupRoot field (2026-08-05
// review finding 2): ListBackups' filesystem-scan fallback below needs it.
type testLocalBackupAdapter struct {
	mgr        *backup.Manager
	backupRoot string
}

func (a testLocalBackupAdapter) CreateBackup(ctx context.Context, serverID, kind string) (cluster.BackupMeta, error) {
	b, err := a.mgr.CreateFileOfKind(ctx, serverID, kind)
	if err != nil {
		return cluster.BackupMeta{}, err
	}
	return cluster.BackupMeta{ID: b.ID, ServerID: b.ServerID, CreatedAtUnix: b.CreatedAt.Unix(), SizeBytes: b.SizeBytes, Path: b.Path}, nil
}

// ListBackups mirrors clusterBackupManager.ListBackups' filesystem-scan
// fallback (cmd/controlplane/main.go, 2026-08-05 review finding 2): without
// it, a.mgr.List alone reads the SAME central store AdoptOrphanBackups diffs
// against, so a local-node orphan archive would never surface. See
// TestAdoptOrphanBackupsAdoptsLocalNodeArchive below, which is the reason
// this mirroring exists — it pins the actual bug the production fix closes,
// something the fully-decoupled fakeRouter/fakeBackupStore in
// backupadopt_test.go cannot express (they never share a backing store, so
// they can't reproduce "the disk side and the DB side are the same query").
func (a testLocalBackupAdapter) ListBackups(ctx context.Context, serverID string) ([]cluster.BackupMeta, error) {
	bs, err := a.mgr.List(ctx, serverID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(bs))
	out := make([]cluster.BackupMeta, len(bs))
	for i, b := range bs {
		out[i] = cluster.BackupMeta{ID: b.ID, ServerID: b.ServerID, CreatedAtUnix: b.CreatedAt.Unix(), SizeBytes: b.SizeBytes, Path: b.Path}
		seen[b.ID] = struct{}{}
	}
	entries, err := os.ReadDir(filepath.Join(a.backupRoot, serverID))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".tar.gz")
		if _, ok := seen[id]; ok {
			continue
		}
		info, statErr := e.Info()
		if statErr != nil {
			continue
		}
		out = append(out, cluster.BackupMeta{
			ID:            id,
			ServerID:      serverID,
			CreatedAtUnix: info.ModTime().UTC().Unix(),
			SizeBytes:     info.Size(),
			Path:          filepath.Join(a.backupRoot, serverID, e.Name()),
		})
	}
	return out, nil
}

func (a testLocalBackupAdapter) RestoreBackup(ctx context.Context, serverID, backupID string) error {
	return a.mgr.Restore(ctx, serverID, backupID)
}

func (a testLocalBackupAdapter) DeleteBackup(ctx context.Context, serverID, backupID string) error {
	return a.mgr.Delete(ctx, serverID, backupID)
}

func (a testLocalBackupAdapter) DeleteFile(ctx context.Context, serverID, backupID string) error {
	return a.mgr.DeleteFile(ctx, serverID, backupID)
}

func (a testLocalBackupAdapter) OpenFile(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	return a.mgr.OpenFile(ctx, serverID, backupID)
}

func (a testLocalBackupAdapter) Open(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	return a.mgr.Open(ctx, serverID, backupID)
}

func (a testLocalBackupAdapter) ImportArchive(ctx context.Context, serverID, archivePath string) error {
	return a.mgr.ImportArchive(ctx, serverID, archivePath)
}

func (a testLocalBackupAdapter) ImportNodeArchive(ctx context.Context, serverID, archivePath string) error {
	return a.mgr.ImportNodeArchive(ctx, serverID, archivePath)
}

func (a testLocalBackupAdapter) StageArchive(ctx context.Context, serverID, archivePath string) error {
	return a.mgr.StageArchive(ctx, serverID, archivePath)
}

func (a testLocalBackupAdapter) CommitStaged(ctx context.Context, serverID string) error {
	return a.mgr.CommitStaged(ctx, serverID)
}

func (a testLocalBackupAdapter) DiscardStaged(ctx context.Context, serverID string) error {
	return a.mgr.DiscardStaged(ctx, serverID)
}

func (a testLocalBackupAdapter) ImportBackupArchive(ctx context.Context, serverID, backupID, archivePath string) error {
	return a.mgr.ImportBackupArchive(ctx, serverID, backupID, archivePath)
}

func (a testLocalBackupAdapter) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	return a.mgr.ExtractArchive(ctx, serverID, archiveRel, destRel, capBytes, maxEntries)
}

// remoteBackupCounter is a minimal cluster.NodeClient fake for the remote leg
// of the test below. The embedded nil cluster.NodeClient satisfies every
// method this test doesn't exercise (calling one would nil-panic, but none
// are called) — only CreateBackup needs a real body, so it can count calls
// and hand back a canned meta.
type remoteBackupCounter struct {
	cluster.NodeClient
	calls int
	meta  cluster.BackupMeta
}

func (r *remoteBackupCounter) CreateBackup(_ context.Context, serverID, _ string) (cluster.BackupMeta, error) {
	r.calls++
	return r.meta, nil
}

// TestSweepCreatesBackupForLocalAndRemoteServers is the integration-level
// test the design spec's "Тесты" item 1 originally called for (I3,
// 2026-07-26 review): a real backup.Manager for the local leg, wired through
// a real cluster.Router alongside a fake remote node, and an in-memory
// central store — proving CreateAndRecordBackup produces exactly one remote
// CreateBackup call and a correct central row for BOTH a local-node and a
// remote-node server.
//
// The implementation plan replaced this with a bare `create` stub
// (cmd/controlplane/backupsweep_test.go) that never touches the router or
// the store — it verifies the sweep's own concurrency/skip/continue-on-error
// behavior, but not the sweep's central claim, "every server gets
// snapshotted through the owning node". This test would have caught C1 (a
// local-node row shipping without a Path) on its own.
func TestSweepCreatesBackupForLocalAndRemoteServers(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "local-1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "local-1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	central := newMemBackupStore()
	mgr := backup.New(dataRoot, backupRoot, central, 10)

	remote := &remoteBackupCounter{meta: cluster.BackupMeta{ID: "remote-bk1", ServerID: "remote-1", CreatedAtUnix: 1234, SizeBytes: 999}}

	router := cluster.NewRouter(
		func(id string) (string, bool) {
			if id == "remote-1" {
				return "eu-1", true
			}
			return "na-1", true
		},
		func(id string) (store.Server, bool) { return store.Server{ID: id}, true },
		map[string]cluster.NodeClient{
			"na-1": cluster.NewLocalNode(nil, nil, nil, testLocalBackupAdapter{mgr: mgr, backupRoot: backupRoot}, nil, nil, nil, t.TempDir()),
			"eu-1": remote,
		},
	)

	if _, err := CreateAndRecordBackup(ctx, router, central, 10, nil, "local-1", backup.KindAuto, ""); err != nil {
		t.Fatalf("CreateAndRecordBackup local-1: %v", err)
	}
	if _, err := CreateAndRecordBackup(ctx, router, central, 10, nil, "remote-1", backup.KindAuto, ""); err != nil {
		t.Fatalf("CreateAndRecordBackup remote-1: %v", err)
	}

	// (a) local server: central row exists, carries a non-empty Path, and the
	// archive is really on disk at that path (the C1 regression: the row used
	// to ship with Path == "").
	localRows, err := central.ListBackups(ctx, "local-1")
	if err != nil || len(localRows) != 1 {
		t.Fatalf("local-1 rows = %+v, err=%v; want exactly 1", localRows, err)
	}
	if localRows[0].Path == "" {
		t.Fatal("local-1 row has empty Path — C1 regression")
	}
	if _, statErr := os.Stat(localRows[0].Path); statErr != nil {
		t.Fatalf("local-1 archive missing on disk at recorded Path: %v", statErr)
	}

	// (b) remote server: central row exists.
	remoteRows, err := central.ListBackups(ctx, "remote-1")
	if err != nil || len(remoteRows) != 1 || remoteRows[0].ID != "remote-bk1" {
		t.Fatalf("remote-1 rows = %+v, err=%v; want exactly [{remote-bk1 ...}]", remoteRows, err)
	}

	// (c) the remote snapshot was requested exactly once.
	if remote.calls != 1 {
		t.Fatalf("remote CreateBackup calls = %d, want 1", remote.calls)
	}
}

// TestAdoptOrphanBackupsAdoptsLocalNodeArchive is the local-leg regression
// test for the 2026-08-05 review finding: without a filesystem-scan fallback
// in the router-local backup adapter, AdoptOrphanBackups is a structural
// no-op for every server hosted on the control node itself. On that leg,
// RouterPort.ListBackups (onNode) and BackupStore.ListBackups (known) both
// ultimately read the SAME store (`central` here, `st`/Postgres in
// production) — so a naive adapter that just forwards to the store can never
// see anything `known` doesn't already have.
//
// This is exactly why the fully-decoupled fakeRouter/fakeBackupStore in
// backupadopt_test.go cannot express this bug: they never share a backing
// store, so router.listBackups and bs.ListBackups are free to disagree by
// construction, which is the opposite of the real local-node coupling this
// test pins. Only a real backup.Manager + real cluster.Router (as
// TestSweepCreatesBackupForLocalAndRemoteServers above already sets up) can
// reproduce it — so this test reuses that same rig instead of stretching the
// decoupled fakes into a misleading imitation of it.
func TestAdoptOrphanBackupsAdoptsLocalNodeArchive(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()

	central := newMemBackupStore()
	mgr := backup.New(dataRoot, backupRoot, central, 10)

	router := cluster.NewRouter(
		func(_ string) (string, bool) { return "na-1", true },
		func(id string) (store.Server, bool) { return store.Server{ID: id}, true },
		map[string]cluster.NodeClient{
			"na-1": cluster.NewLocalNode(nil, nil, nil, testLocalBackupAdapter{mgr: mgr, backupRoot: backupRoot}, nil, nil, nil, t.TempDir()),
		},
	)

	// Simulate exactly what the incident looked like: a snapshot's caller
	// went away before InsertBackup ran, so the archive exists on disk with
	// no central-DB row at all — central never saw this ID.
	archiveDir := filepath.Join(backupRoot, "local-1")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(archiveDir, "orphan1.tar.gz")
	if err := os.WriteFile(archivePath, []byte("fake archive bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Backdate the file well past adoptMinAge (30m): a freshly-written file
	// must never be adopted (it may still be mid-write), so this test has to
	// prove the OLD-orphan path, not accidentally exercise the freshness
	// guard instead.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(archivePath, old, old); err != nil {
		t.Fatal(err)
	}

	never := func(string) bool { return false }
	got := AdoptOrphanBackups(ctx, router, central, never, never, time.Now(), []string{"local-1"})
	if got != 1 {
		t.Fatalf("adopted = %d, want 1 — the on-disk archive must be recorded even though it lives on the control node's own local leg", got)
	}
	rows, err := central.ListBackups(ctx, "local-1")
	if err != nil || len(rows) != 1 || rows[0].ID != "orphan1" {
		t.Fatalf("central rows for local-1 = %+v, err=%v; want exactly [{orphan1 ...}]", rows, err)
	}
}
