package api

import (
	"context"
	"testing"
	"time"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Every path that records a backup names its kind (R-N4 B1, ADR-0089 D05): the
// panel labels each row by it, and per-kind retention buckets (ADR-0102 B3)
// will read it — today one shared pool of 7, which an hourly schedule empties
// of a week's history in seven hours. These pin the kind each API-side path
// records.

func onlyInserted(t *testing.T, bs *fakeBackupStore) backup.Backup {
	t.Helper()
	bs.mu.Lock()
	defer bs.mu.Unlock()
	if len(bs.inserted) != 1 {
		t.Fatalf("inserted rows = %d, want 1: %+v", len(bs.inserted), bs.inserted)
	}
	return bs.inserted[0]
}

func TestCreateBackupRecordsManualKind(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	bs := newFakeBackupStore()
	svc := backupsSvc(fc, &backupRouter{}, bs)
	resp, err := svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if got := onlyInserted(t, bs); got.Kind != backup.KindManual || got.Reason != "" {
		t.Fatalf("kind/reason = %q/%q, want manual/''", got.Kind, got.Reason)
	}
	if resp.Kind != backup.KindManual {
		t.Fatalf("response kind = %q, want manual", resp.Kind)
	}
}

func TestVersionChangeSnapshotIsAPreopOfVersionChange(t *testing.T) {
	svc, _ := newVersionSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Type: "PAPER", Version: "1.20.6", AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.4"}); err != nil {
		t.Fatal(err)
	}
	got := onlyInserted(t, svc.backupStore.(*fakeBackupStore))
	if got.Kind != backup.KindPreop || got.Reason != backup.ReasonVersionChange {
		t.Fatalf("kind/reason = %q/%q, want preop/%s", got.Kind, got.Reason, backup.ReasonVersionChange)
	}
}

func TestReaperRecordsItsBackupAsReaped(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-31 * day)
	warnedAt := now.Add(-4 * day)
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: &warnedAt},
	}}
	fb := &fakeBackupStore{}
	svc := newReapSvc(fc, &fakeRouter{}, fb, &fakeReaperStore{fc: fc}, &fakeWaitlist{}, &fakeMailer{},
		&fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}, now)
	svc.ReapUnusedFreeServers(context.Background())
	if got := onlyInserted(t, fb); got.Kind != backup.KindReaped {
		t.Fatalf("kind = %q, want reaped", got.Kind)
	}
}

func TestAdoptedBackupsAreLabelledAdopted(t *testing.T) {
	now := time.Now()
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			return []cluster.BackupMeta{{ID: "orphan", ServerID: id, CreatedAtUnix: now.Add(-2 * time.Hour).Unix(), SizeBytes: 20}}, nil
		},
	}
	bs := newFakeBackupStore()
	if got := AdoptOrphanBackups(context.Background(), router, bs, neverBusyOrMoving, neverBusyOrMoving, now, []string{"srv1"}); got != 1 {
		t.Fatalf("adopted = %d, want 1", got)
	}
	if got := onlyInserted(t, bs); got.Kind != backup.KindAdopted {
		t.Fatalf("kind = %q, want adopted", got.Kind)
	}
}

func TestListBackupsCarriesKindAndReason(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	bs := &fakeBackupStore{list: []backup.Backup{
		{ID: "b2", ServerID: "s1", CreatedAt: time.Unix(2, 0), Kind: backup.KindPreop, Reason: backup.ReasonVersionChange},
		{ID: "b1", ServerID: "s1", CreatedAt: time.Unix(1, 0), Kind: backup.KindAuto},
	}}
	svc := backupsSvc(fc, &backupRouter{}, bs)
	resp, err := svc.ListBackups(ownerCtx("a"), &pb.ListBackupsRequest{Id: "s1"})
	if err != nil || len(resp.Backups) != 2 {
		t.Fatalf("ListBackups: %+v %v", resp, err)
	}
	if b := resp.Backups[0]; b.Kind != backup.KindPreop || b.Reason != backup.ReasonVersionChange {
		t.Fatalf("b2 kind/reason = %q/%q", b.Kind, b.Reason)
	}
	if b := resp.Backups[1]; b.Kind != backup.KindAuto || b.Reason != "" {
		t.Fatalf("b1 kind/reason = %q/%q", b.Kind, b.Reason)
	}
}
