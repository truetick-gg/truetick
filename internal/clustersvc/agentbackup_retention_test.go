package clustersvc_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// prodBackupRetention is the retention every production config carries
// (backupRetention: 7 in config.prod.example.yaml and
// config.agent.prod.example.yaml); the agent also falls back to 7 when it is
// unset (cmd/controlplane/agent.go).
const prodBackupRetention = 7

// agentBackupNode is an agent NodeServer on the production backup wiring —
// NewAgentBackupOps, i.e. backup.Manager over the in-memory agent store — with
// a seeded world for server s1. It returns the node's backupRoot.
func agentBackupNode(t *testing.T, retention int) (*clustersvc.NodeServer, string) {
	t.Helper()
	root := t.TempDir()
	dataRoot, backupRoot := filepath.Join(root, "data"), filepath.Join(root, "backups")
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "world", "level.dat"), []byte("seed"), 0o644); err != nil {
		t.Fatal(err)
	}
	backups := clustersvc.NewAgentBackupOps(dataRoot, backupRoot, retention, nil)
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore(),
		clustersvc.WithBackupOps(backups),
		clustersvc.WithTmpDir(filepath.Join(root, "tmp")),
	)
	return srv, backupRoot
}

func archivePresent(backupRoot, id string) bool {
	_, err := os.Stat(filepath.Join(backupRoot, "s1", id+".tar.gz"))
	return err == nil
}

// centralPrune mirrors the retention loop of api.CreateAndRecordBackup
// (internal/api/backups.go): every central row past retention, newest-first,
// is deleted through the owning node's DeleteBackup.
func centralPrune(t *testing.T, srv *clustersvc.NodeServer, rowsNewestFirst []string, retention int) {
	t.Helper()
	for i := retention; i < len(rowsNewestFirst); i++ {
		id := rowsNewestFirst[i]
		if _, err := srv.DeleteBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "s1", BackupId: id}); err != nil {
			t.Fatalf("central prune: DeleteBackup(%s): %v", id, err)
		}
	}
}

// TestAgentCreateBackupAfterMoveKeepsEveryMovedBackup is the review's probe
// test for bak-02 (best-hosting review, 2026-09-22), kept as a regression.
//
// A server older than a week carries exactly seven central rows, b1 (newest)
// to b7 (oldest). A move to an agent node streams them in that order
// (servermove.streamBackups over st.ListBackups, ORDER BY created_at DESC),
// and each archive is renamed into place with the mtime of the end of ITS OWN
// spool — so the newest backup ends up with the OLDEST file time. The agent's
// own CreateBackup then pruned its list (mtime order, in-memory entries first)
// down to its own retention: it deleted b1, the freshest pre-move restore
// point, and the central prune deleted b7 on top. Two restore points gone, and
// b1's central row stayed behind as a phantom the panel offered for restore.
//
// Retention belongs to the control plane alone: the agent's CreateBackup must
// delete nothing, and the central prune must then drop exactly the oldest.
func TestAgentCreateBackupAfterMoveKeepsEveryMovedBackup(t *testing.T) {
	srv, backupRoot := agentBackupNode(t, prodBackupRetention)
	ctx := context.Background()

	moved := make([]string, prodBackupRetention) // newest-first, as the move sends them
	importedAt := time.Now().Add(-time.Hour)
	for i := range moved {
		id := fmt.Sprintf("b%d", i+1)
		moved[i] = id
		if err := sendImportBackup(t, srv, "s1", id, []byte("archive "+id)); err != nil {
			t.Fatalf("ImportBackup(%s): %v", id, err)
		}
		// The mtime the real import leaves: the end of this archive's spool,
		// later for every archive imported later. Pinned one second apart
		// rather than hoping seven quick imports land on distinct timestamps.
		mt := importedAt.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(filepath.Join(backupRoot, "s1", id+".tar.gz"), mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	// The next backup on the new node — the nightly sweep's, or the owner's.
	created, err := srv.CreateBackup(ctx, &clusterv1.CreateBackupRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if !archivePresent(backupRoot, created.Id) {
		t.Fatalf("the new backup %s is not on disk", created.Id)
	}
	for _, id := range moved {
		if !archivePresent(backupRoot, id) {
			t.Errorf("moved backup %s was deleted by the agent's own CreateBackup — only the central prune may drop a backup", id)
		}
	}

	oldest := moved[len(moved)-1]
	centralPrune(t, srv, append([]string{created.Id}, moved...), prodBackupRetention)
	for _, id := range append([]string{created.Id}, moved[:len(moved)-1]...) {
		if !archivePresent(backupRoot, id) {
			t.Errorf("%s is gone after the central prune; only the oldest (%s) should be", id, oldest)
		}
	}
	if archivePresent(backupRoot, oldest) {
		t.Errorf("the oldest backup %s survived the central prune", oldest)
	}
}

// The agent never prunes, whatever its own configured retention says: three
// backups on a node configured with retention 1 are all still on disk and all
// still listed.
func TestAgentCreateBackupNeverPrunes(t *testing.T) {
	srv, backupRoot := agentBackupNode(t, 1)
	ctx := context.Background()
	var ids []string
	for i := 0; i < 3; i++ {
		b, err := srv.CreateBackup(ctx, &clusterv1.CreateBackupRequest{Id: "s1"})
		if err != nil {
			t.Fatalf("CreateBackup #%d: %v", i+1, err)
		}
		ids = append(ids, b.Id)
	}
	for _, id := range ids {
		if !archivePresent(backupRoot, id) {
			t.Errorf("backup %s was deleted by the agent's own retention — the agent must not prune", id)
		}
	}
	list, err := srv.ListBackups(ctx, &clusterv1.IdRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(list.Backups) != len(ids) {
		t.Fatalf("ListBackups returned %d backups, want all %d", len(list.Backups), len(ids))
	}
}

// A restore point whose archive is gone — the phantom row bak-02 left behind
// on every pre-fix move to an agent — must leave this node as NotFound, which
// the control plane shows as "restore: backup not found": the answer the
// control node's own servers already give, and the one DeleteBackup and
// DownloadBackup here already send. RestoreBackup sent every error as
// Internal, so the owner of a phantom read "internal error".
func TestAgentRestoreOfAMissingArchiveIsNotFound(t *testing.T) {
	srv, _ := agentBackupNode(t, prodBackupRetention)
	_, err := srv.RestoreBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "s1", BackupId: "gone"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("restore of a backup with no archive: code = %v (err %v), want NotFound", status.Code(err), err)
	}
}
