package api

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// R-N4 B8 (ADR-0102 §5, bak-11): a version change runs like a restore — its
// checks and the snapshot's space are decided before the answer, then the
// server's files are snapshotted ("Before version change", 72 hours) and the
// type and version written, detached and under the lock. A large server's
// snapshot used to hold the request until the panel gave up.

func (f snapshotFixture) changeVersion(version string) (*pb.Server, error) {
	return f.svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "PAPER", Version: version})
}

func TestVersionChangeTakesASafetySnapshotFirst(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	before := time.Now()
	var versionAtSnapshot string
	f.r.onCreate = func() { versionAtSnapshot = f.fc.m["s1"].Version }
	got, err := f.changeVersion("1.21.4")
	if err != nil {
		t.Fatal(err)
	}
	if got.GetVersion() != "1.21.4" || f.fc.m["s1"].Version != "1.21.4" {
		t.Fatalf("answered %q, stored %q — want 1.21.4", got.GetVersion(), f.fc.m["s1"].Version)
	}
	if versionAtSnapshot != "1.21.11" {
		t.Fatalf("the version was %q when the files were saved — want the old one, 1.21.11", versionAtSnapshot)
	}
	if want := []string{"snapshot"}; !reflect.DeepEqual(f.r.calls, want) || len(f.r.unlocked) != 0 {
		t.Fatalf("calls = %v (outside the lock: %v), want %v under the lock", f.r.calls, f.r.unlocked, want)
	}
	snap := f.snapshotRow()
	if snap == nil || snap.Kind != backup.KindPreop || snap.Reason != backup.ReasonVersionChange {
		t.Fatalf("snapshot row = %+v, want kind preop, reason version-change", snap)
	}
	if snap.ExpiresAt == nil || snap.ExpiresAt.Before(before.Add(backup.PreopTTL)) {
		t.Fatalf("snapshot expires %v, want 72 hours from now", snap.ExpiresAt)
	}
	if !f.as.hasAction("s1", "settings.version") {
		t.Fatal("the change is not in the activity log")
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard stayed held after the change")
	}
}

// Refused before anything is touched — and before the answer "started" — with
// the numbers, and the guard is let go.
func TestVersionChangeBudgetRefusalTouchesNothing(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindManual, 3*gib, 25*gib)) // 28 + 3 > 30
	// Before the answer means before the lock: a boot holding it would push a
	// refusal decided under it past the handoff, and the answer would say
	// "started" over a change that is refused (B8 review, I1).
	f.ctl.onLock = func() { t.Error("the budget refusal waited for the lifecycle lock") }
	st := status.Convert(ignoreServer(f.changeVersion("1.21.4")))
	if st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "before changing the version") || !strings.Contains(st.Message(), "use 28.0 GB of the 30.0 GB") {
		t.Fatalf("got %v %q, want the budget refusal with the numbers", st.Code(), st.Message())
	}
	if len(f.r.calls) != 0 || f.fc.m["s1"].Version != "1.21.11" {
		t.Fatalf("calls %v, stored %q — a refused change touches nothing", f.r.calls, f.fc.m["s1"].Version)
	}
	if len(f.as.inserted) != 0 {
		t.Fatalf("activity log = %+v — a change refused before it started writes no line", f.as.inserted)
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard stayed held after the refusal")
	}
}

// ignoreServer drops the answer, keeping the error.
func ignoreServer(_ *pb.Server, err error) error { return err }

// No snapshot, no change: the version stays, and the refusal is in the
// activity log — once.
func TestVersionChangeNotDoneWhenTheSnapshotFails(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.createErr = fmt.Errorf("node disk full")
	if st := status.Convert(ignoreServer(f.changeVersion("1.21.4"))); st.Code() != codes.FailedPrecondition || st.Message() != versionSnapshotFailedText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), versionSnapshotFailedText)
	}
	if f.fc.m["s1"].Version != "1.21.11" {
		t.Fatalf("stored %q — changed without a safety snapshot", f.fc.m["s1"].Version)
	}
	if !f.as.hasAction("s1", "settings.version_refused") || f.as.hasAction("s1", "settings.version_failed") || f.as.hasAction("s1", "settings.version") {
		t.Fatalf("activity log = %+v, want exactly settings.version_refused", f.as.inserted)
	}
}

// A server with no data directory has nothing to save: the change goes ahead.
func TestVersionChangeWithoutASnapshotWhenTheServerHasNoFiles(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.createErr = fmt.Errorf("%w: s1", backup.ErrNoData)
	if _, err := f.changeVersion("1.21.4"); err != nil {
		t.Fatal(err)
	}
	if f.fc.m["s1"].Version != "1.21.4" {
		t.Fatalf("stored %q, want 1.21.4", f.fc.m["s1"].Version)
	}
	if !f.as.hasAction("s1", "settings.version_without_snapshot") || !f.as.hasAction("s1", "settings.version") {
		t.Fatalf("activity log = %+v, want settings.version_without_snapshot and settings.version", f.as.inserted)
	}
}

// A snapshot that outlasts the handoff answers "still running" — the change
// finishes on its own, with its guard held until then (bak-11: a large
// server's snapshot held the request until the panel gave up).
func TestVersionChangeStillRunningFinishesOnItsOwn(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	let, reached := f.holdSnapshot()
	defer let()
	if st := status.Convert(ignoreServer(f.changeVersion("1.21.4"))); st.Code() != codes.DeadlineExceeded || st.Message() != versionStillRunningText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), versionStillRunningText)
	}
	reached()
	if !f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard was let go while the change still ran")
	}
	let()
	f.waitGuardFree(t)
	if f.fc.m["s1"].Version != "1.21.4" || !f.as.hasAction("s1", "settings.version") {
		t.Fatalf("stored %q; activity log %+v", f.fc.m["s1"].Version, f.as.inserted)
	}
}

// The checks run again under the lock, before the snapshot: a server woken
// between the answer's check and the lock is refused there — no snapshot, no
// change, and the log says the change failed.
func TestVersionChangeChecksAgainUnderTheLock(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.ctl.onLock = func() {
		srv := f.fc.m["s1"]
		srv.State = "starting"
		f.fc.m["s1"] = srv
	}
	if st := status.Convert(ignoreServer(f.changeVersion("1.21.4"))); st.Code() != codes.FailedPrecondition || st.Message() != versionStoppedFirstText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), versionStoppedFirstText)
	}
	if len(f.r.calls) != 0 || f.fc.m["s1"].Version != "1.21.11" {
		t.Fatalf("calls %v, stored %q — want neither a snapshot nor a change", f.r.calls, f.fc.m["s1"].Version)
	}
	if !f.as.hasAction("s1", "settings.version_failed") {
		t.Fatalf("activity log = %+v, want settings.version_failed", f.as.inserted)
	}
}

// And once more right before the write: a network attach does not wait for
// the lifecycle lock, so a type a backend cannot run is refused after the
// snapshot rather than written.
func TestVersionChangeChecksAgainBeforeTheWrite(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.onCreate = func() {
		srv := f.fc.m["s1"]
		srv.NetworkID = "net-1" // attached during the snapshot
		f.fc.m["s1"] = srv
	}
	_, err := f.svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "VANILLA", Version: "1.21.4"})
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "network backend") {
		t.Fatalf("got %v %q, want the network backend refusal", st.Code(), st.Message())
	}
	if f.fc.m["s1"].Type != "PAPER" {
		t.Fatalf("stored type %q — want PAPER unchanged", f.fc.m["s1"].Type)
	}
	if !f.as.hasAction("s1", "settings.version_failed") || f.as.hasAction("s1", "settings.version") {
		t.Fatalf("activity log = %+v, want settings.version_failed only", f.as.inserted)
	}
}

// The same for a resize, which takes neither the guard nor the lock: a modded
// core's RAM floor is checked again right before the write.
func TestVersionChangeChecksTheRAMFloorBeforeTheWrite(t *testing.T) {
	f := newSnapshotFixture(rowsOf(backup.KindAuto, 2*gib))
	srv := f.fc.m["s1"]
	srv.RamMB = 4096
	f.fc.m["s1"] = srv
	f.r.onCreate = func() {
		srv := f.fc.m["s1"]
		srv.RamMB = 2048 // resized down during the snapshot
		f.fc.m["s1"] = srv
	}
	_, err := f.svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "FORGE", Version: "1.20.1"})
	if st := status.Convert(err); st.Code() != codes.InvalidArgument || st.Message() != errModdedRAM {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), errModdedRAM)
	}
	if f.fc.m["s1"].Type != "PAPER" {
		t.Fatalf("stored type %q — want PAPER unchanged", f.fc.m["s1"].Type)
	}
}

// The admin console's change runs the same way, and its activity-log lines —
// a refusal included — are the server's account's, not the admin's.
func TestAdminVersionChangeLogsForTheServersAccount(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
	vbr := &versionBackupRouter{failBackup: true}
	as := &fakeAuditStore{}
	svc := powerSvc(fc, vbr, nil, nil, false, nil, nil, as)
	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"})
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != versionSnapshotFailedText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), versionSnapshotFailedText)
	}
	if fc.m["s1"].Type != "PAPER" {
		t.Fatalf("stored type %q — changed without a snapshot", fc.m["s1"].Type)
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "settings.version_refused" || as.inserted[0].AccountID != "a1" {
		t.Fatalf("activity log = %+v, want one settings.version_refused for account a1", as.inserted)
	}
	// The owner reads it in their log: it says an admin did it (B8 review, M2).
	if !strings.HasSuffix(as.inserted[0].Detail, " (admin)") {
		t.Fatalf("refusal detail %q — want it marked (admin)", as.inserted[0].Detail)
	}
}
