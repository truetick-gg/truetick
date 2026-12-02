package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	pb "mchost/internal/genpb/controlplane/v1"
)

// R-N4 B9, ADR-0102 §4: Keep. A kept backup is out of rotation and past no
// TTL, can't be deleted until unkept, counts toward the backup space whatever
// its kind; up to 3 a server, the account's owner only.

// newKeepFixture is newSnapshotFixture whose account a has an owner and a
// member acting as users, so the owner-only gate is really exercised
// (ownerCtx is owner-equivalent before any role is read).
func newKeepFixture(rows []backup.Backup) snapshotFixture {
	f := newSnapshotFixture(rows)
	f.svc.members = &fakeMembers{roles: map[string]map[string]string{"a": {"owner-u": "owner", "member-u": "member"}}}
	return f
}

var keepOwner = func() context.Context { return userCtx("a", "owner-u") }

func (f snapshotFixture) keep(ctx context.Context, backupID string, kept bool) (*pb.Backup, error) {
	return f.svc.SetBackupKept(ctx, &pb.SetBackupKeptRequest{Id: "s1", BackupId: backupID, Kept: &kept})
}

// row is s1's backup id as the store holds it now.
func (f snapshotFixture) row(t *testing.T, id string) backup.Backup {
	t.Helper()
	rows, _ := f.bs.ListBackups(context.Background(), "s1")
	for _, b := range rows {
		if b.ID == id {
			return b
		}
	}
	t.Fatalf("no row %s", id)
	return backup.Backup{}
}

// rowLockFree reports whether serverID's backup-row lock is free now: it is
// taken and let go at once if so; a held one is waited for 20 ms.
func rowLockFree(serverID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	unlock, err := backupRowLocks.lock(ctx, serverID)
	if err != nil {
		return false
	}
	unlock()
	return true
}

func TestKeepBackup(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib, 2*gib))
	before := time.Now()
	got, err := f.keep(keepOwner(), "auto-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetId() != "auto-1" || got.GetKeptAt() == nil || got.GetKeptAt().AsTime().Before(before.Add(-time.Second)) {
		t.Fatalf("answer %+v — want auto-1 with the time it was kept", got)
	}
	if f.row(t, "auto-1").PinnedAt == nil || f.row(t, "auto-0").PinnedAt != nil {
		t.Fatal("the store does not hold auto-1, and only auto-1, as kept")
	}
	if len(f.as.inserted) != 1 || f.as.inserted[0].Action != "backup.keep" || f.as.inserted[0].Detail != "1970-01-01 00:16 UTC" {
		t.Fatalf("activity log = %+v, want one backup.keep naming the backup by its time", f.as.inserted)
	}
	// Again: nothing changes, nothing is written.
	if _, err := f.keep(keepOwner(), "auto-1", true); err != nil {
		t.Fatal(err)
	}
	if f.bs.pins != 1 || len(f.as.inserted) != 1 {
		t.Fatalf("keeping a kept backup wrote %d rows and %d lines, want 1 and 1", f.bs.pins, len(f.as.inserted))
	}
	// The list says which is kept.
	list, err := f.svc.ListBackups(keepOwner(), &pb.ListBackupsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range list.Backups {
		if (b.GetKeptAt() != nil) != (b.GetId() == "auto-1") {
			t.Fatalf("listed %s with kept_at %v", b.GetId(), b.GetKeptAt())
		}
	}
}

func TestUnkeepBackup(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib))
	if _, err := f.keep(keepOwner(), "auto-0", true); err != nil {
		t.Fatal(err)
	}
	got, err := f.keep(keepOwner(), "auto-0", false)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetKeptAt() != nil || f.row(t, "auto-0").PinnedAt != nil {
		t.Fatal("unkept backup still kept")
	}
	if !f.as.hasAction("s1", "backup.unkeep") {
		t.Fatalf("activity log = %+v, want backup.unkeep", f.as.inserted)
	}
	// Unkeeping one not kept: nothing written.
	n := len(f.as.inserted)
	if _, err := f.keep(keepOwner(), "auto-0", false); err != nil || len(f.as.inserted) != n || f.bs.pins != 2 {
		t.Fatalf("unkeeping an unkept backup: err %v, lines %d→%d, writes %d", err, n, len(f.as.inserted), f.bs.pins)
	}
}

// The owner decides what outlives rotation: a member can neither keep nor
// unkeep, and is told so.
func TestKeepIsTheOwnersOnly(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib, 2*gib))
	if _, err := f.keep(keepOwner(), "auto-0", true); err != nil {
		t.Fatal(err)
	}
	pins, lines := f.bs.pins, len(f.as.inserted)
	member := userCtx("a", "member-u")
	for _, c := range []struct {
		id   string
		kept bool
	}{{"auto-1", true}, {"auto-0", false}} {
		_, err := f.keep(member, c.id, c.kept)
		if st := status.Convert(err); st.Code() != codes.PermissionDenied || st.Message() != "owner only" {
			t.Fatalf("member set %s kept=%v: got %v %q, want PermissionDenied owner only", c.id, c.kept, st.Code(), st.Message())
		}
	}
	if f.bs.pins != pins || len(f.as.inserted) != lines || f.row(t, "auto-0").PinnedAt == nil || f.row(t, "auto-1").PinnedAt != nil {
		t.Fatal("a member's refused Keep changed something")
	}
}

func TestKeepAtMostThree(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindManual, 1*gib, 1*gib, 1*gib, 1*gib))
	for _, id := range []string{"manual-0", "manual-1", "manual-2"} {
		if _, err := f.keep(keepOwner(), id, true); err != nil {
			t.Fatalf("keep %s: %v", id, err)
		}
	}
	_, err := f.keep(keepOwner(), "manual-3", true)
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != keptLimitText {
		t.Fatalf("a 4th keep: got %v %q, want %q", st.Code(), st.Message(), keptLimitText)
	}
	if f.row(t, "manual-3").PinnedAt != nil {
		t.Fatal("the refused 4th was kept")
	}
	if _, err := f.keep(keepOwner(), "manual-0", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.keep(keepOwner(), "manual-3", true); err != nil {
		t.Fatalf("a 3rd keep after an unkeep: %v", err)
	}
}

// A stale id, and another server's backup, are not found — and nothing is
// written for them.
func TestKeepABackupThatIsNotTheServers(t *testing.T) {
	rows := append(rowsOf(backup.KindAuto, 2*gib), backup.Backup{ID: "other", ServerID: "s2", CreatedAt: time.Unix(5, 0), SizeBytes: gib, Kind: backup.KindManual})
	f := newKeepFixture(rows)
	for _, id := range []string{"gone", "other"} {
		_, err := f.keep(keepOwner(), id, true)
		if status.Code(err) != codes.NotFound {
			t.Fatalf("keep %s: got %v, want NotFound", id, err)
		}
	}
	if f.bs.pins != 0 || len(f.as.inserted) != 0 {
		t.Fatalf("writes %d, lines %+v — want none", f.bs.pins, f.as.inserted)
	}
}

// Keeping a daily backup adds it to the backup space (it didn't count before):
// refused with the numbers when it would not fit, instead of the owner's next
// restore being refused. A kind that counts already never is.
func TestKeepADailyBackupThatWouldNotFit(t *testing.T) {
	rows := append(rowsOf(backup.KindManual, 25*gib), backup.Backup{ID: "daily", ServerID: "s1", CreatedAt: time.Unix(10, 0), SizeBytes: 6 * gib, Kind: backup.KindAuto})
	f := newKeepFixture(rows)
	_, err := f.keep(keepOwner(), "daily", true)
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "not enough backup space to keep this backup") ||
		!strings.Contains(st.Message(), "use 25.0 GB of the 30.0 GB") || !strings.Contains(st.Message(), "this one is 6.0 GB") ||
		!strings.Contains(st.Message(), "about 25.0 GB (the size of its newest backup) must stay free for the safety snapshot") {
		t.Fatalf("got %v %q, want the space refusal with the numbers", st.Code(), st.Message())
	}
	if f.row(t, "daily").PinnedAt != nil || f.bs.pins != 0 {
		t.Fatal("the refused keep was written")
	}
	if _, err := f.keep(keepOwner(), "manual-0", true); err != nil {
		t.Fatalf("keeping a manual backup, which counts already: %v", err)
	}
	// Nothing counted yet gets no exception (B9 delta review, M2): two 20 GB
	// daily backups on a 30 GB space — keeping one would leave the restore of
	// the other no room, where it passes now. Refused, and told to download it:
	// there is nothing counted to delete.
	g := newKeepFixture(rowsOf(backup.KindAuto, 20*gib, 20*gib))
	_, err = g.keep(keepOwner(), "auto-0", true)
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "it is 20.0 GB, and about 20.0 GB") ||
		!strings.Contains(st.Message(), "more than the 30.0 GB") || !strings.Contains(st.Message(), "download it to keep a copy instead") {
		t.Fatalf("keeping with nothing counted: got %v %q, want the download refusal", st.Code(), st.Message())
	}
	if err := g.restore("auto-1"); err != nil {
		t.Fatalf("the restore the refused Keep protects: %v", err)
	}
}

// The room kept free is the size of the newest backup, not of the one being
// kept (B9 delta review, M3): 20 GB of manual backups, an 8 GB newest daily,
// an old 3 GB daily to keep — 20 + 3 + 8 = 31 > 30.
func TestAKeepLeavesRoomTheSizeOfTheNewestBackup(t *testing.T) {
	rows := append(rowsOf(backup.KindManual, 10*gib, 10*gib),
		backup.Backup{ID: "new", ServerID: "s1", CreatedAt: time.Unix(2000, 0), SizeBytes: 8 * gib, Kind: backup.KindAuto},
		backup.Backup{ID: "old", ServerID: "s1", CreatedAt: time.Unix(10, 0), SizeBytes: 3 * gib, Kind: backup.KindAuto})
	f := newKeepFixture(rows)
	_, err := f.keep(keepOwner(), "old", true)
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "this one is 3.0 GB, and about 8.0 GB") {
		t.Fatalf("got %v %q, want the space refusal with 3 GB kept and 8 GB of room", st.Code(), st.Message())
	}
}

// A Keep leaves room for the safety snapshot a restore takes first: it is
// never what refuses the owner's next restore (B9 review, I1). 3 manual
// backups of 5 GB use 15 of the 30 GB; keeping a 5 GB daily one leaves room
// for a 5 GB snapshot twice (25, then 30 with the snapshot), the third time
// it would not (35).
func TestAKeepLeavesRoomForTheNextSnapshot(t *testing.T) {
	rows := rowsOf(backup.KindManual, 5*gib, 5*gib, 5*gib)
	for i := 0; i < 3; i++ {
		rows = append(rows, backup.Backup{ID: fmt.Sprintf("daily-%d", i), ServerID: "s1", CreatedAt: time.Unix(int64(900-i), 0), SizeBytes: 5 * gib, Kind: backup.KindAuto})
	}
	f := newKeepFixture(rows)
	for _, id := range []string{"daily-0", "daily-1"} {
		if _, err := f.keep(keepOwner(), id, true); err != nil {
			t.Fatalf("keep %s: %v", id, err)
		}
	}
	_, err := f.keep(keepOwner(), "daily-2", true)
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "must stay free for the safety snapshot") {
		t.Fatalf("a Keep leaving no room for a snapshot: got %v %q, want the space refusal", st.Code(), st.Message())
	}
	// What was kept still leaves the restore its snapshot.
	if err := f.restore("manual-2"); err != nil {
		t.Fatalf("restore after the Keeps that fit: %v", err)
	}
}

// kept is required: an empty body must not unkeep a backup by default.
func TestKeepNeedsKept(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib))
	if _, err := f.keep(keepOwner(), "auto-0", true); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.SetBackupKept(keepOwner(), &pb.SetBackupKeptRequest{Id: "s1", BackupId: "auto-0"})
	if st := status.Convert(err); st.Code() != codes.InvalidArgument || st.Message() != keptNeededText {
		t.Fatalf("no kept: got %v %q, want %q", st.Code(), st.Message(), keptNeededText)
	}
	if f.row(t, "auto-0").PinnedAt == nil || f.bs.pins != 1 {
		t.Fatal("a request without kept unkept the backup")
	}
}

// A kept daily backup counts toward the space the safety snapshots are
// checked against.
func TestAKeptDailyBackupCountsTowardTheSpace(t *testing.T) {
	rows := rowsOf(backup.KindAuto, 3*gib, 28*gib)
	at := time.Unix(1, 0)
	rows[1].PinnedAt = &at // 28 kept + a 3 GB snapshot > 30
	f := newKeepFixture(rows)
	st := status.Convert(f.restore("auto-0"))
	if st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "use 28.0 GB of the 30.0 GB") || !strings.Contains(st.Message(), "a kept one once the account's owner unkeeps it") {
		t.Fatalf("got %v %q, want the budget refusal counting the kept backup", st.Code(), st.Message())
	}
}

func TestDeleteRefusesAKeptBackup(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib, 2*gib))
	if _, err := f.keep(keepOwner(), "auto-1", true); err != nil {
		t.Fatal(err)
	}
	del := func() error {
		_, err := f.svc.DeleteBackup(userCtx("a", "member-u"), &pb.DeleteBackupRequest{Id: "s1", BackupId: "auto-1"})
		return err
	}
	if st := status.Convert(del()); st.Code() != codes.FailedPrecondition || st.Message() != keptDeleteText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), keptDeleteText)
	}
	if len(f.r.deletedBackupIDs) != 0 || f.as.hasAction("s1", "backup.delete") {
		t.Fatal("a kept backup's archive was asked to be deleted")
	}
	if _, err := f.keep(keepOwner(), "auto-1", false); err != nil {
		t.Fatal(err)
	}
	if err := del(); err != nil {
		t.Fatalf("delete after unkeep: %v", err)
	}
	if len(f.r.deletedBackupIDs) != 1 || f.r.deletedBackupIDs[0] != "auto-1" {
		t.Fatalf("deleted %v, want [auto-1]", f.r.deletedBackupIDs)
	}
}

// Only the kept backup is refused: its neighbours delete as before.
func TestDeleteAnUnkeptBackupBesideAKeptOne(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib, 2*gib))
	if _, err := f.keep(keepOwner(), "auto-1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.DeleteBackup(keepOwner(), &pb.DeleteBackupRequest{Id: "s1", BackupId: "auto-0"}); err != nil {
		t.Fatalf("delete the unkept one: %v", err)
	}
	if len(f.r.deletedBackupIDs) != 1 || f.r.deletedBackupIDs[0] != "auto-0" {
		t.Fatalf("deleted %v, want [auto-0]", f.r.deletedBackupIDs)
	}
}

// DeleteBackup checks and deletes — the archive and the row — under the
// server's backup-row lock: a Keep answered in between would otherwise be
// answered "kept" for a backup already gone.
func TestDeleteBackupHoldsTheRowLock(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib))
	pr := &probingRouter{snapshotRouter: f.r}
	f.svc.router = pr
	var free []string
	f.bs.onList = func(id string) {
		if rowLockFree(id) {
			free = append(free, "list")
		}
	}
	pr.onDelete = func(id string) {
		if rowLockFree(id) {
			free = append(free, "archive delete")
		}
	}
	f.bs.onDelete = func(string) {
		if rowLockFree("s1") {
			free = append(free, "row delete")
		}
	}
	if _, err := f.svc.DeleteBackup(keepOwner(), &pb.DeleteBackupRequest{Id: "s1", BackupId: "auto-0"}); err != nil {
		t.Fatal(err)
	}
	if len(free) != 0 {
		t.Fatalf("the lock was free during %v", free)
	}
	if len(f.bs.deleted) != 1 {
		t.Fatalf("rows deleted %v — the probe saw no delete", f.bs.deleted)
	}
}

// The retention prune holds the lock through its deletes, not only its read:
// a Keep answered between the two would otherwise be pruned after it.
func TestThePruneHoldsTheRowLockThroughItsDeletes(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindManual, 1, 1, 1))
	pr := &probingRouter{snapshotRouter: f.r}
	var free []string
	pr.onDelete = func(id string) {
		if rowLockFree(id) {
			free = append(free, "archive delete")
		}
	}
	f.bs.onDelete = func(string) {
		if rowLockFree("s1") {
			free = append(free, "row delete")
		}
	}
	if _, err := CreateAndRecordBackup(context.Background(), pr, f.bs, 7, nil, "s1", backup.KindManual, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.bs.deleted) != 1 || f.bs.deleted[0] != "manual-2" {
		t.Fatalf("pruned %v, want [manual-2]", f.bs.deleted)
	}
	if len(free) != 0 {
		t.Fatalf("the lock was free during %v", free)
	}
}

// A Keep writes under the lock it read under: two Keeps can't both pass the
// limit, and a prune can't delete between a Keep's read and its write.
func TestKeepHoldsTheRowLockThroughItsWrite(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib))
	free := false
	f.bs.onPin = func(id string) { free = rowLockFree(id) }
	if _, err := f.keep(keepOwner(), "auto-0", true); err != nil {
		t.Fatal(err)
	}
	if f.bs.pins != 1 || free {
		t.Fatalf("writes %d, lock free during the write %v", f.bs.pins, free)
	}
}

type probingRouter struct {
	*snapshotRouter
	onDelete func(serverID string)
}

func (r *probingRouter) DeleteBackup(ctx context.Context, serverID, backupID string) error {
	if r.onDelete != nil {
		r.onDelete(serverID)
	}
	return r.snapshotRouter.DeleteBackup(ctx, serverID, backupID)
}

// The retention prune reads and deletes under the server's backup-row lock: a
// Keep that lands while it works waits for it, and the owner is never told
// "kept" about a backup the prune then deletes. Here the Keep is asked while
// the prune has read the rows (the oldest of 4 manual backups is beyond the 3
// kept); it can't get the lock, and the prune deletes that backup.
func TestAKeepWaitsForThePrune(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindManual, 1, 1, 1))
	var keepErr error
	asked := false
	f.bs.onList = func(string) {
		if asked {
			return
		}
		asked = true
		ctx, cancel := context.WithTimeout(keepOwner(), 20*time.Millisecond)
		defer cancel()
		_, keepErr = f.keep(ctx, "manual-2", true)
	}
	if _, err := CreateAndRecordBackup(context.Background(), f.r, f.bs, 7, nil, "s1", backup.KindManual, ""); err != nil {
		t.Fatal(err)
	}
	if !asked {
		t.Fatal("the prune never read the rows")
	}
	if st := status.Convert(keepErr); st.Code() != codes.Unavailable || st.Message() != keepBusyText {
		t.Fatalf("the Keep during the prune: got %v %q — want it to wait for the prune", st.Code(), st.Message())
	}
	if len(f.r.deletedBackupIDs) != 1 || f.r.deletedBackupIDs[0] != "manual-2" || f.bs.pins != 0 {
		t.Fatalf("pruned %v, pins %d — want manual-2 pruned, never kept", f.r.deletedBackupIDs, f.bs.pins)
	}
}

// Two Keeps at once can't both pass the limit: the second waits for the first.
func TestKeepsAtOnceDoNotPassTheLimit(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindManual, 1, 1, 1, 1))
	for _, id := range []string{"manual-0", "manual-1"} {
		if _, err := f.keep(keepOwner(), id, true); err != nil {
			t.Fatal(err)
		}
	}
	var secondErr error
	asked := false
	f.bs.onList = func(string) {
		if asked {
			return
		}
		asked = true
		ctx, cancel := context.WithTimeout(keepOwner(), 20*time.Millisecond)
		defer cancel()
		_, secondErr = f.keep(ctx, "manual-3", true)
	}
	if _, err := f.keep(keepOwner(), "manual-2", true); err != nil {
		t.Fatal(err)
	}
	if status.Code(secondErr) != codes.Unavailable {
		t.Fatalf("the Keep asked during another: %v — want it to wait", secondErr)
	}
	kept := 0
	rows, _ := f.bs.ListBackups(context.Background(), "s1")
	for _, b := range rows {
		if b.PinnedAt != nil {
			kept++
		}
	}
	if kept != 3 {
		t.Fatalf("%d kept, want 3", kept)
	}
}

// A store failure on the write is an internal error, not "kept".
func TestKeepWhenTheStoreFails(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindAuto, 2*gib))
	f.bs.pinErr = errors.New("connection reset")
	if _, err := f.keep(keepOwner(), "auto-0", true); status.Code(err) != codes.Internal {
		t.Fatalf("got %v, want Internal", err)
	}
	if len(f.as.inserted) != 0 {
		t.Fatalf("activity log = %+v — nothing was kept", f.as.inserted)
	}
}

// The TTL janitor leaves a snapshot the owner kept after its list, and one
// that belongs to another server now (a rename moved it), and reads and
// deletes — the archive and the row — under the server's backup-row lock.
func TestSnapshotJanitorLeavesASnapshotKeptSinceItsList(t *testing.T) {
	st := &janitorStore{
		expired:   []backup.Backup{{ID: "kept", ServerID: "s1"}, {ID: "moved", ServerID: "s3"}, {ID: "done", ServerID: "s2"}},
		keptSince: map[string]bool{"kept": true},
		serverNow: map[string]string{"moved": "s9"},
	}
	r := &janitorRouter{}
	var free []string
	st.onGet = func(id string) {
		if rowLockFree(id) {
			free = append(free, "read "+id)
		}
	}
	r.onDelete = func(id string) {
		if rowLockFree(id) {
			free = append(free, "archive delete "+id)
		}
	}
	st.onDelete = func(id string) {
		if rowLockFree("s2") {
			free = append(free, "row delete "+id)
		}
	}
	n := DeleteExpiredSnapshots(context.Background(), r, st, newOpGuard().TryAcquire, nil, time.Now())
	if n != 1 || len(st.deleted) != 1 || st.deleted[0] != "done" || len(r.asked) != 1 || r.asked[0] != "done" {
		t.Fatalf("removed %d, rows %v, nodes asked %v — want only done", n, st.deleted, r.asked)
	}
	if len(free) != 0 {
		t.Fatalf("the lock was free during %v", free)
	}
}

func TestKeyedLocks(t *testing.T) {
	k := &keyedLocks{locks: map[string]*keyedLock{}}
	ctx := context.Background()
	unlockA, err := k.lock(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	// Another key is not held up.
	unlockB, err := k.lock(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	unlockB()
	// The same key waits, and gives up with its context.
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err := k.lock(short, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second lock of a held key: %v, want the context's end", err)
	}
	// A waiter gets it once it is let go.
	got := make(chan func(), 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		u, err := k.lock(ctx, "a")
		if err != nil {
			t.Error(err)
			return
		}
		got <- u
	}()
	select {
	case <-got:
		t.Fatal("the waiter got a held lock")
	case <-time.After(20 * time.Millisecond):
	}
	unlockA()
	unlockA() // twice is safe
	u := <-got
	wg.Wait()
	u()
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.locks) != 0 {
		t.Fatalf("%d entries left — an unused key must not stay", len(k.locks))
	}
}

// A context already ended is never handed the lock, even on a free key where
// the select could pick either ready case (B9 review, M12): the caller would
// go on as if it held a lock its context says to give up.
func TestKeyedLocksWithAnEndedContext(t *testing.T) {
	k := &keyedLocks{locks: map[string]*keyedLock{}}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 64; i++ {
		if unlock, err := k.lock(ended, "a"); err == nil {
			unlock()
			t.Fatalf("try %d: an ended context got the lock", i)
		}
	}
	// Bounded: a refusal that kept the key held must fail here, not hang.
	live, cancelLive := context.WithTimeout(context.Background(), time.Second)
	defer cancelLive()
	unlock, err := k.lock(live, "a")
	if err != nil {
		t.Fatalf("the key stayed held after the refusals: %v", err)
	}
	unlock()
	if len(k.locks) != 0 {
		t.Fatalf("%d entries left", len(k.locks))
	}
}

// holdRowLock takes serverID's backup-row lock for the test and shortens
// backupRowLockWait, both undone at cleanup.
func holdRowLock(t *testing.T, serverID string) {
	t.Helper()
	unlock, err := backupRowLocks.lock(context.Background(), serverID)
	if err != nil {
		t.Fatal(err)
	}
	was := backupRowLockWait
	backupRowLockWait = 20 * time.Millisecond
	t.Cleanup(func() { backupRowLockWait = was; unlock() })
}

// within fails the test when fn has not returned in 5 s: a wait that is not
// bounded would hang the suite instead.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s still waiting for the backup-row lock after 5 s", what)
	}
}

// A prune whose server's rows are held longer than backupRowLockWait skips —
// the next backup prunes — instead of holding the hourly pass (B9 review, M7).
func TestAPruneGivesUpOnAHeldLock(t *testing.T) {
	f := newKeepFixture(rowsOf(backup.KindManual, 1, 1, 1))
	holdRowLock(t, "s1")
	within(t, "the prune", func() {
		if _, err := CreateAndRecordBackup(context.Background(), f.r, f.bs, 7, nil, "s1", backup.KindManual, ""); err != nil {
			t.Error(err)
		}
	})
	if len(f.r.deletedBackupIDs) != 0 || len(f.bs.deleted) != 0 {
		t.Fatalf("pruned %v / %v without the lock", f.r.deletedBackupIDs, f.bs.deleted)
	}
}

// The janitor gives up on a held lock the same way, and does not wait again
// for the server's next snapshot in the same pass.
func TestTheJanitorGivesUpOnAHeldLock(t *testing.T) {
	st := &janitorStore{expired: []backup.Backup{{ID: "a", ServerID: "s1"}, {ID: "b", ServerID: "s1"}, {ID: "c", ServerID: "s2"}}}
	r := &janitorRouter{}
	holdRowLock(t, "s1")
	guard := newOpGuard()
	tries := map[string]int{}
	try := func(id string) (func(), bool) { tries[id]++; return guard.TryAcquire(id) }
	var n int
	within(t, "the janitor", func() { n = DeleteExpiredSnapshots(context.Background(), r, st, try, nil, time.Now()) })
	if n != 1 || len(r.asked) != 1 || r.asked[0] != "c" {
		t.Fatalf("removed %d, nodes asked %v — want only s2's", n, r.asked)
	}
	if tries["s1"] != 1 {
		t.Fatalf("s1 tried %d times — its second snapshot waited for the held lock again", tries["s1"])
	}
}

// DeleteBackup deletes only one of this server's own rows: an id that is not
// among them is not found without asking the node, and no row goes by it.
func TestDeleteBackupOfAnotherServer(t *testing.T) {
	rows := append(rowsOf(backup.KindAuto, 2*gib), backup.Backup{ID: "theirs", ServerID: "s2", CreatedAt: time.Unix(5, 0), SizeBytes: gib, Kind: backup.KindManual})
	f := newKeepFixture(rows)
	for _, id := range []string{"theirs", "gone"} {
		_, err := f.svc.DeleteBackup(keepOwner(), &pb.DeleteBackupRequest{Id: "s1", BackupId: id})
		if st := status.Convert(err); st.Code() != codes.NotFound || st.Message() != "delete backup: backup not found" {
			t.Fatalf("delete %s: got %v %q, want NotFound", id, st.Code(), st.Message())
		}
	}
	if len(f.r.deletedBackupIDs) != 0 || len(f.bs.deleted) != 0 {
		t.Fatalf("node asked %v, rows deleted %v — want none", f.r.deletedBackupIDs, f.bs.deleted)
	}
}
