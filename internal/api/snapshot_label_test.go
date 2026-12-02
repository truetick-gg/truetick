package api

import (
	"context"
	"testing"

	"mchost/internal/backup"
)

// R-N4 B6 (ADR-0102 §6): the kind every backup path names reaches the node,
// which labels an operation's safety snapshot for the offsite mirror.
func TestTheBackupsKindReachesTheNode(t *testing.T) {
	for _, kind := range []string{backup.KindAuto, backup.KindManual, backup.KindScheduled, backup.KindPreop, backup.KindReaped} {
		br := &backupRouter{}
		if _, err := CreateAndRecordBackup(context.Background(), br, &fakeBackupStore{}, 7, nil, "s1", kind, ""); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if br.createdKind != kind {
			t.Errorf("%s: the node was asked for kind %q", kind, br.createdKind)
		}
	}
}

func TestTheRestoresSafetySnapshotIsLabelledOnItsNode(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	if err := f.restore("auto-0"); err != nil {
		t.Fatal(err)
	}
	if f.r.snapKind != backup.KindPreop {
		t.Fatalf("the snapshot was asked of the node as %q, want preop", f.r.snapKind)
	}
}
