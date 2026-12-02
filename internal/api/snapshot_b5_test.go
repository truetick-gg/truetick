package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// R-N4 B4+B5 (ADR-0102 §5): a restore takes a safety snapshot of the files it
// replaces — kept 72 hours outside rotation, so the restore can be undone —
// and refuses, before it starts, when that snapshot would not fit in the
// server's backup space: 3× its disk, counting what the owner controls (the
// automatic daily and weekly backups don't count). No snapshot, no restore —
// unless the server has no data directory on its node, so nothing to save.

// snapshotRouter records the order of the calls a restore makes.
type snapshotRouter struct {
	backupRouter
	calls      []string
	createErr  error
	restoreErr error
	snapAt     time.Time
	// createDelay is how long the snapshot takes; snapDoneAt is when it
	// returned, restoreDeadline the deadline the restore was given.
	createDelay     time.Duration
	onCreate        func() // runs while the snapshot is being taken
	snapKind        string // the kind the snapshot's CreateBackup carried to the node
	snapDoneAt      time.Time
	restoreDeadline time.Time
	// ctl is asked at each call whether the lifecycle lock is held.
	ctl      *insideCtl
	unlocked []string // calls made outside the lock
}

func (r *snapshotRouter) note(call string) {
	r.calls = append(r.calls, call)
	if r.ctl != nil && !r.ctl.inside {
		r.unlocked = append(r.unlocked, call)
	}
}

func (r *snapshotRouter) CreateBackup(_ context.Context, serverID, kind string) (cluster.BackupMeta, error) {
	r.note("snapshot")
	r.snapKind = kind
	if r.onCreate != nil {
		r.onCreate()
	}
	time.Sleep(r.createDelay)
	r.snapDoneAt = time.Now()
	if r.createErr != nil {
		return cluster.BackupMeta{}, r.createErr
	}
	return cluster.BackupMeta{ID: "snap", ServerID: serverID, CreatedAtUnix: r.snapAt.Unix(), SizeBytes: 1 << 30}, nil
}

func (r *snapshotRouter) RestoreBackup(ctx context.Context, serverID, backupID string) error {
	r.note("restore " + backupID)
	r.restoreDeadline, _ = ctx.Deadline()
	return r.restoreErr
}

// insideCtl knows whether an operation is inside the lifecycle lock, and can
// change the server's row as the lock is entered.
type insideCtl struct {
	fakeCtl
	inside bool
	onLock func()
}

func (c *insideCtl) WithServerLock(id string, fn func() error) error {
	if c.onLock != nil {
		c.onLock()
	}
	c.inside = true
	defer func() { c.inside = false }()
	return fn()
}

const gib = int64(1) << 30

type snapshotFixture struct {
	svc *Service
	r   *snapshotRouter
	bs  *fakeBackupStore
	as  *fakeAuditStore
	fc  *fakeCache
	ctl *insideCtl
	// routeRow is the row a world import's route read before the upload
	// (R-N4 B7b; newImportFixture sets it).
	routeRow store.Server
}

// newSnapshotFixture: server s1 of account a, 2 GB RAM → a 10 GB disk → 30 GB
// of backup space, holding the given backups.
func newSnapshotFixture(rows []backup.Backup) snapshotFixture {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a", State: "hibernated", RamMB: 2048, Type: "PAPER", Version: "1.21.11"}}}
	ctl := &insideCtl{}
	r := &snapshotRouter{snapAt: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC), ctl: ctl}
	bs := &fakeBackupStore{list: rows}
	svc := backupsSvcWithRetention(fc, &r.backupRouter, bs, 7)
	svc.router, svc.ctl = r, ctl
	svc.SetDiskQuota(lifecycle.DiskTiers{{RamMB: 2048, DiskMB: 10240}, {RamMB: 16384, DiskMB: 51200}}, 10240)
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)
	return snapshotFixture{svc: svc, r: r, bs: bs, as: as, fc: fc, ctl: ctl}
}

// rowsOf is one server's backups of kind, newest first, the given sizes.
func rowsOf(kind string, sizes ...int64) []backup.Backup {
	var out []backup.Backup
	for i, sz := range sizes {
		out = append(out, backup.Backup{ID: fmt.Sprintf("%s-%d", kind, i), ServerID: "s1", CreatedAt: time.Unix(int64(1000-i), 0), SizeBytes: sz, Kind: kind})
	}
	return out
}

func (f snapshotFixture) restore(backupID string) error {
	_, err := f.svc.RestoreBackup(ownerCtx("a"), &pb.RestoreBackupRequest{Id: "s1", BackupId: backupID})
	return err
}

func TestRestoreTakesASafetySnapshotFirst(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib, 2*gib))
	before := time.Now()
	if err := f.restore("auto-1"); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if want := []string{"snapshot", "restore auto-1"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v — the snapshot of the current files comes first", f.r.calls, want)
	}
	if len(f.r.unlocked) != 0 {
		t.Fatalf("%v ran outside the lifecycle lock — a wake could boot the server between them", f.r.unlocked)
	}
	var snap *backup.Backup
	for i := range f.bs.inserted {
		if f.bs.inserted[i].ID == "snap" {
			snap = &f.bs.inserted[i]
		}
	}
	if snap == nil || snap.Kind != backup.KindPreop || snap.Reason != backup.ReasonRestore {
		t.Fatalf("snapshot row = %+v, want kind preop, reason restore", snap)
	}
	// 72 hours by this process's clock, the one the janitor compares against.
	if snap.ExpiresAt == nil || snap.ExpiresAt.Before(before.Add(72*time.Hour)) || snap.ExpiresAt.After(after.Add(72*time.Hour)) {
		t.Fatalf("snapshot expires at %v, want 72 hours from now", snap.ExpiresAt)
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard stayed held after the restore")
	}
}

// 28 GB of manual backups + a 3 GB snapshot > 30 GB of space: refused before
// anything is touched, with the numbers, and the guard is let go.
func TestRestoreRefusedWhenTheSnapshotWouldNotFit(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindManual, 3*gib, 25*gib))
	st := status.Convert(f.restore("manual-1"))
	if st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "not enough backup space") ||
		!strings.Contains(st.Message(), "use 28.0 GB of the 30.0 GB") || !strings.Contains(st.Message(), "about 3.0 GB") {
		t.Fatalf("got %v %q, want the budget refusal with the numbers", st.Code(), st.Message())
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("calls = %v — a refused restore touches nothing", f.r.calls)
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard stayed held after the refusal")
	}
}

// The automatic daily and weekly backups are the platform's own retention and
// don't count (the founder's call on the B4+B5 review): a 16 GB server whose
// 15 GB world fills 11 automatic slots (165 GB, over its 150 GB) still gets
// its restore. Legacy rows are automatic too.
func TestAutomaticBackupsDoNotCountAgainstTheBudget(t *testing.T) {
	sizes := make([]int64, 11)
	for i := range sizes {
		sizes[i] = 15 * gib
	}
	f := newSnapshotFixture(rowsOf(backup.KindAuto, sizes...))
	srv := f.fc.m["s1"]
	srv.RamMB = 16384
	f.fc.m["s1"] = srv
	if err := f.restore("auto-3"); err != nil {
		t.Fatalf("refused on automatic backups alone: %v", err)
	}
	f = newSnapshotFixture(rowsOf(backup.KindLegacy, 20*gib, 20*gib))
	if err := f.restore("legacy-1"); err != nil {
		t.Fatalf("refused on legacy backups alone: %v", err)
	}
}

// With nothing counted, deleting cannot make room: the one snapshot goes ahead
// even when it is larger than the whole budget — a world grown past its disk,
// a RAM downgrade (B4+B5 delta review, M2).
func TestOneSnapshotLargerThanTheBudgetWhenNothingCounts(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 35*gib))
	if err := f.restore("auto-0"); err != nil {
		t.Fatalf("refused with nothing to delete: %v", err)
	}
}

// The backup being restored is no room to make: when it is the only thing
// counted, its snapshot goes ahead whatever the size — deleting it would
// defeat the restore (second B4+B5 delta review, M4). Restoring another
// backup, deleting that one does make room, so the refusal stands.
func TestTheBackupBeingRestoredIsNoRoomToMake(t *testing.T) {
	rows := []backup.Backup{
		{ID: "auto-new", ServerID: "s1", CreatedAt: time.Unix(2000, 0), SizeBytes: 16 * gib, Kind: backup.KindAuto},
		{ID: "manual-old", ServerID: "s1", CreatedAt: time.Unix(1000, 0), SizeBytes: 16 * gib, Kind: backup.KindManual},
	}
	f := newSnapshotFixture(rows) // 16 counted + a 16 GB snapshot > 30
	if err := f.restore("manual-old"); err != nil {
		t.Fatalf("restoring the only counted backup was refused: %v", err)
	}
	f = newSnapshotFixture(rows)
	if st := status.Convert(f.restore("auto-new")); st.Code() != codes.FailedPrecondition {
		t.Fatalf("got %v %q — the manual backup can be deleted to make room", st.Code(), st.Message())
	}
}

// Which kinds are the owner's to delete, and so count (the founder's call on
// the B4+B5 review). A kind this build does not know counts: space it cannot
// account for is not free.
func TestWhichKindsCountAgainstTheBudget(t *testing.T) {
	for kind, want := range map[string]bool{
		backup.KindAuto: false, backup.KindLegacy: false, "": false,
		backup.KindManual: true, backup.KindScheduled: true, backup.KindAdopted: true,
		backup.KindPreop: true, backup.KindReaped: true, "a-later-kind": true,
	} {
		if got := countsAgainstBudget(kind); got != want {
			t.Errorf("countsAgainstBudget(%q) = %v, want %v", kind, got, want)
		}
	}
}

// Snapshots taken before earlier operations do count: they are space the
// owner's operations made.
func TestSnapshotsCountAgainstTheBudget(t *testing.T) {
	rows := append(rowsOf(backup.KindManual, 3*gib), backup.Backup{ID: "older-snap", ServerID: "s1", CreatedAt: time.Unix(10, 0), SizeBytes: 26 * gib, Kind: backup.KindPreop, Reason: backup.ReasonRestore})
	f := newSnapshotFixture(rows)
	if st := status.Convert(f.restore("manual-0")); st.Code() != codes.FailedPrecondition {
		t.Fatalf("got %v %q — 29 GB used + 3 GB is over 30 GB", st.Code(), st.Message())
	}
}

// Exactly full is still room: used + estimate == budget fits.
func TestTheBudgetBoundaryFits(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindManual, 3*gib, 24*gib)) // 27 + 3 = 30
	if err := f.restore("manual-1"); err != nil {
		t.Fatalf("refused at exactly the budget: %v", err)
	}
}

// An admin's disk override wins over the RAM tier, as everywhere else.
func TestTheBudgetFollowsTheAdminDiskOverride(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindManual, 5*gib, 40*gib)) // 45 GB: over 30, under 60
	srv := f.fc.m["s1"]
	srv.DiskQuotaMB = 20480
	f.fc.m["s1"] = srv
	if err := f.restore("manual-1"); err != nil {
		t.Fatalf("refused under a 60 GB budget from a 20 GB override: %v", err)
	}
}

// No snapshot, no restore: the files stay as they were, and since the refusal
// can land after the panel already said "Restore started", it is written to
// the server's activity log — once. Only the node's exact "no data directory"
// answer lets a restore go ahead without its snapshot: another
// FailedPrecondition, or that text under another code, is a failure like any
// other (B4+B5 delta review, I1).
func TestRestoreNotDoneWhenTheSnapshotFails(t *testing.T) {
	for name, createErr := range map[string]error{
		"a failure":              errors.New("node disk full"),
		"another precondition":   status.Error(codes.FailedPrecondition, "create backup s1: container mc-s1 is running — stop the server first"),
		"the text, another code": status.Error(codes.Internal, backup.ErrNoData.Error()),
	} {
		f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
		f.r.createErr = createErr
		err := f.restore("auto-0")
		if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != restoreSnapshotFailedText {
			t.Fatalf("%s: got %v %q, want %q", name, st.Code(), st.Message(), restoreSnapshotFailedText)
		}
		for _, c := range f.r.calls {
			if strings.HasPrefix(c, "restore") {
				t.Fatalf("%s: calls = %v — restored without a safety snapshot", name, f.r.calls)
			}
		}
		if !f.as.hasAction("s1", "backup.restore_refused") || f.as.hasAction("s1", "backup.restore_failed") || f.as.hasAction("s1", "backup.restore_without_snapshot") {
			t.Fatalf("%s: want exactly one activity-log line, backup.restore_refused", name)
		}
	}
}

// A server with no data directory has nothing to save: refusing would leave it
// with no way back to any backup (before B5 the restore recreated the
// directory). It is restored without a snapshot, and the log says so — from
// the local node (the bare error) and from an agent node (the status).
func TestRestoreWithoutASnapshotWhenTheServerHasNoFiles(t *testing.T) {
	for name, noData := range map[string]error{
		"local": fmt.Errorf("%w: s1", backup.ErrNoData),
		"agent": status.Error(codes.FailedPrecondition, backup.ErrNoData.Error()),
	} {
		f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
		f.r.createErr = noData
		if err := f.restore("auto-0"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := []string{"snapshot", "restore auto-0"}; !reflect.DeepEqual(f.r.calls, want) {
			t.Fatalf("%s: calls = %v, want %v", name, f.r.calls, want)
		}
		if !f.as.hasAction("s1", "backup.restore_without_snapshot") {
			t.Fatalf("%s: restoring without a snapshot is not in the activity log", name)
		}
	}
}

// A restore that fails after its snapshot is in the activity log with the
// reason — past the handoff the panel already said "Restore started", and the
// fresh "Before restore" row would make it look finished. The snapshot stays.
func TestRestoreFailureAfterTheSnapshotIsInTheActivityLog(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.restoreErr = errors.New("extract failed")
	if err := f.restore("auto-0"); err == nil {
		t.Fatal("want the restore's failure")
	}
	if !f.as.hasAction("s1", "backup.restore_failed") {
		t.Fatal("the failed restore is not in the activity log")
	}
	if len(f.bs.deleted) != 0 {
		t.Fatalf("rows deleted %v after a failed restore — the snapshot and the backup both stay", f.bs.deleted)
	}
}

// The node had room for the snapshot but not for the restore's extraction
// (backup.ErrLowDisk): the world is untouched, so the snapshot of it is
// removed again rather than holding a full world's size on a full disk for 72
// hours (eu-2, 2026-10-16). The owner is told why, and that it was removed.
func TestRestoreRefusedForDiskDropsItsSnapshot(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.restoreErr = status.Error(codes.ResourceExhausted, backup.ErrLowDisk.Error()+": restoring s1")
	err := f.restore("auto-0")
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), lowDiskText) || !strings.Contains(st.Message(), "removed again") {
		t.Fatalf("got %v %q", st.Code(), st.Message())
	}
	if !reflect.DeepEqual(f.r.backupRouter.deletedBackupIDs, []string{"snap"}) || !slices.Contains(f.bs.deleted, "snap") {
		t.Fatalf("snapshot not removed: node deletes %v, rows deleted %v", f.r.backupRouter.deletedBackupIDs, f.bs.deleted)
	}
	if slices.Contains(f.bs.deleted, "auto-0") {
		t.Fatal("the backup being restored was deleted")
	}
	if !f.as.hasAction("s1", "backup.restore_refused") || f.as.hasAction("s1", "backup.restore_failed") {
		t.Fatal("want exactly one activity-log line, backup.restore_refused")
	}
}

// The other operations' safety snapshot refused for disk says why, not "try
// again" — a retry meets the same disk.
func TestSnapshotRefusedForDiskSaysWhy(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.createErr = status.Error(codes.ResourceExhausted, backup.ErrLowDisk.Error()+": the archive of s1")
	if st := status.Convert(f.restore("auto-0")); st.Code() != codes.FailedPrecondition || st.Message() != snapshotLowDiskText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), snapshotLowDiskText)
	}
}

// The restore gets its own backupOpTimeout, fresh after the snapshot: on a
// large world the snapshot alone can take much of it (B4+B5 delta review, M5).
func TestRestoreGetsAFreshDeadlineAfterTheSnapshot(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.createDelay = 20 * time.Millisecond
	if err := f.restore("auto-0"); err != nil {
		t.Fatal(err)
	}
	if want := f.r.snapDoneAt.Add(f.svc.backupOpTimeout); f.r.restoreDeadline.Before(want) {
		t.Fatalf("the restore's deadline %v is before %v — it got what the snapshot left of one", f.r.restoreDeadline, want)
	}
}

// A restore the node answers NotFound keeps every row: on an agent node that
// answer is not always "the archive is gone" — a missing backup root, a stat
// error, an archive under a stale directory all read the same (second B4+B5
// delta review, M1). The owner is told "backup not found"; the snapshot stays.
func TestRestoreNotFoundKeepsTheRows(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindManual, 2*gib))
	f.r.restoreErr = status.Error(codes.NotFound, "restore backup s1/manual-0: backup not found")
	if st := status.Convert(f.restore("manual-0")); st.Code() != codes.NotFound || st.Message() != "restore: backup not found" {
		t.Fatalf("got %v %q, want NotFound \"restore: backup not found\"", st.Code(), st.Message())
	}
	if len(f.bs.deleted) != 0 {
		t.Fatalf("rows deleted = %v — neither the backup nor the snapshot may go", f.bs.deleted)
	}
}

// A stale or foreign backup id is refused as not found before a full-size
// snapshot is taken for it.
func TestRestoreRefusesAnUnknownBackupBeforeTheSnapshot(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	if st := status.Convert(f.restore("someone-elses")); st.Code() != codes.NotFound {
		t.Fatalf("got %v %q, want NotFound", st.Code(), st.Message())
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("calls = %v — nothing may run for an unknown backup", f.r.calls)
	}
}

// The snapshot is taken after the in-lock state check: a server that started
// between the early check and the lock gets the stop-first refusal and no
// snapshot.
func TestRestoreSnapshotComesAfterTheInLockStateCheck(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.ctl.onLock = func() {
		srv := f.fc.m["s1"]
		srv.State = "starting"
		f.fc.m["s1"] = srv
	}
	if st := status.Convert(f.restore("auto-0")); st.Code() != codes.FailedPrecondition || st.Message() != restoreStoppedFirstText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), restoreStoppedFirstText)
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("calls = %v — no snapshot of a server that is starting", f.r.calls)
	}
}

// The snapshot's insert does not prune: pruning there could take the very
// backup the restore reads — here a fourth Recovered one, over its bucket of 3
// after adoption (B4+B5 review, I1).
func TestRestoreSnapshotDoesNotPruneTheBackupBeingRestored(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAdopted, gib, gib, gib, gib))
	if err := f.restore("adopted-3"); err != nil {
		t.Fatal(err)
	}
	if len(f.r.backupRouter.deletedBackupIDs) != 0 {
		t.Fatalf("pruned %v while taking the snapshot — the backup being restored among the candidates", f.r.backupRouter.deletedBackupIDs)
	}
	if want := []string{"snapshot", "restore adopted-3"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v", f.r.calls, want)
	}
}

// A deployment where no disk quota resolves (tests, a Service without
// SetDiskQuota) has no budget to enforce.
func TestUnknownBackupSpaceNeverRefuses(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindManual, 500*gib))
	f.svc.SetDiskQuota(nil, 0)
	if err := f.restore("manual-0"); err != nil {
		t.Fatalf("refused with no budget configured: %v", err)
	}
}

// The version change's pre-change snapshot obeys the same budget.
func TestVersionChangeRefusedWhenTheSnapshotWouldNotFit(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindManual, 3*gib, 25*gib))
	_, err := f.svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.11"})
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "before changing the version") {
		t.Fatalf("got %v %q, want the budget refusal", st.Code(), st.Message())
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("calls = %v — nothing may run when the snapshot does not fit", f.r.calls)
	}
}

// --- the TTL janitor ---

type janitorStore struct {
	expired []backup.Backup
	deleted []string
	listAt  time.Time

	// keptSince names the rows the owner kept after the list: GetBackup,
	// the janitor's re-read, answers them kept (R-N4 B9). serverNow names
	// the server a row belongs to now, when it moved since the list (a
	// rename). onGet and onDelete run at the start of the re-read and of the
	// row's delete.
	keptSince map[string]bool
	serverNow map[string]string
	onGet     func(serverID string)
	onDelete  func(id string)
}

func (s *janitorStore) ListExpiredSnapshots(_ context.Context, now time.Time) ([]backup.Backup, error) {
	s.listAt = now
	return s.expired, nil
}

func (s *janitorStore) GetBackup(ctx context.Context, id string) (backup.Backup, error) {
	if err := ctx.Err(); err != nil {
		return backup.Backup{}, err // an ended context fails the read, as pgx does
	}
	for _, b := range s.expired {
		if b.ID == id {
			if s.onGet != nil {
				s.onGet(b.ServerID)
			}
			if s.keptSince[id] {
				at := time.Unix(1, 0)
				b.PinnedAt = &at
			}
			if now, ok := s.serverNow[id]; ok {
				b.ServerID = now
			}
			return b, nil
		}
	}
	return backup.Backup{}, backup.ErrNotFound
}

func (s *janitorStore) DeleteBackup(ctx context.Context, id string) error {
	if s.onDelete != nil {
		s.onDelete(id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.deleted = append(s.deleted, id)
	return nil
}

type janitorRouter struct {
	fakeRouter
	answer map[string]error // backupID → DeleteBackup's answer
	asked  []string

	onDelete func(serverID string) // runs as DeleteBackup is asked
}

func (r *janitorRouter) DeleteBackup(_ context.Context, serverID, backupID string) error {
	if r.onDelete != nil {
		r.onDelete(serverID)
	}
	r.asked = append(r.asked, backupID)
	return r.answer[backupID]
}

func TestSnapshotJanitor(t *testing.T) {
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	st := &janitorStore{expired: []backup.Backup{
		{ID: "done", ServerID: "s1"},
		{ID: "busy", ServerID: "s2"},    // its server's guard is held
		{ID: "fails", ServerID: "s3"},   // the node cannot delete it
		{ID: "missing", ServerID: "s4"}, // the archive is already gone
		{ID: "moving", ServerID: "s5"},  // its server is mid-move or mid-rename
		{ID: "starts", ServerID: "s6"},  // a move starts between the first check and the guard
	}}
	r := &janitorRouter{answer: map[string]error{
		"fails":   errors.New("disk read-only"),
		"missing": status.Error(codes.NotFound, "no such backup"),
	}}
	guard := newOpGuard()
	releaseBusy, _ := guard.TryAcquire("s2")
	defer releaseBusy()
	checks := map[string]int{}
	moving := func(id string) bool {
		checks[id]++
		return id == "s5" || id == "s6" && checks[id] > 1
	}

	n := DeleteExpiredSnapshots(context.Background(), r, st, guard.TryAcquire, moving, now)
	if n != 2 || !reflect.DeepEqual(st.deleted, []string{"done", "missing"}) {
		t.Fatalf("removed %d, rows deleted %v, want 2: [done missing]", n, st.deleted)
	}
	if !reflect.DeepEqual(r.asked, []string{"done", "fails", "missing"}) {
		t.Fatalf("nodes asked for %v — a busy or moving server's snapshot must wait", r.asked)
	}
	if !st.listAt.Equal(now) {
		t.Fatalf("listed as of %v, want %v", st.listAt, now)
	}
	if checks["s6"] != 2 {
		t.Fatalf("s6 checked %d times, want 2 — again under the guard", checks["s6"])
	}
	for _, id := range []string{"s1", "s3", "s4", "s6"} {
		if guard.Busy(id) {
			t.Fatalf("the janitor left %s's guard held", id)
		}
	}
}

// storeWithRestorable is a fake store holding one backup, "b1", of serverID:
// a restore checks the id is one of the server's before its safety snapshot
// (B4+B5 review, M3).
func storeWithRestorable(serverID string) *fakeBackupStore {
	return &fakeBackupStore{list: []backup.Backup{{ID: "b1", ServerID: serverID, CreatedAt: time.Unix(1, 0), SizeBytes: 1, Kind: backup.KindAuto}}}
}
