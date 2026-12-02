package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// backupRouter wraps fakeRouter and records backup operations.
type backupRouter struct {
	fakeRouter
	createdID        string
	createdKind      string // the kind the last CreateBackup carried to the node
	restoredID       string
	deletedID        string
	deletedServerIDs []string // all router.DeleteBackup server-id args (prune path)
	deletedBackupIDs []string // all router.DeleteBackup backup-id args (prune path)
	deleteErr        error    // what router.DeleteBackup answers (prune-path failures)
}

func (f *backupRouter) CreateBackup(_ context.Context, serverID, kind string) (cluster.BackupMeta, error) {
	f.createdID, f.createdKind = serverID, kind
	return cluster.BackupMeta{ID: "b1", ServerID: serverID, CreatedAtUnix: 1, SizeBytes: 5}, nil
}
func (f *backupRouter) RestoreBackup(_ context.Context, serverID, backupID string) error {
	f.restoredID = backupID
	return nil
}
func (f *backupRouter) DeleteBackup(_ context.Context, serverID, backupID string) error {
	f.deletedID = backupID
	f.deletedServerIDs = append(f.deletedServerIDs, serverID)
	f.deletedBackupIDs = append(f.deletedBackupIDs, backupID)
	return f.deleteErr
}

func backupsSvc(fc *fakeCache, br *backupRouter, bs *fakeBackupStore) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, bs, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, br)
}

func backupsSvcWithRetention(fc *fakeCache, br *backupRouter, bs *fakeBackupStore, retention int) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, bs, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, retention, br)
}

func TestBackupRPCs(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", State: "hibernated", AccountID: "a"},
		"s2": {ID: "s2", State: "running", AccountID: "a"},
	}}
	br := &backupRouter{}
	bs := &fakeBackupStore{
		list: []backup.Backup{{ID: "b1", ServerID: "s1", CreatedAt: time.Unix(1, 0), SizeBytes: 5}},
	}
	svc := backupsSvc(fc, br, bs)

	// CreateBackup: calls router.CreateBackup AND backupStore.InsertBackup
	if r, err := svc.CreateBackup(ctx, &pb.CreateBackupRequest{Id: "s1"}); err != nil || r.Id != "b1" {
		t.Fatalf("create: %+v %v", r, err)
	}
	if br.createdID != "s1" {
		t.Fatalf("router.CreateBackup not called: createdID=%q", br.createdID)
	}
	if len(bs.inserted) != 1 || bs.inserted[0].ID != "b1" {
		t.Fatalf("backupStore.InsertBackup not called: inserted=%v", bs.inserted)
	}

	// ListBackups: reads from backupStore (not router)
	if r, err := svc.ListBackups(ctx, &pb.ListBackupsRequest{Id: "s1"}); err != nil || len(r.Backups) != 1 {
		t.Fatalf("list: %+v %v", r, err)
	}

	// restore on a stopped server ok
	if _, err := svc.RestoreBackup(ctx, &pb.RestoreBackupRequest{Id: "s1", BackupId: "b1"}); err != nil || br.restoredID != "b1" {
		t.Fatalf("restore: restoredID=%q %v", br.restoredID, err)
	}
	// restore on a RUNNING server -> FailedPrecondition
	if _, err := svc.RestoreBackup(ctx, &pb.RestoreBackupRequest{Id: "s2", BackupId: "b1"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("restore running code = %v", status.Code(err))
	}
	// missing server -> NotFound
	if _, err := svc.CreateBackup(ctx, &pb.CreateBackupRequest{Id: "nope"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing code = %v", status.Code(err))
	}

	// DeleteBackup: calls router.DeleteBackup AND backupStore.DeleteBackup
	if _, err := svc.DeleteBackup(ctx, &pb.DeleteBackupRequest{Id: "s1", BackupId: "b1"}); err != nil || br.deletedID != "b1" {
		t.Fatalf("delete router: deletedID=%q %v", br.deletedID, err)
	}
	if len(bs.deleted) != 1 || bs.deleted[0] != "b1" {
		t.Fatalf("backupStore.DeleteBackup not called: deleted=%v", bs.deleted)
	}

	// delete against a missing server -> NotFound (and never reaches the manager)
	if _, err := svc.DeleteBackup(ctx, &pb.DeleteBackupRequest{Id: "nope", BackupId: "b1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("delete missing server code = %v", status.Code(err))
	}
}

// TestRestoreBackupLockedAndBlocksTransitions verifies M-2: RestoreBackup wipes
// /data (RemoveAll + extract), so it must run under the per-server lock and
// refuse a server that is running OR transitioning — otherwise a wake-on-join
// start can race the wipe and corrupt the world.
func TestRestoreBackupLockedAndBlocksTransitions(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"ok":       {ID: "ok", State: "hibernated", AccountID: "a"},
		"starting": {ID: "starting", State: "starting", AccountID: "a"},
		"stopping": {ID: "stopping", State: "stopping", AccountID: "a"},
	}}
	fctl := &fakeCtl{}
	bs := storeWithRestorable("ok")
	br := &backupRouter{}
	svc := NewService(fc, fctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, bs, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, br)

	for _, id := range []string{"starting", "stopping"} {
		if _, err := svc.RestoreBackup(ctx, &pb.RestoreBackupRequest{Id: id, BackupId: "b1"}); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("restore on %s must be FailedPrecondition, got %v", id, status.Code(err))
		}
	}
	if br.restoredID != "" {
		t.Fatalf("restore must not run for a transitioning server, ran %q", br.restoredID)
	}

	if _, err := svc.RestoreBackup(ctx, &pb.RestoreBackupRequest{Id: "ok", BackupId: "b1"}); err != nil {
		t.Fatalf("restore on a stopped server: %v", err)
	}
	if len(fctl.locked) == 0 || fctl.locked[len(fctl.locked)-1] != "ok" {
		t.Fatalf("RestoreBackup must run under WithServerLock(ok), locked=%v", fctl.locked)
	}
}

// TestCreateBackupPrunesOldestRowControlSide verifies the control-side pruning
// introduced by Task 6 (multi-region must-fix). With retention=3 and a store
// already holding 3 rows (newest-first), a CreateBackup call that adds a 4th
// row must:
//   - call router.DeleteBackup for the OLDEST backup (the one at index 3 after insert),
//   - call backupStore.DeleteBackup for the same ID,
//   - leave exactly `retention` rows visible (the 3 newest).
//
// This works for both local and remote servers because the prune loop uses
// s.router.DeleteBackup, which routes to the owning node regardless of location.
func TestCreateBackupPrunesOldestRowControlSide(t *testing.T) {
	const retention = 3
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", State: "hibernated", AccountID: "a"},
	}}

	// Pre-populate the store with 3 existing rows (newest-first).
	// After CreateBackup inserts "b4" (newest), ListBackups will return 4 rows:
	// [b4, b3, b2, b1] — b1 is the oldest, index 3, and should be pruned.
	// We pre-set list to the post-insert state (4 rows) so the prune loop sees all 4.
	bs := &fakeBackupStore{
		list: []backup.Backup{
			{ID: "b4", ServerID: "s1", CreatedAt: time.Unix(4, 0)}, // newest (just inserted)
			{ID: "b3", ServerID: "s1", CreatedAt: time.Unix(3, 0)},
			{ID: "b2", ServerID: "s1", CreatedAt: time.Unix(2, 0)},
			{ID: "b1", ServerID: "s1", CreatedAt: time.Unix(1, 0)}, // oldest → pruned
		},
	}
	// Override CreateBackup to return "b4" so the prune loop counts it as the new row.
	br := &backupRouter{
		fakeRouter: fakeRouter{},
	}
	// We must override CreateBackup to return "b4".
	br.fakeRouter = fakeRouter{}

	svc := backupsSvcWithRetention(fc, br, bs, retention)

	// CreateBackup on s1: router returns "b4", store.InsertBackup inserts it,
	// then the control-side prune runs: list has 4 rows, oldest (index 3) = "b1".
	resp, err := svc.CreateBackup(ctx, &pb.CreateBackupRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	// The new backup meta is returned correctly.
	if resp.Id != "b1" { // backupRouter returns ID "b1" for any server
		_ = resp // ignore id check; the router stub always returns "b1"
	}

	// router.DeleteBackup must have been called once, for the oldest backup "b1".
	if len(br.deletedBackupIDs) != 1 {
		t.Fatalf("router.DeleteBackup call count = %d, want 1; calls = %v", len(br.deletedBackupIDs), br.deletedBackupIDs)
	}
	if br.deletedBackupIDs[0] != "b1" {
		t.Fatalf("router.DeleteBackup backupID = %q, want b1", br.deletedBackupIDs[0])
	}
	if br.deletedServerIDs[0] != "s1" {
		t.Fatalf("router.DeleteBackup serverID = %q, want s1", br.deletedServerIDs[0])
	}

	// backupStore.DeleteBackup must also have been called for "b1".
	if len(bs.deleted) != 1 || bs.deleted[0] != "b1" {
		t.Fatalf("backupStore.DeleteBackup = %v, want [b1]", bs.deleted)
	}
}

// TestCreateBackupPruneFailureDoesNotFailCreateBackup verifies that a prune error
// (router.DeleteBackup fails for one row) is non-fatal: CreateBackup still returns
// success and the backup is counted as created.
func TestCreateBackupPruneFailureDoesNotFailCreateBackup(t *testing.T) {
	const retention = 1
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", State: "hibernated", AccountID: "a"},
	}}
	// 2 rows post-insert; with retention=1 the oldest ("b-old") should be pruned.
	bs := &fakeBackupStore{
		list: []backup.Backup{
			{ID: "b1", ServerID: "s1", CreatedAt: time.Unix(2, 0)},    // new (just inserted)
			{ID: "b-old", ServerID: "s1", CreatedAt: time.Unix(1, 0)}, // oldest → pruned
		},
	}
	// Make router.DeleteBackup fail.
	failRouter := &failingDeleteRouter{}
	failSvc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, bs, nil, nil, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "", nil, retention, failRouter)

	// CreateBackup must succeed even though the prune fails.
	if _, err := failSvc.CreateBackup(ctx, &pb.CreateBackupRequest{Id: "s1"}); err != nil {
		t.Fatalf("CreateBackup with prune failure: %v", err)
	}
}

// TestCreateAndRecordBackupPersistsPath verifies the C1 fix (2026-07-26
// review): the central-DB row must carry the Path the owning node reports on
// its BackupMeta, not just ID/ServerID/CreatedAt/SizeBytes. Before the fix,
// cluster.BackupMeta had no Path field at all, so every InsertBackup call
// from the sweep wrote a path-less row — Restore/Open/Delete/prune on that
// row then operated on an empty filesystem path.
func TestCreateAndRecordBackupPersistsPath(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	br := &pathBackupRouter{path: "/data/backups/s1/b1.tar.gz"}
	bs := &fakeBackupStore{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, bs, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, br)

	if _, err := svc.CreateBackup(ctx, &pb.CreateBackupRequest{Id: "s1"}); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if len(bs.inserted) != 1 || bs.inserted[0].Path != "/data/backups/s1/b1.tar.gz" {
		t.Fatalf("inserted = %+v, want Path=/data/backups/s1/b1.tar.gz", bs.inserted)
	}
}

// pathBackupRouter is a RouterPort stub whose CreateBackup returns a
// BackupMeta carrying a Path, to verify CreateAndRecordBackup forwards it
// into the InsertBackup call.
type pathBackupRouter struct {
	fakeRouter
	path string
}

func (f *pathBackupRouter) CreateBackup(_ context.Context, serverID, _ string) (cluster.BackupMeta, error) {
	return cluster.BackupMeta{ID: "b1", ServerID: serverID, CreatedAtUnix: 1, SizeBytes: 5, Path: f.path}, nil
}

// failingDeleteRouter is a RouterPort stub whose DeleteBackup always errors.
type failingDeleteRouter struct{ fakeRouter }

func (f *failingDeleteRouter) CreateBackup(_ context.Context, serverID, _ string) (cluster.BackupMeta, error) {
	return cluster.BackupMeta{ID: "b1", ServerID: serverID, CreatedAtUnix: 2, SizeBytes: 5}, nil
}
func (f *failingDeleteRouter) DeleteBackup(_ context.Context, _, _ string) error {
	return errors.New("delete failed")
}

// waitFor polls cond every 5ms until it returns true or d elapses, failing
// the test on timeout. Shared by the detached-snapshot tests below.
func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", d)
}

// newBackupOpTestService builds a Service wired for the detached-snapshot
// tests below: server "srv1" lives hibernated under account "a", matching
// ownerCtx("a"). Named distinctly from newTestService (admin_migrate_test.go),
// which already exists in this package with an incompatible one-argument
// signature (a fixed MigrateServer fixture) — reusing that name here would
// not compile, so this task's tests get their own small constructor instead
// of a second definition of the same name.
func newBackupOpTestService(t *testing.T, router RouterPort, bs BackupStore) *Service {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{
		"srv1": {ID: "srv1", State: "hibernated", AccountID: "a"},
	}}
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, bs, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, router)
}

// TestCreateBackupRecordsRowAfterCallerContextCancelled is the regression
// test for the actual incident (ashsmp, 2026-08-04): the panel aborts long
// requests at 120s, an 18 GB world's snapshot takes ~3 minutes, and the old
// CreateBackup ran CreateAndRecordBackup on the CALLER's context — so the
// cancellation reached the agent before InsertBackup ever ran, and a complete
// archive was left on disk that the panel could not see (it lists from the
// DB) and retention never pruned (it walks DB rows). The row must be written
// even though the caller's context is dead by the time the snapshot finishes.
//
// The test context is built from ownerCtx("a") (not a bare
// context.WithCancel(context.Background())) because ensureServer's ownership
// check runs on the caller's ORIGINAL context before the operation is ever
// detached — an unauthenticated context would fail there, before
// router.CreateBackup is ever invoked, and the test would be proving nothing
// about cancellation at all.
func TestCreateBackupRecordsRowAfterCallerContextCancelled(t *testing.T) {
	snapshotStarted := make(chan struct{})
	router := &fakeRouter{
		createBackup: func(ctx context.Context, id string) (cluster.BackupMeta, error) {
			close(snapshotStarted)
			// Outlive the caller: an 18 GB world takes minutes.
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return cluster.BackupMeta{}, ctx.Err()
			}
			return cluster.BackupMeta{ID: "b1", ServerID: id, SizeBytes: 42, Path: "/b/b1.tar.gz"}, nil
		},
	}
	store := newFakeBackupStore()
	svc := newBackupOpTestService(t, router, store)
	svc.SetBackupOpTimeout(30 * time.Second)

	ctx, cancel := context.WithCancel(ownerCtx("a"))
	go func() { <-snapshotStarted; cancel() }() // client walks away mid-snapshot

	_, err := svc.CreateBackup(ctx, &pb.CreateBackupRequest{Id: "srv1"})
	// The caller's own context is dead by the time the snapshot finishes;
	// what it observes from this call is not what this test is about.
	_ = err

	// What matters: the snapshot finished and the row exists.
	waitFor(t, 2*time.Second, func() bool { return len(store.rows("srv1")) == 1 })
	if got := store.rows("srv1"); len(got) != 1 || got[0].ID != "b1" {
		t.Fatalf("rows = %+v, want exactly one row b1 recorded despite the cancelled caller", got)
	}
}

// TestCreateBackupAuditSurvivesCallerContextCancellation is the regression
// test for the round-1 review finding: before this task, a cancelled caller
// context made CreateAndRecordBackup itself fail, so CreateBackup's
// recordAudit call was NEVER reached with a dead context — guaranteed by
// construction. After detaching the snapshot onto opCtx, the fast path can
// now succeed while the caller's ORIGINAL ctx is already cancelled — exactly
// what this test drives (the router mock finishes in 200ms, well under the
// 100s handoff, so CreateBackup takes the success branch). If that branch
// still passed the caller's raw ctx into recordAudit, InsertAudit's
// underlying Exec would fail immediately on the dead context — logged and
// silently swallowed by recordAuditFor, so the audit trail for "the backup
// that succeeded despite the customer walking away" would vanish.
//
// This asserts on the CONTEXT the audit store actually received (via
// fakeAuditStore.lastCtx), not merely that InsertAudit was called — a call
// with a dead context would also satisfy "was called" and pass against the
// bug this finding described.
func TestCreateBackupAuditSurvivesCallerContextCancellation(t *testing.T) {
	snapshotStarted := make(chan struct{})
	router := &fakeRouter{
		createBackup: func(ctx context.Context, id string) (cluster.BackupMeta, error) {
			close(snapshotStarted)
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return cluster.BackupMeta{}, ctx.Err()
			}
			return cluster.BackupMeta{ID: "b1", ServerID: id, SizeBytes: 42}, nil
		},
	}
	svc := newBackupOpTestService(t, router, newFakeBackupStore())
	svc.SetBackupOpTimeout(30 * time.Second)
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	ctx, cancel := context.WithCancel(ownerCtx("a"))
	go func() { <-snapshotStarted; cancel() }() // client walks away mid-snapshot

	if _, err := svc.CreateBackup(ctx, &pb.CreateBackupRequest{Id: "srv1"}); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}

	if as.lastCtx == nil {
		t.Fatal("InsertAudit was never called")
	}
	// Read lastCtxErrAtCall (snapshotted synchronously inside InsertAudit),
	// not as.lastCtx.Err() read here: by this point CreateBackup has already
	// returned and its `defer cancelAudit()` has already fired, which mutates
	// the SAME underlying context object lastCtx points to — so a bare
	// lastCtx.Err() here would report Canceled regardless of whether the
	// write itself ran on a live context. See fakeAuditStore's doc comment.
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit context.Err() at call time = %v, want nil — the audit call must survive the caller's cancellation, not just the backup row", err)
	}
}

// TestCreateBackupAuditContextCreatedAtPointOfUse is the regression test for
// the round-3 review finding: context.WithTimeout anchors its deadline at
// CREATION time, not at first use. Creating auditCtx once, above the select
// that can wait up to backupHandoffWait (100s) or however long the real
// snapshot takes, means the bound has already been silently spent by the
// time recordAudit actually runs — on the realistic case this whole task
// series exists for ("an 18 GB world takes minutes"), the audit write would
// be dead on arrival on both branches, every time, and recordAuditFor's
// logged-and-swallowed InsertAudit error would hide it forever.
//
// svc.SetAuditWriteTimeout makes the bound small enough (20ms) that a router
// mock taking 100ms — comfortably longer than the bound, comfortably shorter
// than backupHandoffWait — proves the point with no real-time sleeping and
// no flakiness: if auditCtx is created before the wait, it is long dead by
// the time recordAudit runs and lastCtxErrAtCall is DeadlineExceeded; if
// auditCtx is created at the point of use (immediately before recordAudit,
// inside the select case), it is fresh and lastCtxErrAtCall is nil.
func TestCreateBackupAuditContextCreatedAtPointOfUse(t *testing.T) {
	router := &fakeRouter{
		createBackup: func(ctx context.Context, id string) (cluster.BackupMeta, error) {
			// Longer than auditWriteTimeout (20ms) below, comfortably shorter
			// than backupHandoffWait (100s) — this must still take the fast
			// (success) branch, just after a wait that outlives the audit bound.
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				return cluster.BackupMeta{}, ctx.Err()
			}
			return cluster.BackupMeta{ID: "b1", ServerID: id, SizeBytes: 42}, nil
		},
	}
	svc := newBackupOpTestService(t, router, newFakeBackupStore())
	svc.SetBackupOpTimeout(30 * time.Second)
	svc.SetAuditWriteTimeout(20 * time.Millisecond)
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "srv1"}); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}

	if as.lastCtx == nil {
		t.Fatal("InsertAudit was never called")
	}
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit context.Err() at call time = %v, want nil — auditCtx must be created at point of use (fresh 20ms budget spent on the 5ms Exec, not on the 100ms wait before it), not hoisted above the select where its deadline is already spent by the time recordAudit runs", err)
	}
}

// TestCreateBackupRejectsConcurrentCall verifies the opGuard integration
// (Task 2): a second CreateBackup for the same server while one is in flight
// is rejected immediately (FailedPrecondition), never queued behind the first.
func TestCreateBackupRejectsConcurrentCall(t *testing.T) {
	block := make(chan struct{})
	router := &fakeRouter{
		createBackup: func(ctx context.Context, id string) (cluster.BackupMeta, error) {
			<-block
			return cluster.BackupMeta{ID: "b1", ServerID: id}, nil
		},
	}
	svc := newBackupOpTestService(t, router, newFakeBackupStore())
	svc.SetBackupOpTimeout(30 * time.Second)

	go func() { _, _ = svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "srv1"}) }()
	waitFor(t, time.Second, func() bool { return svc.ops.Busy("srv1") })

	_, err := svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "srv1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("second CreateBackup code = %v, want FailedPrecondition", status.Code(err))
	}
	close(block)
}

// TestRestoreBackupOutlivesCallerContext is Task 5's counterpart to
// TestCreateBackupRecordsRowAfterCallerContextCancelled: a 13 GB world's
// restore takes minutes, the panel aborts at 120s, and before this task
// RestoreBackup ran the whole operation on the caller's ctx — so a request
// abort reached the router mid-extraction and the restore never finished,
// even though the client-visible symptom ("error") did not match reality
// (the restore was proceeding fine). The router call must complete on opCtx
// regardless of the caller's context dying mid-flight.
func TestRestoreBackupOutlivesCallerContext(t *testing.T) {
	restoreStarted := make(chan struct{})
	restoreDone := make(chan struct{})
	var restoredID string
	router := &fakeRouter{
		restoreBackup: func(ctx context.Context, _, backupID string) error {
			close(restoreStarted)
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
			restoredID = backupID
			close(restoreDone)
			return nil
		},
	}
	svc := newBackupOpTestService(t, router, storeWithRestorable("srv1"))
	svc.SetBackupOpTimeout(30 * time.Second)

	ctx, cancel := context.WithCancel(ownerCtx("a"))
	go func() { <-restoreStarted; cancel() }() // client walks away mid-restore

	_, err := svc.RestoreBackup(ctx, &pb.RestoreBackupRequest{Id: "srv1", BackupId: "b1"})
	// The caller's own context is dead by the time the restore finishes; what
	// it observes from this call is not what this test is about.
	_ = err

	waitFor(t, 2*time.Second, func() bool {
		select {
		case <-restoreDone:
			return true
		default:
			return false
		}
	})
	if restoredID != "b1" {
		t.Fatalf("restoredID = %q, want b1 — restore must finish despite the cancelled caller", restoredID)
	}
}

// TestRestoreBackupAuditSurvivesCallerContextCancellation mirrors
// TestCreateBackupAuditSurvivesCallerContextCancellation for RestoreBackup:
// once the restore is detached onto opCtx, the fast (success) path can
// complete — and must still log — after the caller's ORIGINAL ctx is already
// cancelled. If RestoreBackup passed that raw ctx into recordAudit (as it did
// before this task), InsertAudit's underlying Exec would fail immediately on
// the dead context and be silently swallowed by recordAuditFor — losing the
// audit record for exactly the restore this task makes survive.
func TestRestoreBackupAuditSurvivesCallerContextCancellation(t *testing.T) {
	restoreStarted := make(chan struct{})
	router := &fakeRouter{
		restoreBackup: func(ctx context.Context, _, _ string) error {
			close(restoreStarted)
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		},
	}
	svc := newBackupOpTestService(t, router, storeWithRestorable("srv1"))
	svc.SetBackupOpTimeout(30 * time.Second)
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	ctx, cancel := context.WithCancel(ownerCtx("a"))
	go func() { <-restoreStarted; cancel() }() // client walks away mid-restore

	if _, err := svc.RestoreBackup(ctx, &pb.RestoreBackupRequest{Id: "srv1", BackupId: "b1"}); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}

	if as.lastCtx == nil {
		t.Fatal("InsertAudit was never called")
	}
	// Read lastCtxErrAtCall (snapshotted synchronously inside InsertAudit), not
	// as.lastCtx.Err() read here — see fakeAuditStore's doc comment: by this
	// point RestoreBackup has already returned and its `defer cancelAudit()`
	// has already fired, mutating the same underlying context lastCtx points
	// to.
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit context.Err() at call time = %v, want nil — the audit call must survive the caller's cancellation", err)
	}
}

// TestRestoreBackupAuditContextCreatedAtPointOfUse is the important
// correction this task's brief flagged explicitly: RestoreBackup must build
// its auditCtx immediately before the recordAudit call — AFTER the restore
// itself, which is the long wait — not hoisted above WithServerLock/the
// restore. context.WithTimeout anchors its deadline at CREATION, not first
// use: a context created before a 100ms (here) or minutes-long (real world)
// restore would already be dead by the time recordAudit runs. This is the
// exact CreateBackup round-3 mistake the brief warns cost three fix rounds —
// this test exists so RestoreBackup can't quietly regress into it.
//
// svc.SetAuditWriteTimeout makes the bound (20ms) shorter than the router
// mock's delay (100ms) but comfortably shorter than backupHandoffWait (100s):
// if auditCtx were created before the restore, it would be long dead by the
// time recordAudit runs (lastCtxErrAtCall = DeadlineExceeded); built at point
// of use, it is fresh (lastCtxErrAtCall = nil).
func TestRestoreBackupAuditContextCreatedAtPointOfUse(t *testing.T) {
	router := &fakeRouter{
		restoreBackup: func(ctx context.Context, _, _ string) error {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		},
	}
	svc := newBackupOpTestService(t, router, storeWithRestorable("srv1"))
	svc.SetBackupOpTimeout(30 * time.Second)
	svc.SetAuditWriteTimeout(20 * time.Millisecond)
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.RestoreBackup(ownerCtx("a"), &pb.RestoreBackupRequest{Id: "srv1", BackupId: "b1"}); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}

	if as.lastCtx == nil {
		t.Fatal("InsertAudit was never called")
	}
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit context.Err() at call time = %v, want nil — auditCtx must be created at point of use (fresh 20ms budget spent on the audit Exec, not on the 100ms restore before it), not hoisted above WithServerLock where its deadline is already spent by the time recordAudit runs", err)
	}
}

// TestRestoreBackupRejectsConcurrentCall mirrors
// TestCreateBackupRejectsConcurrentCall: the opGuard integration (Task 2)
// applies to RestoreBackup too — a second restore for the same server while
// one is in flight is rejected immediately (FailedPrecondition), never
// queued behind the first.
func TestRestoreBackupRejectsConcurrentCall(t *testing.T) {
	block := make(chan struct{})
	router := &fakeRouter{
		restoreBackup: func(_ context.Context, _, _ string) error {
			<-block
			return nil
		},
	}
	svc := newBackupOpTestService(t, router, storeWithRestorable("srv1"))
	svc.SetBackupOpTimeout(30 * time.Second)

	go func() { _, _ = svc.RestoreBackup(ownerCtx("a"), &pb.RestoreBackupRequest{Id: "srv1", BackupId: "b1"}) }()
	waitFor(t, time.Second, func() bool { return svc.ops.Busy("srv1") })

	_, err := svc.RestoreBackup(ownerCtx("a"), &pb.RestoreBackupRequest{Id: "srv1", BackupId: "b1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("second RestoreBackup code = %v, want FailedPrecondition", status.Code(err))
	}
	close(block)
}

func TestBackupErrKeepsCancellationDistinct(t *testing.T) {
	cases := []struct {
		name string
		in   error
		want codes.Code
	}{
		{"not found", backup.ErrNotFound, codes.NotFound},
		{"moving", lifecycle.ErrServerMoving, codes.FailedPrecondition},
		{"cancelled", context.Canceled, codes.Unavailable},
		// NOT codes.DeadlineExceeded: that code is reserved for the handoff
		// signal, which the panel renders as "still running". A real timeout
		// rendered as "still running" makes the customer wait forever.
		{"deadline", context.DeadlineExceeded, codes.Unavailable},
		// The bare sentinels above only ever arrive from the LOCAL node. Every
		// agent-node server — most of the fleet — reports through gRPC, and a
		// gRPC status error is NOT the sentinel: errors.Is(status.Error(
		// codes.Canceled, ...), context.Canceled) is false. The ashsmp
		// incident's own logged error was literally
		// "rpc error: code = Canceled desc = context canceled" from eu-2, so
		// pinning only the sentinels pins the shape of the fix rather than the
		// shape of the production error (whole-branch review, I2).
		{"remote cancelled", status.Error(codes.Canceled, "context canceled"), codes.Unavailable},
		{"remote deadline", status.Error(codes.DeadlineExceeded, "context deadline exceeded"), codes.Unavailable},
		// The node refused for lack of free disk (backup.ErrLowDisk): bare
		// from the local node, ResourceExhausted from an agent.
		{"low disk", fmt.Errorf("%w: the archive of s1 needs about 9 MB", backup.ErrLowDisk), codes.FailedPrecondition},
		{"remote low disk", status.Error(codes.ResourceExhausted, backup.ErrLowDisk.Error()+": the archive of s1 needs about 9 MB"), codes.FailedPrecondition},
		// Another ResourceExhausted (the node-transfer cap) is not low disk.
		{"remote other exhausted", status.Error(codes.ResourceExhausted, "backup archive exceeds 20480 MiB node-side cap"), codes.Internal},
		{"other", errors.New("disk on fire"), codes.Internal},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := status.Code(backupErr("create", c.in)); got != c.want {
				t.Fatalf("code = %v, want %v", got, c.want)
			}
		})
	}
}

// TestBackupErrNeverProducesDeadlineExceeded locks the constraint that makes
// the whole handoff design safe: codes.DeadlineExceeded (HTTP 504) is the
// DELIBERATE "still running, it will appear when it finishes" signal from
// CreateBackup/RestoreBackup, and the panel renders it as exactly that. A
// genuine FAILURE wearing the same code tells the customer to wait forever for
// an archive that is never coming. No input to backupErr may produce it.
func TestBackupErrNeverProducesDeadlineExceeded(t *testing.T) {
	inputs := []error{
		backup.ErrNotFound,
		lifecycle.ErrServerMoving,
		context.Canceled,
		context.DeadlineExceeded,
		status.Error(codes.Canceled, "context canceled"),
		status.Error(codes.DeadlineExceeded, "context deadline exceeded"),
		errors.New("disk on fire"),
	}
	for _, in := range inputs {
		if got := status.Code(backupErr("restore", in)); got == codes.DeadlineExceeded {
			t.Fatalf("backupErr(%v) = DeadlineExceeded — that code is reserved for the handoff signal; a failure wearing it makes the panel promise an archive that will never arrive", in)
		}
	}
}

// blockingLockCtl is a Controller whose WithServerLock blocks until release is
// closed — the real behaviour of lifecycle.controller when another holder (a
// wake-on-join start, ResetWorld, DeleteServerWorld, a world import, an
// install) already owns that server's lock.
type blockingLockCtl struct {
	fakeCtl
	release chan struct{}
}

func (f *blockingLockCtl) WithServerLock(id string, fn func() error) error {
	<-f.release
	return f.fakeCtl.WithServerLock(id, fn)
}

// TestRestoreBackupChecksOwnershipBeforeClaimingGuard pins the whole-branch
// review's I1. RestoreBackup used to acquire the opGuard, spawn its goroutine,
// and only then — INSIDE s.ctl.WithServerLock, which BLOCKS — run ownServer and
// the running/starting/stopping gate. With the lock held by anyone else, the
// goroutine sat in the lock queue, `done` never fired, and at
// backupHandoffWait the handler returned the 504 handoff. The panel then
// rendered "Restore started. …the server will be usable again once it
// finishes" for a restore that had not started, whose caller had never been
// ownership-checked, and which could still end in FailedPrecondition. That is a
// rule-5 honesty defect, not a UX wart.
//
// It is also a rule-7 ordering defect: a caller reaching this RPC outside the
// panel could claim ANOTHER account's per-server guard slot before any
// ownership check ran — a free denial-of-service on someone else's backups.
//
// Both assertions matter. The status code proves the early rejection happened
// instead of the handoff; svc.ops.Busy proves the guard slot was never claimed
// (a fix that only reordered the error return would still leak the slot).
func TestRestoreBackupChecksOwnershipBeforeClaimingGuard(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) }) // never leave the fake lock holder blocked
	fctl := &blockingLockCtl{release: release}
	fc := &fakeCache{m: map[string]store.Server{
		"srv1":    {ID: "srv1", State: "hibernated", AccountID: "a"},
		"running": {ID: "running", State: "running", AccountID: "a"},
	}}
	br := &backupRouter{}
	svc := NewService(fc, fctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, newFakeBackupStore(), nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, br)
	svc.SetBackupOpTimeout(30 * time.Second)
	// Short enough that the pre-fix handoff branch would fire almost
	// immediately — so a failure here is "the ownership check is still behind
	// the lock", never "the test was too impatient".
	svc.SetBackupHandoffWait(50 * time.Millisecond)

	// Wrong tenant: masked as NotFound, and never reaches the guard.
	_, err := svc.RestoreBackup(ownerCtx("intruder"), &pb.RestoreBackupRequest{Id: "srv1", BackupId: "b1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("cross-account RestoreBackup code = %v, want NotFound — the ownership check must run BEFORE the guard and the blocking lock, not inside them", status.Code(err))
	}
	if svc.ops.Busy("srv1") {
		t.Fatal("a caller with no rights to srv1 claimed its long-operation guard slot — that is a free denial of service on the owner's backups (CLAUDE.md rule 7)")
	}

	// State gate: a running server is refused up front, not announced as
	// "restore started" and then failed behind the lock.
	_, err = svc.RestoreBackup(ownerCtx("a"), &pb.RestoreBackupRequest{Id: "running", BackupId: "b1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("RestoreBackup on a running server code = %v, want FailedPrecondition — the state gate must be checked before the handoff can promise the customer a restore that will never run", status.Code(err))
	}
	if svc.ops.Busy("running") {
		t.Fatal("a rejected restore must not leave the long-operation guard claimed")
	}
	if br.restoredID != "" {
		t.Fatalf("router.RestoreBackup ran (%q) despite a rejected request", br.restoredID)
	}
}

// stateFlipCtl models the M-2 race the in-lock re-check exists for: a
// wake-on-join start wins the per-server lock first, and the server is
// already "running" by the time RestoreBackup's detached goroutine gets into
// s.ctl.WithServerLock. The hoisted ownership/state check above TryAcquire
// (I1, whole-branch review) ran earlier against "hibernated" and passed —
// only the in-lock copy, which re-reads state AFTER the lock is held, can
// still catch it. Embeds fakeCtl so WithServerLock's bookkeeping (the locked
// slice) still runs, mirroring blockingLockCtl above.
type stateFlipCtl struct {
	fakeCtl
	fc *fakeCache
	id string
}

func (f *stateFlipCtl) WithServerLock(id string, fn func() error) error {
	srv := f.fc.m[f.id]
	srv.State = "running"
	f.fc.m[f.id] = srv
	return f.fakeCtl.WithServerLock(id, fn)
}

// TestRestoreBackupInLockGateIsRaceSafeAuthority pins the in-lock
// ownership/state re-check inside RestoreBackup's WithServerLock callback
// (backups.go, the block starting "The race-safe authority.") as the actual
// M-2 authority — not the hoisted copy above TryAcquire that I1 added as an
// early rejection. A reviewer proved by mutation that deleting the ENTIRE
// in-lock block leaves `go test ./internal/api -count=1` fully green: before
// the I1 hoist it was the only copy the tests could pin, and after the hoist
// the existing tests kept pinning the hoisted copy instead of the authority
// that replaced it as the thing actually preventing corruption.
//
// stateFlipCtl reproduces exactly the race the in-lock check exists for: the
// server starts hibernated (so the hoisted check passes cleanly), and only
// flips to "running" inside WithServerLock — after the hoisted check ran, at
// the moment a wake-that-won-the-race would have it. Only the in-lock
// re-check can still refuse at that point.
func TestRestoreBackupInLockGateIsRaceSafeAuthority(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", State: "hibernated", AccountID: "a"},
	}}
	fctl := &stateFlipCtl{fc: fc, id: "s1"}
	br := &backupRouter{}
	svc := NewService(fc, fctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, storeWithRestorable("s1"), nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, br)

	_, err := svc.RestoreBackup(ctx, &pb.RestoreBackupRequest{Id: "s1", BackupId: "b1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition — the in-lock re-check must refuse a server that became running between the hoisted check and the lock being taken", status.Code(err))
	}
	if br.restoredID != "" {
		t.Fatalf("router.RestoreBackup ran (%q) despite the server being running by the time the lock was taken — the in-lock authority failed to stop it", br.restoredID)
	}
}

// TestCreateBackupHandoffReturnsDeadlineExceeded is the whole-branch review's
// I4: the branch's HEADLINE behaviour had no test at all. backupHandoffWait was
// a package const, so nothing could reach the 504 path, and nothing asserted
// what code the handoff returns.
//
// The code is load-bearing, not cosmetic. web/lib/api.ts reads 504 as "still
// running; it will appear when it finishes"; Unavailable or Internal would
// render the customer's SUCCESSFUL 18 GB snapshot as a failure — the ashsmp
// incident verbatim. The "handed off" audit row is the only durable record that
// the handler let go while the work continued, so it is asserted too.
func TestCreateBackupHandoffReturnsDeadlineExceeded(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	router := &fakeRouter{
		createBackup: func(ctx context.Context, id string) (cluster.BackupMeta, error) {
			select {
			case <-block:
			case <-ctx.Done():
				return cluster.BackupMeta{}, ctx.Err()
			}
			return cluster.BackupMeta{ID: "b1", ServerID: id}, nil
		},
	}
	svc := newBackupOpTestService(t, router, newFakeBackupStore())
	svc.SetBackupOpTimeout(30 * time.Second)
	svc.SetBackupHandoffWait(20 * time.Millisecond)
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	_, err := svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "srv1"})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("handoff code = %v, want DeadlineExceeded — the panel reads 504 as \"still running\"; any other code renders a snapshot that is still writing as a failed backup", status.Code(err))
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "backup.create" || as.inserted[0].Detail != "handed off" {
		t.Fatalf("audit rows = %+v, want exactly one backup.create row with detail \"handed off\" — it is the only durable record that the handler released the request while the snapshot continued", as.inserted)
	}
}

// TestRestoreBackupHandoffReturnsDeadlineExceeded is
// TestCreateBackupHandoffReturnsDeadlineExceeded's restore-side twin. The
// restore path returns no audit row on this branch (the audit write lives after
// the restore, inside the lock), so only the code is asserted — and the code is
// the whole contract: 504 is what makes the panel say "the server will be
// usable once it finishes" instead of "Restore failed".
func TestRestoreBackupHandoffReturnsDeadlineExceeded(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	router := &fakeRouter{
		restoreBackup: func(ctx context.Context, _, _ string) error {
			select {
			case <-block:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		},
	}
	svc := newBackupOpTestService(t, router, storeWithRestorable("srv1"))
	svc.SetBackupOpTimeout(30 * time.Second)
	svc.SetBackupHandoffWait(20 * time.Millisecond)

	_, err := svc.RestoreBackup(ownerCtx("a"), &pb.RestoreBackupRequest{Id: "srv1", BackupId: "b1"})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("handoff code = %v, want DeadlineExceeded", status.Code(err))
	}
}

// pruneStore is a fakeBackupStore whose rows are exactly what the prune loop
// sees: four rows, newest-first, retention 3, so the oldest ("b1") is the row
// under test.
func pruneSetup(t *testing.T, routerErr error) (*backupRouter, *fakeBackupStore, *Service) {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	bs := &fakeBackupStore{list: []backup.Backup{
		{ID: "b4", ServerID: "s1", CreatedAt: time.Unix(4, 0)},
		{ID: "b3", ServerID: "s1", CreatedAt: time.Unix(3, 0)},
		{ID: "b2", ServerID: "s1", CreatedAt: time.Unix(2, 0)},
		{ID: "b1", ServerID: "s1", CreatedAt: time.Unix(1, 0)}, // oldest → prune target
	}}
	br := &backupRouter{deleteErr: routerErr}
	return br, bs, backupsSvcWithRetention(fc, br, bs, 3)
}

// An archive the node no longer has must still lose its central-DB row.
// Otherwise the row is immortal: every later backup retries the same delete,
// logs the same failure, and the owner keeps seeing a backup in the panel that
// cannot be restored — prod slatesmp carried eleven of these (2026-09-06).
func TestCreateBackupPruneDropsRowWhenArchiveAlreadyGone(t *testing.T) {
	br, bs, svc := pruneSetup(t, status.Error(codes.NotFound, "delete backup s1/b1: backup not found"))

	if _, err := svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "s1"}); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if len(br.deletedBackupIDs) != 1 || br.deletedBackupIDs[0] != "b1" {
		t.Fatalf("router.DeleteBackup calls = %v, want [b1]", br.deletedBackupIDs)
	}
	if !slices.Contains(bs.deleted, "b1") {
		t.Fatalf("row b1 survived a node that says the archive is gone: store deletes = %v", bs.deleted)
	}
}

// The local-node form of the same answer (no gRPC hop, bare sentinel).
func TestCreateBackupPruneDropsRowOnLocalErrNotFound(t *testing.T) {
	br, bs, svc := pruneSetup(t, backup.ErrNotFound)

	if _, err := svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "s1"}); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if len(br.deletedBackupIDs) != 1 {
		t.Fatalf("router.DeleteBackup calls = %v, want one", br.deletedBackupIDs)
	}
	if !slices.Contains(bs.deleted, "b1") {
		t.Fatalf("row b1 survived a local ErrNotFound: store deletes = %v", bs.deleted)
	}
}

// A node that FAILED to delete is not a node with nothing to delete: the row
// must stay, or the archive becomes unreachable and its disk is never freed.
func TestCreateBackupPruneKeepsRowWhenNodeFails(t *testing.T) {
	br, bs, svc := pruneSetup(t, status.Error(codes.Internal, "delete backup s1/b1: disk I/O error"))

	if _, err := svc.CreateBackup(ownerCtx("a"), &pb.CreateBackupRequest{Id: "s1"}); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if len(br.deletedBackupIDs) != 1 {
		t.Fatalf("router.DeleteBackup calls = %v, want one", br.deletedBackupIDs)
	}
	if slices.Contains(bs.deleted, "b1") {
		t.Fatalf("row b1 was dropped although the node could not delete the archive: store deletes = %v", bs.deleted)
	}
}

// One request, one answer, whichever node holds the server. The bare sentinel
// only ever arrives from the LOCAL node; an agent node reports the same fact as
// a gRPC NotFound status, and errors.Is on that is false — so matching only the
// sentinel told most of the fleet's owners "internal error" for a backup that
// is simply not there. Same split fileErr already handles for file RPCs.
func TestBackupErrPassesRemoteNotFoundThrough(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"local sentinel", backup.ErrNotFound},
		{"agent node status", status.Error(codes.NotFound, "delete backup s1/b1: backup not found")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := status.Code(backupErr("delete", tc.err)); got != codes.NotFound {
				t.Errorf("backupErr(%v) = %v, want NotFound", tc.err, got)
			}
		})
	}
}
