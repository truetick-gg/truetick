package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
)

// R-N4 B7 (ADR-0102 §5): a world reset and a world deletion run like a
// restore — the server's files are snapshotted first ("Before world reset",
// "Before world deletion", 72 hours), within the backup budget decided before
// the answer, and a large world answers "still running".

// worldOpRouter is the snapshot fixture's router with the world operations:
// it records a reset and each deleted directory, in order with the snapshot.
type worldOpRouter struct {
	*snapshotRouter
	onRead        func() // runs when a world's level.dat is read
	listErr       error  // what listing the server's files answers
	resetErr      error
	worlds        map[string]bool // top-level directories holding a level.dat
	resetDeadline time.Time       // the deadline the reset was given
}

func (r *worldOpRouter) ResetWorld(ctx context.Context, _ string) error {
	r.note("reset")
	r.resetDeadline, _ = ctx.Deadline()
	return r.resetErr
}

func (r *worldOpRouter) DeleteFile(_ context.Context, _, path string) error {
	r.note("delete " + path)
	return nil
}

func (r *worldOpRouter) ListFiles(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
	return nil, r.listErr
}

func (r *worldOpRouter) ReadFile(_ context.Context, _, path string) ([]byte, bool, error) {
	if r.onRead != nil {
		r.onRead()
	}
	if name, ok := strings.CutSuffix(path, "/level.dat"); ok && r.worlds[name] {
		return []byte("NBT"), false, nil
	}
	return nil, false, os.ErrNotExist
}

// newWorldOpFixture is newSnapshotFixture (s1 of account a: 2 GB → 30 GB of
// backup space) with worlds "world" (active), "smp" and "other" on disk.
func newWorldOpFixture(rows []backup.Backup) (snapshotFixture, *worldOpRouter) {
	f := newSnapshotFixture(rows)
	wr := &worldOpRouter{snapshotRouter: f.r, worlds: map[string]bool{"world": true, "smp": true, "other": true}}
	f.svc.router = wr
	return f, wr
}

func (f snapshotFixture) reset() error {
	_, err := f.svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
	return err
}

func (f snapshotFixture) deleteWorld(name string) error {
	_, err := f.svc.DeleteServerWorld(ownerCtx("a"), &pb.DeleteServerWorldRequest{Id: "s1", Name: name})
	return err
}

// snapshotRow is the preop row the snapshot inserted, if any.
func (f snapshotFixture) snapshotRow() *backup.Backup {
	for i := range f.bs.inserted {
		if f.bs.inserted[i].ID == "snap" {
			return &f.bs.inserted[i]
		}
	}
	return nil
}

// waitGuardFree waits for a detached operation to end: its guard is released
// last, after everything it wrote.
func (f snapshotFixture) waitGuardFree(t *testing.T) {
	t.Helper()
	for i := 0; i < 500 && f.svc.BackupOpBusy("s1"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the operation never let its guard go")
	}
}

func TestWorldResetTakesASafetySnapshotFirst(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	before := time.Now()
	got, err := f.svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetId() != "s1" {
		t.Fatalf("answered %+v, want the server", got)
	}
	if want := []string{"snapshot", "reset"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v — the files are saved before the world goes", f.r.calls, want)
	}
	if len(f.r.unlocked) != 0 {
		t.Fatalf("%v ran outside the lifecycle lock", f.r.unlocked)
	}
	snap := f.snapshotRow()
	if snap == nil || snap.Kind != backup.KindPreop || snap.Reason != backup.ReasonWorldReset || f.r.snapKind != backup.KindPreop {
		t.Fatalf("snapshot row = %+v (node asked for %q), want kind preop, reason world-reset", snap, f.r.snapKind)
	}
	if snap.ExpiresAt == nil || snap.ExpiresAt.Before(before.Add(backup.PreopTTL)) {
		t.Fatalf("snapshot expires %v, want 72 hours from now", snap.ExpiresAt)
	}
	if !f.as.hasAction("s1", "world.reset") {
		t.Fatal("the reset is not in the activity log")
	}
	for _, e := range f.as.inserted {
		if e.Action == "world.reset" && e.Detail != "world" {
			t.Fatalf("world.reset detail = %q, want the world it reset", e.Detail)
		}
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard stayed held after the reset")
	}
}

func TestWorldDeletionTakesASafetySnapshotFirst(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	if err := f.deleteWorld("smp"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"snapshot", "delete smp", "delete smp_nether", "delete smp_the_end"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v", f.r.calls, want)
	}
	if snap := f.snapshotRow(); snap == nil || snap.Kind != backup.KindPreop || snap.Reason != backup.ReasonWorldDeletion {
		t.Fatalf("snapshot row = %+v, want kind preop, reason world-deletion", snap)
	}
	if !f.as.hasAction("s1", "world.delete") {
		t.Fatal("the deletion is not in the activity log")
	}
}

// Refused before anything is touched — and before the answer "started" — with
// the numbers, and the guard is let go.
func TestWorldChangesRefusedWhenTheSnapshotWouldNotFit(t *testing.T) {
	for op, run := range map[string]func(snapshotFixture) error{
		"before resetting the world": func(f snapshotFixture) error { return f.reset() },
		"before deleting a world":    func(f snapshotFixture) error { return f.deleteWorld("smp") },
	} {
		f, _ := newWorldOpFixture(rowsOf(backup.KindManual, 3*gib, 25*gib)) // 28 + 3 > 30
		st := status.Convert(run(f))
		if st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), op) || !strings.Contains(st.Message(), "use 28.0 GB of the 30.0 GB") {
			t.Fatalf("%s: got %v %q, want the budget refusal with the numbers", op, st.Code(), st.Message())
		}
		if len(f.r.calls) != 0 {
			t.Fatalf("%s: calls = %v — a refused change touches nothing", op, f.r.calls)
		}
		if f.svc.BackupOpBusy("s1") {
			t.Fatalf("%s: the guard stayed held after the refusal", op)
		}
	}
}

// No snapshot, no change: the world stays, and the refusal is in the activity
// log — once. Only the node's exact "no data directory" answer lets the change
// go ahead without one.
func TestWorldChangesNotDoneWhenTheSnapshotFails(t *testing.T) {
	for name, c := range map[string]struct {
		run    func(snapshotFixture) error
		answer string
		audit  string
	}{
		"reset":    {func(f snapshotFixture) error { return f.reset() }, resetSnapshotFailedText, "world.reset"},
		"deletion": {func(f snapshotFixture) error { return f.deleteWorld("smp") }, deleteWorldSnapshotFailedText, "world.delete"},
	} {
		for _, createErr := range []error{errors.New("node disk full"), status.Error(codes.FailedPrecondition, "container running")} {
			f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
			f.r.createErr = createErr
			if st := status.Convert(c.run(f)); st.Code() != codes.FailedPrecondition || st.Message() != c.answer {
				t.Fatalf("%s (%v): got %v %q, want %q", name, createErr, st.Code(), st.Message(), c.answer)
			}
			if want := []string{"snapshot"}; !reflect.DeepEqual(f.r.calls, want) {
				t.Fatalf("%s (%v): calls = %v — changed without a safety snapshot", name, createErr, f.r.calls)
			}
			if !f.as.hasAction("s1", c.audit+"_refused") || f.as.hasAction("s1", c.audit+"_failed") || f.as.hasAction("s1", c.audit) {
				t.Fatalf("%s (%v): want exactly one activity-log line, %s_refused", name, createErr, c.audit)
			}
		}
	}
}

func TestWorldResetWithoutASnapshotWhenTheServerHasNoFiles(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.createErr = fmt.Errorf("%w: s1", backup.ErrNoData)
	if err := f.reset(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"snapshot", "reset"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v", f.r.calls, want)
	}
	if !f.as.hasAction("s1", "world.reset_without_snapshot") || !f.as.hasAction("s1", "world.reset") {
		t.Fatal("want world.reset_without_snapshot and world.reset in the activity log")
	}
}

// A reset that fails after its snapshot says so in the activity log — the
// panel may already have said it started — and the snapshot stays.
func TestWorldResetFailureAfterTheSnapshotIsInTheActivityLog(t *testing.T) {
	f, wr := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	wr.resetErr = errors.New("disk read-only")
	if st := status.Convert(f.reset()); st.Code() != codes.Internal {
		t.Fatalf("got %v %q, want Internal", st.Code(), st.Message())
	}
	if !f.as.hasAction("s1", "world.reset_failed") || f.as.hasAction("s1", "world.reset") {
		t.Fatal("want world.reset_failed, and no world.reset")
	}
	if len(f.bs.deleted) != 0 || f.snapshotRow() == nil {
		t.Fatalf("the snapshot must stay: rows deleted %v", f.bs.deleted)
	}
}

// A snapshot of a large world outlives the request: the answer says the
// change is still running, and it finishes — world gone, activity logged —
// after the caller has gone.
func TestWorldResetStillRunningAfterTheHandoff(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.svc.backupHandoffWait = 20 * time.Millisecond
	f.r.createDelay = 200 * time.Millisecond
	if st := status.Convert(f.reset()); st.Code() != codes.DeadlineExceeded || st.Message() != resetStillRunningText {
		t.Fatalf("got %v %q, want DeadlineExceeded %q", st.Code(), st.Message(), resetStillRunningText)
	}
	f.waitGuardFree(t)
	if want := []string{"snapshot", "reset"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v — the reset finishes after the answer", f.r.calls, want)
	}
	if !f.as.hasAction("s1", "world.reset") {
		t.Fatal("the reset finished but is not in the activity log")
	}
}

func TestWorldDeletionStillRunningAfterTheHandoff(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.svc.backupHandoffWait = 20 * time.Millisecond
	f.r.createDelay = 200 * time.Millisecond
	if st := status.Convert(f.deleteWorld("smp")); st.Code() != codes.DeadlineExceeded || st.Message() != deleteWorldStillRunningText {
		t.Fatalf("got %v %q, want DeadlineExceeded %q", st.Code(), st.Message(), deleteWorldStillRunningText)
	}
	f.waitGuardFree(t)
	if len(f.r.calls) != 4 || f.r.calls[1] != "delete smp" {
		t.Fatalf("calls = %v, want the snapshot then the world's three directories", f.r.calls)
	}
}

// The snapshot comes after the checks under the lock: a server that started
// between the early check and the lock gets the stop-first refusal and no
// snapshot — in the activity log too, since the answer may have said "started".
func TestWorldChangesSnapshotComesAfterTheInLockChecks(t *testing.T) {
	for name, c := range map[string]struct {
		run    func(snapshotFixture) error
		answer string
		audit  string
	}{
		"reset":    {func(f snapshotFixture) error { return f.reset() }, resetStoppedFirstText, "world.reset_failed"},
		"deletion": {func(f snapshotFixture) error { return f.deleteWorld("smp") }, deleteWorldStoppedFirstText, "world.delete_failed"},
	} {
		f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
		f.ctl.onLock = func() {
			srv := f.fc.m["s1"]
			srv.State = "starting"
			f.fc.m["s1"] = srv
		}
		if st := status.Convert(c.run(f)); st.Code() != codes.FailedPrecondition || st.Message() != c.answer {
			t.Fatalf("%s: got %v %q, want %q", name, st.Code(), st.Message(), c.answer)
		}
		if len(f.r.calls) != 0 {
			t.Fatalf("%s: calls = %v — no snapshot of a server that is starting", name, f.r.calls)
		}
		if !f.as.hasAction("s1", c.audit) {
			t.Fatalf("%s: the refusal under the lock is not in the activity log", name)
		}
	}
}

// What the change cannot act on is refused before the answer and before a
// full-size snapshot is taken for nothing.
func TestWorldChangesRefusedEarlyWithoutASnapshot(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	if st := status.Convert(f.deleteWorld("world")); st.Code() != codes.FailedPrecondition || st.Message() != "cannot delete the active world" {
		t.Fatalf("active world: got %v %q", st.Code(), st.Message())
	}
	if st := status.Convert(f.deleteWorld("nope")); st.Code() != codes.NotFound {
		t.Fatalf("missing world: got %v %q, want NotFound", st.Code(), st.Message())
	}
	srv := f.fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "worlds/survival"}
	f.fc.m["s1"] = srv
	if st := status.Convert(f.reset()); st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "not a single folder name") {
		t.Fatalf("path-like level-name: got %v %q", st.Code(), st.Message())
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("calls = %v — nothing may run for a refused change", f.r.calls)
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard stayed held after a refusal")
	}
	// Answered at once, not from the detached work: nothing started, so
	// nothing to record.
	if f.as.hasAction("s1", "world.reset_failed") || f.as.hasAction("s1", "world.delete_failed") {
		t.Fatal("an early refusal was recorded as a failed change")
	}
}

// The deletion gets its own deadline, fresh after the snapshot — not what
// the snapshot left of one.
func TestWorldResetGetsAFreshDeadlineAfterTheSnapshot(t *testing.T) {
	f, wr := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.createDelay = 20 * time.Millisecond
	if err := f.reset(); err != nil {
		t.Fatal(err)
	}
	if want := f.r.snapDoneAt.Add(f.svc.backupOpTimeout); wr.resetDeadline.Before(want) {
		t.Fatalf("the reset's deadline %v is before %v — it got what the snapshot left of one", wr.resetDeadline, want)
	}
}

// What the change may act on is decided again under the lock: a level-name
// set to a path, or the world made active, between the early answer and the
// lock refuses the change there — before its snapshot.
func TestWorldChangesRecheckTheirTargetUnderTheLock(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.ctl.onLock = func() {
		srv := f.fc.m["s1"]
		srv.Properties = map[string]string{"level-name": "worlds/survival"}
		f.fc.m["s1"] = srv
	}
	if st := status.Convert(f.reset()); st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "not a single folder name") {
		t.Fatalf("reset: got %v %q, want the level-name refusal", st.Code(), st.Message())
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("reset: calls = %v — no snapshot for a reset refused under the lock", f.r.calls)
	}

	f, _ = newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.ctl.onLock = func() {
		srv := f.fc.m["s1"]
		srv.Properties = map[string]string{"level-name": "smp"}
		f.fc.m["s1"] = srv
	}
	if st := status.Convert(f.deleteWorld("smp")); st.Code() != codes.FailedPrecondition || st.Message() != "cannot delete the active world" {
		t.Fatalf("deletion: got %v %q, want the active-world refusal", st.Code(), st.Message())
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("deletion: calls = %v — the active world must never be deleted", f.r.calls)
	}
}

// holdSnapshot makes the fixture's snapshot wait until let is called, and
// answers the handoff at once: the change is then running, with its world
// held, for as long as the test needs. reached returns once the change is in
// its snapshot — past its checks, which read the row the test goes on to
// write.
func (f snapshotFixture) holdSnapshot() (let, reached func()) {
	f.svc.backupHandoffWait = time.Millisecond
	gate, at := make(chan struct{}), make(chan struct{})
	f.r.onCreate = func() { close(at); <-gate }
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }, func() { <-at }
}

func (f snapshotFixture) setActive(name string) error {
	_, err := f.svc.SetActiveWorld(ownerCtx("a"), &pb.SetActiveWorldRequest{Id: "s1", Name: name})
	return err
}

func (f snapshotFixture) saveProps(props map[string]string) error {
	_, err := f.svc.SetServerProperties(ownerCtx("a"), &pb.SetServerPropertiesRequest{Id: "s1", Properties: props})
	return err
}

// While a world is being deleted — its snapshot can take minutes — it cannot
// be made the active one: not by Set active, not by a level-name in Settings,
// not by one of its dimensions. Neither holds the guard or the lock (B7a
// review, I2). Everything else goes on as usual, and once the deletion ends
// the mark is gone.
func TestAWorldBeingDeletedCannotBecomeActive(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	let, reached := f.holdSnapshot()
	defer let()
	if st := status.Convert(f.deleteWorld("smp")); st.Code() != codes.DeadlineExceeded {
		t.Fatalf("got %v %q, want the deletion running", st.Code(), st.Message())
	}
	reached()
	for _, name := range []string{"smp", "smp_nether"} {
		if st := status.Convert(f.setActive(name)); st.Code() != codes.FailedPrecondition || st.Message() != worldBeingDeletedText {
			t.Fatalf("Set active %s: got %v %q, want %q", name, st.Code(), st.Message(), worldBeingDeletedText)
		}
	}
	if st := status.Convert(f.saveProps(map[string]string{"level-name": "smp"})); st.Code() != codes.FailedPrecondition || st.Message() != worldBeingDeletedText {
		t.Fatalf("level-name in Settings: got %v %q, want %q", st.Code(), st.Message(), worldBeingDeletedText)
	}
	// Not in its way: a save that sends level-name back unchanged, other
	// settings, another world.
	for name, props := range map[string]map[string]string{
		"unchanged level-name": {"level-name": "world", "difficulty": "hard"},
		"other settings":       {"difficulty": "hard"},
	} {
		if err := f.saveProps(props); err != nil {
			t.Fatalf("%s during a deletion: %v", name, err)
		}
	}
	if err := f.setActive("other"); err != nil {
		t.Fatalf("Set active on another world during a deletion: %v", err)
	}
	let()
	f.waitGuardFree(t)
	if err := f.svc.worldSwitchRefusal("s1", "smp"); err != nil {
		t.Fatalf("the deletion ended but its mark stayed: %v", err)
	}
}

// A reset deletes whatever world is active when it runs: while it runs, the
// active world cannot be switched at all (B7a delta review, I1). Settings
// other than the world go on as usual.
func TestNoWorldSwitchWhileAResetRuns(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	let, reached := f.holdSnapshot()
	defer let()
	if st := status.Convert(f.reset()); st.Code() != codes.DeadlineExceeded {
		t.Fatalf("got %v %q, want the reset running", st.Code(), st.Message())
	}
	reached()
	if st := status.Convert(f.setActive("smp")); st.Code() != codes.FailedPrecondition || st.Message() != worldResetRunningText {
		t.Fatalf("Set active: got %v %q, want %q", st.Code(), st.Message(), worldResetRunningText)
	}
	if st := status.Convert(f.saveProps(map[string]string{"level-name": "other"})); st.Code() != codes.FailedPrecondition || st.Message() != worldResetRunningText {
		t.Fatalf("level-name in Settings: got %v %q, want %q", st.Code(), st.Message(), worldResetRunningText)
	}
	if err := f.saveProps(map[string]string{"difficulty": "hard", "level-name": "world"}); err != nil {
		t.Fatalf("other settings during a reset: %v", err)
	}
	let()
	f.waitGuardFree(t)
	if want := []string{"snapshot", "reset"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v", f.r.calls, want)
	}
	if err := f.setActive("smp"); err != nil {
		t.Fatalf("the reset ended but switching worlds is still refused: %v", err)
	}
}

// The reset reads the server again right before it deletes: a switch that
// landed during its snapshot — one that began before the mark — refuses it,
// rather than resetting the other world.
func TestWorldResetRechecksTheActiveWorldAfterItsSnapshot(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.onCreate = func() {
		srv := f.fc.m["s1"]
		srv.Properties = map[string]string{"level-name": "smp"}
		f.fc.m["s1"] = srv
	}
	if st := status.Convert(f.reset()); st.Code() != codes.FailedPrecondition || st.Message() != resetWorldSwitchedText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), resetWorldSwitchedText)
	}
	if want := []string{"snapshot"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v — the other world must not be reset", f.r.calls)
	}
	if !f.as.hasAction("s1", "world.reset_failed") {
		t.Fatal("the refused reset is not in the activity log")
	}
}

// A change refused before it started leaves no mark behind: the world stays
// switchable. Checked after each refusal — a later mark would hide an earlier
// one.
func TestRefusedWorldChangesLeaveNoMark(t *testing.T) {
	for name, c := range map[string]struct {
		rows  []backup.Backup
		run   func(snapshotFixture) error
		world string // a world the leaked mark would refuse
	}{
		"deleting the active world": {rowsOf(backup.KindAuto, 2*gib), func(f snapshotFixture) error { return f.deleteWorld("world") }, "world"},
		"deleting a missing world":  {rowsOf(backup.KindAuto, 2*gib), func(f snapshotFixture) error { return f.deleteWorld("nope") }, "nope"},
		"a deletion over budget":    {rowsOf(backup.KindManual, 3*gib, 25*gib), func(f snapshotFixture) error { return f.deleteWorld("smp") }, "smp"},
		"a reset over budget":       {rowsOf(backup.KindManual, 3*gib, 25*gib), func(f snapshotFixture) error { return f.reset() }, "other"},
	} {
		f, _ := newWorldOpFixture(c.rows)
		if err := c.run(f); err == nil {
			t.Fatalf("%s: want a refusal", name)
		}
		if err := f.svc.worldSwitchRefusal("s1", c.world); err != nil {
			t.Fatalf("%s: mark left behind: %v", name, err)
		}
	}
}

// The deletion reads the server again right before it deletes: a world made
// active during its snapshot is refused there, and nothing is deleted.
func TestWorldDeletionRechecksTheActiveWorldAfterItsSnapshot(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.onCreate = func() {
		srv := f.fc.m["s1"]
		srv.Properties = map[string]string{"level-name": "smp"}
		f.fc.m["s1"] = srv
	}
	if st := status.Convert(f.deleteWorld("smp")); st.Code() != codes.FailedPrecondition || st.Message() != "cannot delete the active world" {
		t.Fatalf("got %v %q, want the active-world refusal", st.Code(), st.Message())
	}
	if want := []string{"snapshot"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v — the active world must never be deleted", f.r.calls)
	}
	if !f.as.hasAction("s1", "world.delete_failed") {
		t.Fatal("the refused deletion is not in the activity log")
	}
}

// Deleting a world removes its dimensions too, so one of them being the
// active world refuses it like the overworld would.
func TestWorldDeletionRefusedWhenAnActiveDimensionGoesWithIt(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	srv := f.fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "smp_nether"}
	f.fc.m["s1"] = srv
	want := `cannot delete "smp": "smp_nether", deleted with it, is the active world`
	if st := status.Convert(f.deleteWorld("smp")); st.Code() != codes.FailedPrecondition || st.Message() != want {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), want)
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("calls = %v", f.r.calls)
	}
}

// A listing that fails after the world is deleted does not make the deletion
// a failed one in the activity log (B7a review, M1).
func TestWorldDeletionLoggedDoneWhenOnlyTheListingFails(t *testing.T) {
	f, wr := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	wr.listErr = errors.New("node busy")
	if st := status.Convert(f.deleteWorld("smp")); st.Code() != codes.Unavailable || st.Message() != worldDeletedListFailedText {
		t.Fatalf("got %v %q, want %q — the world is gone, only the list is not", st.Code(), st.Message(), worldDeletedListFailedText)
	}
	if !f.as.hasAction("s1", "world.delete") || f.as.hasAction("s1", "world.delete_failed") {
		t.Fatal("the world was deleted: want world.delete, not world.delete_failed")
	}
}

// Every audit write gets a context made where it is used: one made before a
// long snapshot would be spent by the time the change is logged (B7a review,
// M5).
func TestWorldResetLogsWithAFreshContextAfterALongSnapshot(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	f.svc.auditWriteTimeout = 20 * time.Millisecond
	f.r.createDelay = 60 * time.Millisecond
	if err := f.reset(); err != nil {
		t.Fatal(err)
	}
	if f.as.lastCtxErrAtCall != nil {
		t.Fatalf("the reset was logged with a spent context: %v", f.as.lastCtxErrAtCall)
	}
}

// A switch already past its early check when a world change is marked is
// refused where it writes: the mark and the level-name write share a lock, so
// the write lands before the mark — where the change's own re-read sees it —
// or sees it (B7a delta review, M1).
func TestAWorldSwitchInFlightSeesAMarkSetMeanwhile(t *testing.T) {
	f, wr := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	var unmark func()
	wr.onRead = func() { // Set active reads smp/level.dat after its early check
		if unmark == nil {
			unmark = f.svc.markWorldChange("s1", worldChange{world: "smp"})
		}
	}
	if st := status.Convert(f.setActive("smp")); st.Code() != codes.FailedPrecondition || st.Message() != worldBeingDeletedText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), worldBeingDeletedText)
	}
	if got := activeWorld(f.fc.m["s1"]); got != "world" {
		t.Fatalf("level-name = %q — the switch landed on a world being deleted", got)
	}
	unmark()
}

// The reset holds the world that was active when it began — not "world" —
// and switching to that same world stays allowed (B7a delta review 3, M3).
func TestAResetHoldsTheWorldItResets(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	srv := f.fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "smp"}
	f.fc.m["s1"] = srv
	let, reached := f.holdSnapshot()
	defer let()
	if st := status.Convert(f.reset()); st.Code() != codes.DeadlineExceeded {
		t.Fatalf("got %v %q, want the reset running", st.Code(), st.Message())
	}
	reached()
	if err := f.setActive("smp"); err != nil {
		t.Fatalf("re-selecting the world being reset: %v", err)
	}
	if st := status.Convert(f.setActive("world")); st.Code() != codes.FailedPrecondition || st.Message() != worldResetRunningText {
		t.Fatalf("switching away: got %v %q, want %q", st.Code(), st.Message(), worldResetRunningText)
	}
	let()
	f.waitGuardFree(t)
}

// A level-name write happens under worldChangeMu — the lock the marks are
// stored under — and only a level-name write: other settings do not queue
// behind it (B7a delta review 3, M2).
func TestLevelNameWritesHoldTheWorldChangeLock(t *testing.T) {
	f, _ := newWorldOpFixture(rowsOf(backup.KindAuto, 2*gib))
	var held []bool
	f.fc.beforePropsWrite = func(string) {
		free := f.svc.worldChangeMu.TryLock()
		if free {
			f.svc.worldChangeMu.Unlock()
		}
		held = append(held, !free)
	}
	if err := f.setActive("smp"); err != nil {
		t.Fatal(err)
	}
	if err := f.saveProps(map[string]string{"level-name": "other"}); err != nil {
		t.Fatal(err)
	}
	if err := f.saveProps(map[string]string{"difficulty": "hard"}); err != nil {
		t.Fatal(err)
	}
	if want := []bool{true, true, false}; !reflect.DeepEqual(held, want) {
		t.Fatalf("lock held during the writes = %v, want %v (Set active, a level-name save, another save)", held, want)
	}
}
