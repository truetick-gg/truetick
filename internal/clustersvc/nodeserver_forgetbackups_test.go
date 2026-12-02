package clustersvc_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// forgetBackupNode is an agent with a REAL provisioner on a fake engine and
// the REAL agent backup ops, holding server "s1" with one backup taken in this
// agent session — so it sits in the agent's in-memory backup index, which
// outlives the files it points at unless something drops it.
func forgetBackupNode(t *testing.T) (*clustersvc.NodeServer, clustersvc.BackupOps, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataRoot, backupRoot := filepath.Join(root, "data"), filepath.Join(root, "backups")
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "world", "level.dat"), []byte("previous owner's world"), 0o644); err != nil {
		t.Fatal(err)
	}
	prov := provision.New(lifecycle.NewFakeEngine(), provision.NewPortAllocator(25600, 25699),
		provision.Config{DataRoot: dataRoot, BackupRoot: backupRoot, RconPassword: "pw", CpusPerServer: 1}, nil)
	backups := clustersvc.NewAgentBackupOps(dataRoot, backupRoot, 5, nil)
	if _, err := backups.Create(ctx, "s1", ""); err != nil {
		t.Fatal(err)
	}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600"})
	return clustersvc.NewNodeServer(&fakeController{}, prov, as, clustersvc.WithBackupOps(backups)), backups, backupRoot
}

func freshCreate(t *testing.T, srv *clustersvc.NodeServer, id string) {
	t.Helper()
	spec := makeSpec(id)
	spec.Type, spec.Version = "PAPER", "1.21.4"
	if _, err := srv.Provision(context.Background(), &clusterv1.StartRequest{Spec: spec, Fresh: true}); err != nil {
		t.Fatalf("fresh Provision(%s): %v", id, err)
	}
}

func assertNoBackupsListed(t *testing.T, backups clustersvc.BackupOps, id, why string) {
	t.Helper()
	list, err := backups.List(context.Background(), id)
	if err != nil {
		t.Fatalf("List(%s): %v", id, err)
	}
	if len(list) != 0 {
		t.Fatalf("List(%s) = %+v, want none: %s", id, list, why)
	}
}

// The free-tier reaper keeps the reaped server's backup for the offsite mirror
// (DeprovisionKeepBackup), set aside at the reap itself to
// .orphans/<id>-reaped-<stamp> on the node that holds it — here an agent. The
// agent's in-memory index still listed the reaped server's backups under the
// id, so the adoption sweep (api.AdoptOrphanBackups) handed their ids, times
// and sizes to the new owner as restore points, pointing at files that had
// moved (orphan-guard review, M-4). A deprovision drops the index, and the
// id's backup path is empty from the reap on, so a later create of the same
// name has nothing to move aside.
func TestAgentReapThenRecreateListsNoneOfThePreviousOwnersBackups(t *testing.T) {
	srv, backups, backupRoot := forgetBackupNode(t)
	if _, err := srv.DeprovisionKeepBackup(context.Background(), &clusterv1.IdRequest{Id: "s1"}); err != nil {
		t.Fatalf("DeprovisionKeepBackup: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(backupRoot, "s1")); !os.IsNotExist(err) {
		t.Fatalf("the reap must take the kept backup out of the id's path on the agent, Lstat err = %v", err)
	}
	reaped, err := filepath.Glob(filepath.Join(backupRoot, provision.OrphansDir, "s1-reaped-*", "*.tar.gz"))
	if err != nil || len(reaped) != 1 {
		t.Fatalf("the reaped server's archive must sit in .orphans/s1-reaped-*, found %v (%v)", reaped, err)
	}
	freshCreate(t, srv, "s1")

	assertNoBackupsListed(t, backups, "s1", "the new s1 must not inherit the reaped s1's restore points")
	orphans, err := filepath.Glob(filepath.Join(backupRoot, provision.OrphansDir, "*", "*.tar.gz"))
	if err != nil || len(orphans) != 1 || orphans[0] != reaped[0] {
		t.Fatalf("the create must have found nothing more to move aside: .orphans holds %v (%v), want only %v", orphans, err, reaped)
	}
}

// A plain delete removes the files; the index entry must go with them, or the
// next create of the id lists a restore point that no longer exists.
func TestAgentDeprovisionDropsTheBackupIndex(t *testing.T) {
	srv, backups, _ := forgetBackupNode(t)
	if _, err := srv.Deprovision(context.Background(), &clusterv1.IdRequest{Id: "s1"}); err != nil {
		t.Fatalf("Deprovision: %v", err)
	}
	assertNoBackupsListed(t, backups, "s1", "the files went with the server")
}

// A create can meet an index the deprovision never cleared — DeleteServer
// goes on when the node cannot be reached, so the agent never heard of it.
// The fresh create moves the leftover dir aside and drops the index with it.
func TestAgentFreshCreateDropsAStaleBackupIndex(t *testing.T) {
	srv, backups, _ := forgetBackupNode(t)
	freshCreate(t, srv, "s1")
	assertNoBackupsListed(t, backups, "s1", "a server being created has no backups on this node")
}
