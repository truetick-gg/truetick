package api

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// newestBackupRouter answers CreateBackup with a backup taken at `at` — newer
// than every seeded row — and records what the prune deletes (backupRouter).
type newestBackupRouter struct {
	backupRouter
	at time.Time
}

func (r *newestBackupRouter) CreateBackup(_ context.Context, serverID, _ string) (cluster.BackupMeta, error) {
	return cluster.BackupMeta{ID: "new", ServerID: serverID, CreatedAtUnix: r.at.Unix(), SizeBytes: 5}, nil
}

// R-N4 B3 (ADR-0102 §2): the prune after a backup keeps each kind in its own
// bucket. Under the old single pool of 7, this server's six manual backups and
// seven daily ones would have lost the six oldest rows whatever their kind —
// daily ones among them, pushed out by clicks on "Back up now".
func TestCreateAndRecordBackupPrunesEachKindInItsOwnBucket(t *testing.T) {
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	var list []backup.Backup
	for d := 0; d < 7; d++ {
		list = append(list, backup.Backup{ID: fmt.Sprintf("daily-%d", d), ServerID: "s1", CreatedAt: now.Add(-time.Duration(d)*24*time.Hour - time.Hour), Kind: backup.KindAuto})
	}
	for m := 1; m <= 5; m++ {
		list = append(list, backup.Backup{ID: fmt.Sprintf("manual-%d", m), ServerID: "s1", CreatedAt: now.Add(-time.Duration(m) * time.Minute), Kind: backup.KindManual})
	}
	bs := &fakeBackupStore{list: list}
	r := &newestBackupRouter{at: now}
	if _, err := CreateAndRecordBackup(context.Background(), r, bs, 7, nil, "s1", backup.KindManual, ""); err != nil {
		t.Fatal(err)
	}
	// Six manual rows now (the new one and manual-1…5): the 3 newest stay.
	want := []string{"manual-3", "manual-4", "manual-5"}
	for what, got := range map[string][]string{"node deletes": r.deletedBackupIDs, "row deletes": bs.deleted} {
		got = append([]string(nil), got...)
		sort.Strings(got)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %v, want %v (the daily backups are a bucket of their own)", what, got, want)
		}
	}
}

// ADR-0106: the prune after a backup also caps the automatic backups at 3× the
// server's disk quota, newest first. A 2048 MB server's disk tier is 10 GB, so
// its cap is 30 GB: of five 8 GB daily backups and the new one, the new one
// and the three newest fit, the two oldest go. An admin disk override sizes
// the cap like everything else.
func TestCreateAndRecordBackupCapsAutomaticBackupsBySize(t *testing.T) {
	const gib = int64(1) << 30
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	seed := func() []backup.Backup {
		var list []backup.Backup
		for d := 0; d < 5; d++ {
			list = append(list, backup.Backup{ID: fmt.Sprintf("daily-%d", d), ServerID: "s1", CreatedAt: now.Add(-time.Duration(d+1) * 24 * time.Hour), Kind: backup.KindAuto, SizeBytes: 8 * gib})
		}
		return list
	}
	for _, c := range []struct {
		name    string
		quotaMB int64
		want    []string
	}{
		{"disk tier", 0, []string{"daily-3", "daily-4"}},
		{"admin override 20 GB", 20480, nil}, // 60 GB cap: all 40 GB fit
	} {
		fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a", State: "hibernated", RamMB: 2048, DiskQuotaMB: c.quotaMB}}}
		bs := &fakeBackupStore{list: seed()}
		r := &newestBackupRouter{at: now}
		svc := backupsSvcWithRetention(fc, &r.backupRouter, bs, 7)
		svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 2048, DiskMB: 10240}, {RamMB: 16384, DiskMB: 51200}}, 10240)
		if _, err := CreateAndRecordBackup(context.Background(), r, bs, 7, svc.AutoBackupCap, "s1", backup.KindAuto, ""); err != nil {
			t.Fatal(err)
		}
		got := append([]string(nil), bs.deleted...)
		sort.Strings(got)
		if !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Fatalf("%s: rows deleted %v, want %v", c.name, got, c.want)
		}
	}
}

// A server the cache cannot read gets no cap: the counts alone decide, as
// before ADR-0106 — never a prune sized by a quota of 0.
func TestAutoBackupCapOfAnUnknownServerIsNone(t *testing.T) {
	svc := backupsSvcWithRetention(&fakeCache{m: map[string]store.Server{}}, &backupRouter{}, &fakeBackupStore{}, 7)
	svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 2048, DiskMB: 10240}}, 10240)
	if got := svc.AutoBackupCap(context.Background(), "gone"); got != 0 {
		t.Fatalf("cap = %d, want 0", got)
	}
}
