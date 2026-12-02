package api

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// stubLifecycleCtrl is a no-op lifecycle.Controller. The free-tier reap path
// (router.CreateBackup + router.DeprovisionKeepBackup) never touches the
// controller, but cluster.NewLocalNode requires one to construct a node.
type stubLifecycleCtrl struct{}

func (stubLifecycleCtrl) EnsureRunning(_ context.Context, _ string) (string, error) { return "", nil }
func (stubLifecycleCtrl) StartAsync(_ context.Context, _ string) error              { return nil }
func (stubLifecycleCtrl) Hibernate(_ context.Context, _ string) error               { return nil }
func (stubLifecycleCtrl) HibernateAsync(_ context.Context, _ string) error          { return nil }
func (stubLifecycleCtrl) RestartAsync(_ context.Context, _ string) error            { return nil }
func (stubLifecycleCtrl) CapacitySnapshot() lifecycle.CapacitySnapshot {
	return lifecycle.CapacitySnapshot{}
}

// integrationBackupAdapter adapts a real *backup.Manager to
// cluster.LocalBackupManager by mapping backup.Backup -> cluster.BackupMeta,
// mirroring cmd/controlplane/main.go's (unexported) clusterBackupManager so
// this test exercises the SAME real snapshot-to-disk code path production
// uses, not a fake.
type integrationBackupAdapter struct{ bm *backup.Manager }

func (a integrationBackupAdapter) CreateBackup(ctx context.Context, serverID, kind string) (cluster.BackupMeta, error) {
	// CreateFile (not Create) mirrors production: the api layer inserts the
	// authoritative DB row itself via CreateAndRecordBackup, so the adapter
	// must not also insert (would double-write).
	b, err := a.bm.CreateFileOfKind(ctx, serverID, kind)
	if err != nil {
		return cluster.BackupMeta{}, err
	}
	return cluster.BackupMeta{ID: b.ID, ServerID: b.ServerID, CreatedAtUnix: b.CreatedAt.Unix(), SizeBytes: b.SizeBytes}, nil
}
func (a integrationBackupAdapter) ListBackups(_ context.Context, _ string) ([]cluster.BackupMeta, error) {
	return nil, nil
}
func (a integrationBackupAdapter) RestoreBackup(ctx context.Context, serverID, backupID string) error {
	return a.bm.Restore(ctx, serverID, backupID)
}
func (a integrationBackupAdapter) DeleteBackup(ctx context.Context, serverID, backupID string) error {
	return a.bm.Delete(ctx, serverID, backupID)
}
func (a integrationBackupAdapter) DeleteFile(ctx context.Context, serverID, backupID string) error {
	return a.bm.DeleteFile(ctx, serverID, backupID)
}
func (a integrationBackupAdapter) OpenFile(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	return a.bm.OpenFile(ctx, serverID, backupID)
}
func (a integrationBackupAdapter) Open(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	return a.bm.Open(ctx, serverID, backupID)
}
func (a integrationBackupAdapter) ImportArchive(ctx context.Context, serverID, archivePath string) error {
	return a.bm.ImportArchive(ctx, serverID, archivePath)
}
func (a integrationBackupAdapter) ImportNodeArchive(ctx context.Context, serverID, archivePath string) error {
	return a.bm.ImportNodeArchive(ctx, serverID, archivePath)
}
func (a integrationBackupAdapter) StageArchive(ctx context.Context, serverID, archivePath string) error {
	return a.bm.StageArchive(ctx, serverID, archivePath)
}
func (a integrationBackupAdapter) CommitStaged(ctx context.Context, serverID string) error {
	return a.bm.CommitStaged(ctx, serverID)
}
func (a integrationBackupAdapter) DiscardStaged(ctx context.Context, serverID string) error {
	return a.bm.DiscardStaged(ctx, serverID)
}
func (a integrationBackupAdapter) ImportBackupArchive(ctx context.Context, serverID, backupID, archivePath string) error {
	return a.bm.ImportBackupArchive(ctx, serverID, backupID, archivePath)
}
func (a integrationBackupAdapter) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	return a.bm.ExtractArchive(ctx, serverID, archiveRel, destRel, capBytes, maxEntries)
}

// TestReapUnusedFreeServersPreservesBackupOnDiskWithRealProvisioner is the
// api-level integration test for the CRITICAL Task B5 review fix: it wires a
// REAL *provision.Provisioner (only the Docker engine is faked, matching
// every other provision_test.go test) and a REAL *backup.Manager through a
// REAL *cluster.Router into api.Service's free-tier reaper -- the exact
// production call graph (ReapUnusedFreeServers -> reapFreeServer ->
// CreateAndRecordBackup -> router.CreateBackup -> ... -> real tar.gz on
// disk, then router.DeprovisionKeepBackup -> ... -> real
// os.RemoveAll(dataDir), NOT os.RemoveAll(backupDir)).
//
// The unit tests in freereaper_test.go use fakeRouter, whose CreateBackup and
// Deprovision never touch a real filesystem -- structurally incapable of
// catching this bug (backup destroyed by the deprovision that follows it in
// the same call). This test proves, on a real filesystem, that after a reap:
//   - the container is removed (fake engine)
//   - the data dir is gone
//   - the backup directory AND its just-taken archive survive on disk (so
//     the nightly offsite-mirror cron -- filesystem-driven, not DB-driven --
//     still picks it up on its next run), set aside under
//     <backupRoot>/.orphans/s1-reaped-<stamp> rather than left at
//     <backupRoot>/s1: from there the mirror uploads it once to R2
//     orphans/<name>, where a later server under the same id on another node
//     cannot overwrite it (and it cannot overwrite that server's worlds/s1)
//   - the server row is deleted (slot freed)
func TestReapUnusedFreeServersPreservesBackupOnDiskWithRealProvisioner(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	eng := lifecycle.NewFakeEngine()
	prov := provision.New(eng, provision.NewPortAllocator(25600, 25699),
		provision.Config{Image: "i", DefaultVersion: "1", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: backupRoot}, nil)

	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 2048, NodeID: "na-1", AccountID: "a"}
	addr, err := prov.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	srv.Addr = addr

	// Simulate real world data the server wrote -- this must show up in the
	// BACKUP (not survive in the data dir, which DeprovisionKeepBackup still
	// removes).
	worldFile := filepath.Join(dataRoot, "s1", "world", "level.dat")
	if err := os.MkdirAll(filepath.Dir(worldFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(worldFile, []byte("world data"), 0o644); err != nil {
		t.Fatal(err)
	}

	bm := backup.New(dataRoot, backupRoot, nil, 0) // store unused: CreateFile never touches it
	ln := cluster.NewLocalNode(stubLifecycleCtrl{}, prov, nil, integrationBackupAdapter{bm: bm}, nil, nil, nil, t.TempDir())
	router := cluster.NewRouter(
		func(_ string) (string, bool) { return "na-1", true },
		func(_ string) (store.Server, bool) { return srv, true },
		map[string]cluster.NodeClient{"na-1": ln},
	)

	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-31 * day)
	srv.Plan = "free"
	srv.State = "hibernated"
	srv.LastActiveAt = &lastActive
	srv.CreatedAt = lastActive.Add(-100 * day)
	warnedAt := now.Add(-4 * day) // warned for this idle stretch more than freeReapWarnLead ago
	srv.ReapWarnedAt = &warnedAt

	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	fm := &fakeMailer{}
	fb := &fakeBackupStore{}
	frs := &fakeReaperStore{fc: fc}
	fw := &fakeWaitlist{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, fb, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, router)
	svc.SetFreeReaperStore(frs)
	svc.SetWaitlistStore(fw)
	svc.now = func() time.Time { return now }

	svc.ReapUnusedFreeServers(context.Background())

	if !eng.Removed("mc_s1") {
		t.Fatal("container must be removed by the reap")
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1")); !os.IsNotExist(err) {
		t.Fatalf("data dir must be removed by the reap, got: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(backupRoot, "s1")); !os.IsNotExist(err) {
		t.Fatalf("the kept backup must leave the id's path, or the nightly mirror keeps writing worlds/s1 from it: %v", err)
	}
	kept, err := filepath.Glob(filepath.Join(backupRoot, provision.OrphansDir, "s1-reaped-*"))
	if err != nil || len(kept) != 1 {
		t.Fatalf("backup dir must SURVIVE the reap (critical fix), under .orphans/s1-reaped-*: found %v (%v)", kept, err)
	}
	backupDir := kept[0]
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("read the kept backup dir: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("backup dir survived but is empty — no archive was preserved")
	}
	archivePath := filepath.Join(backupDir, entries[0].Name())
	info, err := os.Stat(archivePath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("backup archive must be a real non-empty file: %v (size=%d)", err, info.Size())
	}
	if len(fb.inserted) != 1 || fb.inserted[0].ServerID != "s1" {
		t.Fatalf("backup metadata row must be inserted exactly once for s1, got %+v", fb.inserted)
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("server row must be deleted after the reap (slot freed)")
	}
}
