package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"mchost/internal/backup"
	"mchost/internal/cluster"
)

// neverBusyOrMoving is the not-skipped predicate shared by the tests below
// that don't exercise the busy/moving skip paths themselves.
func neverBusyOrMoving(string) bool { return false }

func TestAdoptOrphanBackupsInsertsMissingRows(t *testing.T) {
	now := time.Now()
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			return []cluster.BackupMeta{
				{ID: "known", ServerID: id, CreatedAtUnix: now.Add(-2 * time.Hour).Unix(), SizeBytes: 10},
				{ID: "orphan", ServerID: id, CreatedAtUnix: now.Add(-2 * time.Hour).Unix(), SizeBytes: 20},
			}, nil
		},
	}
	bs := newFakeBackupStore()
	_ = bs.InsertBackup(context.Background(), backup.Backup{ID: "known", ServerID: "srv1"})

	got := AdoptOrphanBackups(context.Background(), router, bs, neverBusyOrMoving, neverBusyOrMoving, now, []string{"srv1"})
	if got != 1 {
		t.Fatalf("adopted = %d, want 1", got)
	}
	rows := bs.rows("srv1") // same helper Task 3's tests use
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	if len(ids) != 2 || !slices.Contains(ids, "orphan") {
		t.Fatalf("rows = %v, want known + orphan", ids)
	}
}

func TestAdoptOrphanBackupsSkipsFreshFiles(t *testing.T) {
	now := time.Now()
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			// Younger than the op ceiling: may still be being written.
			return []cluster.BackupMeta{{ID: "inflight", ServerID: id, CreatedAtUnix: now.Add(-5 * time.Minute).Unix()}}, nil
		},
	}
	bs := newFakeBackupStore()
	if got := AdoptOrphanBackups(context.Background(), router, bs, neverBusyOrMoving, neverBusyOrMoving, now, []string{"srv1"}); got != 0 {
		t.Fatalf("adopted = %d, want 0 — a file younger than the op ceiling must not be adopted", got)
	}
}

func TestAdoptOrphanBackupsSkipsBusyServers(t *testing.T) {
	now := time.Now()
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			return []cluster.BackupMeta{{ID: "old", ServerID: id, CreatedAtUnix: now.Add(-3 * time.Hour).Unix()}}, nil
		},
	}
	bs := newFakeBackupStore()
	if got := AdoptOrphanBackups(context.Background(), router, bs, func(string) bool { return true }, neverBusyOrMoving, now, []string{"srv1"}); got != 0 {
		t.Fatalf("adopted = %d, want 0 — a server with an operation in flight must be skipped", got)
	}
}

// TestAdoptOrphanBackupsSkipsMovingServers is the sibling of
// TestAdoptOrphanBackupsSkipsBusyServers for the OTHER reason a server must
// not be touched mid-flight: a node move. servermove never touches opGuard,
// so busy() alone is always false during a MigrateServer run — without its
// own moving check, this function would read the SOURCE node's disk (routing
// by serverID, same as runBackupSweep) and insert a central row for an
// archive that Move's DeprovisionOn deletes right after the flip, leaving a
// panel entry with nothing behind it (2026-08-05 review finding).
func TestAdoptOrphanBackupsSkipsMovingServers(t *testing.T) {
	now := time.Now()
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			return []cluster.BackupMeta{{ID: "old", ServerID: id, CreatedAtUnix: now.Add(-3 * time.Hour).Unix()}}, nil
		},
	}
	bs := newFakeBackupStore()
	moving := func(string) bool { return true }
	if got := AdoptOrphanBackups(context.Background(), router, bs, neverBusyOrMoving, moving, now, []string{"srv1"}); got != 0 {
		t.Fatalf("adopted = %d, want 0 — a server mid node-move must be skipped", got)
	}
}

// A labelled archive with no row is a safety snapshot whose row was lost (its
// operation failed at the insert, or the process died between the two): it is
// adopted as a snapshot — dated when found, not by the label's 1970, kept 72
// hours — not as a Recovered backup kept by rotation (ADR-0102 §6, R-N4 B6).
func TestAdoptOrphanBackupsTakesALabelledArchiveAsASnapshot(t *testing.T) {
	now := time.Now()
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			return []cluster.BackupMeta{{ID: "lost-snap", ServerID: id, CreatedAtUnix: backup.SnapshotMtime.Unix(), SizeBytes: 20}}, nil
		},
	}
	bs := newFakeBackupStore()
	if got := AdoptOrphanBackups(context.Background(), router, bs, neverBusyOrMoving, neverBusyOrMoving, now, []string{"srv1"}); got != 1 {
		t.Fatalf("adopted = %d, want 1", got)
	}
	rows := bs.rows("srv1")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the snapshot", rows)
	}
	r := rows[0]
	if r.Kind != backup.KindPreop || !r.CreatedAt.Equal(now) || r.ExpiresAt == nil || !r.ExpiresAt.Equal(now.Add(backup.PreopTTL)) {
		t.Fatalf("row = %+v, want kind preop, created now, expiring in 72 hours", r)
	}
}

// Without the age gate for a labelled archive, the busy check right before
// the insert is what keeps adoption off a snapshot whose operation is still
// between its archive and its row.
func TestAdoptOrphanBackupsRechecksBusyBeforeTheInsert(t *testing.T) {
	now := time.Now()
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			return []cluster.BackupMeta{{ID: "fresh-snap", ServerID: id, CreatedAtUnix: backup.SnapshotMtime.Unix()}}, nil
		},
	}
	checks := 0
	busySinceTheFirstCheck := func(string) bool { checks++; return checks > 1 }
	bs := newFakeBackupStore()
	if got := AdoptOrphanBackups(context.Background(), router, bs, busySinceTheFirstCheck, neverBusyOrMoving, now, []string{"srv1"}); got != 0 {
		t.Fatalf("adopted = %d, want 0 — an operation started after the first check", got)
	}
	if rows := bs.rows("srv1"); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none", rows)
	}
}

// While the node remembers a lost snapshot it names it by kind, with its real
// time: adopted as a snapshot of that time, kept 72 hours from when it was
// found — by this clock, not the node's, and never already expired — and,
// like any archive with a real time, only once it is older than the operation
// ceiling (R-N4 B6 reviews).
func TestAdoptOrphanBackupsTakesASnapshotTheNodeNamesWithItsTime(t *testing.T) {
	now := time.Now()
	taken := now.Add(-2 * time.Hour).Truncate(time.Second)
	router := &fakeRouter{
		listBackups: func(_ context.Context, id string) ([]cluster.BackupMeta, error) {
			return []cluster.BackupMeta{
				{ID: "lost-snap", ServerID: id, CreatedAtUnix: taken.Unix(), Kind: backup.KindPreop},
				{ID: "fresh-snap", ServerID: id, CreatedAtUnix: now.Add(-5 * time.Minute).Unix(), Kind: backup.KindPreop},
			}, nil
		},
	}
	bs := newFakeBackupStore()
	if got := AdoptOrphanBackups(context.Background(), router, bs, neverBusyOrMoving, neverBusyOrMoving, now, []string{"srv1"}); got != 1 {
		t.Fatalf("adopted = %d, want 1 — the fresh one may still be in flight", got)
	}
	r := bs.rows("srv1")[0]
	if r.ID != "lost-snap" || r.Kind != backup.KindPreop || !r.CreatedAt.Equal(taken) || r.ExpiresAt == nil || !r.ExpiresAt.Equal(now.Add(backup.PreopTTL)) {
		t.Fatalf("row = %+v, want lost-snap as a snapshot taken %v, expiring 72 hours after it was found", r, taken)
	}
}
