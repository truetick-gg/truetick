package clustersvc_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// renameBackupNode is an agent with a REAL provisioner on a fake engine and
// the REAL agent backup ops (backup.Manager over the in-memory agent store),
// holding server "maple" with one backup taken in this agent session.
func renameBackupNode(t *testing.T) (*clustersvc.NodeServer, clustersvc.BackupOps, *clustersvc.AgentStore, string, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataRoot, backupRoot := filepath.Join(root, "data"), filepath.Join(root, "backups")
	if err := os.MkdirAll(filepath.Join(dataRoot, "maple", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "maple", "world", "level.dat"), []byte("seed"), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := lifecycle.NewFakeEngine()
	if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_maple", DataDir: filepath.Join(dataRoot, "maple")}); err != nil {
		t.Fatal(err)
	}
	prov := provision.New(eng, nil, provision.Config{DataRoot: dataRoot, BackupRoot: backupRoot}, nil)
	backups := clustersvc.NewAgentBackupOps(dataRoot, backupRoot, 5, nil)
	b, err := backups.Create(ctx, "maple", "")
	if err != nil {
		t.Fatal(err)
	}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "maple", Container: "mc_maple", Addr: "127.0.0.1:25707"})
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as, clustersvc.WithBackupOps(backups))
	return srv, backups, as, b.ID, dataRoot
}

// assertBackupUsableAs: the backup is listed under id, and Open, Restore and
// Delete by that id all find it.
func assertBackupUsableAs(t *testing.T, backups clustersvc.BackupOps, id, backupID string) {
	t.Helper()
	ctx := context.Background()
	list, err := backups.List(ctx, id)
	if err != nil || len(list) != 1 || list[0].ID != backupID || list[0].ServerID != id {
		t.Fatalf("List(%s) = %+v, %v — want the one backup, under %s", id, list, err, id)
	}
	rc, _, err := backups.Open(ctx, id, backupID)
	if err != nil {
		t.Fatalf("Open(%s, %s): %v", id, backupID, err)
	}
	_, _ = io.Copy(io.Discard, rc)
	rc.Close()
	if err := backups.Restore(ctx, id, backupID); err != nil {
		t.Fatalf("Restore(%s, %s): %v", id, backupID, err)
	}
}

// I1 (final review, probe-confirmed): a backup taken in this agent session
// lives in the agent's in-memory index under the OLD id and the OLD path;
// after the rename moved <backupRoot>/<old> to <backupRoot>/<new>, Open,
// Restore and Delete under the new id went to that stale entry and failed
// "backup not found". The rename re-keys the index with the dirs.
func TestNodeServerRenameServerMovesAgentBackups(t *testing.T) {
	srv, backups, _, backupID, _ := renameBackupNode(t)
	if _, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "maple", NewId: "quince"}); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if list, _ := backups.List(context.Background(), "maple"); len(list) != 0 {
		t.Fatalf("List(maple) = %+v after the rename, want none", list)
	}
	assertBackupUsableAs(t, backups, "quince", backupID)
	if err := backups.Delete(context.Background(), "quince", backupID); err != nil {
		t.Fatalf("Delete(quince, %s): %v", backupID, err)
	}

	// The orchestrator's reverse is a RenameServer call the other way: the
	// index follows it back.
	srv2, backups2, _, backupID2, _ := renameBackupNode(t)
	ctx := context.Background()
	if _, err := srv2.RenameServer(ctx, &clusterv1.RenameServerRequest{OldId: "maple", NewId: "quince"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv2.RenameServer(ctx, &clusterv1.RenameServerRequest{OldId: "quince", NewId: "maple"}); err != nil {
		t.Fatal(err)
	}
	assertBackupUsableAs(t, backups2, "maple", backupID2)
}

// The backup index is re-keyed ONLY after the agent store re-keyed: a rename
// the provisioner refused, or one the agent store refused (both ids live —
// another server already is "b" here) and rolled back, touches it not at all.
// There is deliberately no reverse re-key in the in-handler rollback: nothing
// was re-keyed yet, and "reversing" b -> a would pour the OTHER server's
// backups into a's list — Restore(a, <b's backup>) would then restore b's
// world into a. The orchestrator's reverse is its own RenameServer call,
// which re-keys on its success path (TestNodeServerRenameServerMovesAgentBackups).
func TestNodeServerRenameServerRekeysBackupsOnlyOnSuccess(t *testing.T) {
	ctx := context.Background()

	ok := &fakeBackupOps{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "a", Container: "mc_a"})
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as, clustersvc.WithBackupOps(ok))
	if _, err := srv.RenameServer(ctx, &clusterv1.RenameServerRequest{OldId: "a", NewId: "c"}); err != nil {
		t.Fatal(err)
	}
	if len(ok.rekeyed) != 1 || ok.rekeyed[0] != "a->c" {
		t.Fatalf("backup re-keys = %v, want [a->c]", ok.rekeyed)
	}

	refusedByStore := &fakeBackupOps{}
	as = clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "a", Container: "mc_a"})
	as.Put(store.Server{ID: "b", Container: "mc_b"})
	srv = clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as, clustersvc.WithBackupOps(refusedByStore))
	if _, err := srv.RenameServer(ctx, &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"}); err == nil {
		t.Fatal("a rename onto a live id succeeded")
	}
	if len(refusedByStore.rekeyed) != 0 {
		t.Fatalf("backup re-keys after a refused Rekey = %v, want none", refusedByStore.rekeyed)
	}

	refusedByProv := &fakeBackupOps{}
	as = clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "a", Container: "mc_a"})
	srv = clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{renameErr: lifecycle.ErrRenameConflict}, as, clustersvc.WithBackupOps(refusedByProv))
	if _, err := srv.RenameServer(ctx, &clusterv1.RenameServerRequest{OldId: "a", NewId: "c"}); err == nil {
		t.Fatal("a refused provisioner rename succeeded")
	}
	if len(refusedByProv.rekeyed) != 0 {
		t.Fatalf("backup re-keys after a refused provisioner rename = %v, want none", refusedByProv.rekeyed)
	}
}
