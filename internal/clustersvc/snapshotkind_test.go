package clustersvc_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/backup"
	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// R-N4 B6 review, I1: the adoption sweep learns a lost snapshot from the
// node's listing. While the agent remembers the archive it says "preop" with
// the real time; after a restart its disk scan knows the snapshot only by the
// label, and says "preop" with the label's time. A backup of another kind
// lists as that kind, then as unknown.
func TestAnAgentListsTheKindOfItsBackups(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	ops := clustersvc.NewAgentBackupOps(dataRoot, backupRoot, 3, nil)
	snap, err := ops.Create(ctx, "s1", backup.KindPreop)
	if err != nil {
		t.Fatal(err)
	}
	manual, err := ops.Create(ctx, "s1", backup.KindManual)
	if err != nil {
		t.Fatal(err)
	}
	kinds := func(ops clustersvc.BackupOps) map[string]*clusterv1.BackupMeta {
		t.Helper()
		srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, nil, nil, ops, nil)
		resp, err := srv.ListBackups(ctx, &clusterv1.IdRequest{Id: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*clusterv1.BackupMeta{}
		for _, b := range resp.Backups {
			out[b.Id] = b
		}
		return out
	}
	live := kinds(ops)
	if b := live[snap.ID]; b == nil || b.Kind != backup.KindPreop || b.CreatedAtUnix != snap.CreatedAt.Unix() {
		t.Fatalf("remembered snapshot = %+v, want kind preop with its real time %d", b, snap.CreatedAt.Unix())
	}
	if b := live[manual.ID]; b == nil || b.Kind != backup.KindManual {
		t.Fatalf("remembered backup = %+v, want kind manual", b)
	}
	restarted := kinds(clustersvc.NewAgentBackupOps(dataRoot, backupRoot, 3, nil))
	if b := restarted[snap.ID]; b == nil || b.Kind != backup.KindPreop || b.CreatedAtUnix != backup.SnapshotMtime.Unix() {
		t.Fatalf("scanned snapshot = %+v, want kind preop with the label's time", b)
	}
	if b := restarted[manual.ID]; b == nil || b.Kind != "" {
		t.Fatalf("scanned backup = %+v, want no kind — a scan knows only the label", b)
	}
}
