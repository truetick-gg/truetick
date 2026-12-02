package api

import (
	"context"
	"os"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// R-N4 B2 (ADR-0089 D05, ADR-0102): the operations that replace or delete a
// server's world — reset, delete world, import, version change — take the
// per-server guard that backups and restore already take. Before, only
// restore did: "Back up now" then "Reset" had the reset delete the world while
// the snapshot was still reading it — the owner kept neither the world nor
// the backup.

// guardProbeRouter reports, from inside each destructive call, whether the
// guard was held — the operation must hold it for its whole run.
type guardProbeRouter struct {
	fakeRouter
	svc                           *Service
	resetCalled, backupCalled     bool
	heldDuringReset, heldDuringBk bool
}

func (r *guardProbeRouter) ResetWorld(_ context.Context, id string) error {
	r.resetCalled = true
	r.heldDuringReset = r.svc.BackupOpBusy(id)
	return nil
}

func (r *guardProbeRouter) CreateBackup(_ context.Context, id, _ string) (cluster.BackupMeta, error) {
	r.backupCalled = true
	r.heldDuringBk = r.svc.BackupOpBusy(id)
	return cluster.BackupMeta{ID: "b1", ServerID: id, CreatedAtUnix: 1}, nil
}

// lockProbeCtl records, each time an operation enters the lifecycle lock,
// whether it already held the guard. The guard comes first: a refused caller
// hears "busy" at once instead of after waiting for the lock (a start holds it
// through its whole readiness loop), and a refusal never takes the lock.
type lockProbeCtl struct {
	fakeCtl
	svc        *Service
	heldAtLock []bool
	// onLock, when set, runs as the lock is entered — after the early checks
	// passed — to change what they read, as a racing wake or a role change
	// would (see TestDestructiveOpsInLockChecksAreTheAuthority).
	onLock func()
}

func (c *lockProbeCtl) WithServerLock(id string, fn func() error) error {
	c.heldAtLock = append(c.heldAtLock, c.svc.BackupOpBusy(id))
	if c.onLock != nil {
		c.onLock()
	}
	return fn()
}

func probeSvc(fc *fakeCache, fm *fakeMembers) (*Service, *guardProbeRouter, *lockProbeCtl) {
	r, ctl := &guardProbeRouter{}, &lockProbeCtl{}
	if fm == nil {
		fm = &fakeMembers{}
	}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm, 0, 0, 0, "", nil, nil, false, "", nil, 0, r)
	r.svc, ctl.svc = svc, svc
	return svc, r, ctl
}

func oneServer(state string) *fakeCache {
	return &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a", State: state, Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
}

func wantBusy(t *testing.T, op string, err error) {
	t.Helper()
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition || st.Message() != opBusyText {
		t.Fatalf("%s while the guard is held: %v %q, want FailedPrecondition %q", op, st.Code(), st.Message(), opBusyText)
	}
}

func wantHeldAtLock(t *testing.T, op string, ctl *lockProbeCtl) {
	t.Helper()
	if len(ctl.heldAtLock) != 1 || !ctl.heldAtLock[0] {
		t.Fatalf("%s entered the lifecycle lock %d time(s), guard held on entry: %v — want once, with the guard already held", op, len(ctl.heldAtLock), ctl.heldAtLock)
	}
}

// deleteWorldFixture: server s1 of account acct in the given state, with a
// non-active world "old" whose deletion is recorded.
func deleteWorldFixture(t *testing.T, state string, fm *fakeMembers) (*Service, *[]string, *lockProbeCtl) {
	t.Helper()
	fc := newFakeCache()
	fc.put("s1", "acct", state)
	fr := &worldsRouter{}
	var deleted []string
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path == "old/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	fr.deleteFile = func(_ context.Context, _, path string) error {
		deleted = append(deleted, path)
		return nil
	}
	if fm == nil {
		fm = &fakeMembers{}
	}
	ctl := &lockProbeCtl{}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	ctl.svc = svc
	return svc, &deleted, ctl
}

// adminVersionFixture: the admin path, with the guard and lock probes.
func adminVersionFixture(state string) (*Service, *guardProbeRouter, *lockProbeCtl, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: state, Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
	r, ctl := &guardProbeRouter{}, &lockProbeCtl{}
	svc := powerSvc(fc, r, nil, nil, false, nil, nil, &fakeAuditStore{})
	svc.ctl = ctl
	r.svc, ctl.svc = svc, svc
	return svc, r, ctl, fc
}

func TestDestructiveOpsRefuseWhileTheGuardIsHeld(t *testing.T) {
	t.Run("reset world", func(t *testing.T) {
		svc, r, ctl := probeSvc(oneServer("hibernated"), nil)
		release, _ := svc.BackupOpTryAcquire("s1")
		defer release()
		_, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
		wantBusy(t, "ResetServerWorld", err)
		if r.resetCalled || len(ctl.heldAtLock) != 0 {
			t.Fatalf("reset=%v lock entries=%d — a refused reset must touch nothing", r.resetCalled, len(ctl.heldAtLock))
		}
	})
	t.Run("delete world", func(t *testing.T) {
		svc, deleted, ctl := deleteWorldFixture(t, "hibernated", nil)
		release, _ := svc.BackupOpTryAcquire("s1")
		defer release()
		_, err := svc.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "old"})
		wantBusy(t, "DeleteServerWorld", err)
		if len(*deleted) != 0 || len(ctl.heldAtLock) != 0 {
			t.Fatalf("deleted %v, lock entries %d — a refused delete must touch nothing", *deleted, len(ctl.heldAtLock))
		}
	})
	t.Run("version change", func(t *testing.T) {
		svc, r, ctl := probeSvc(oneServer("hibernated"), nil)
		release, _ := svc.BackupOpTryAcquire("s1")
		defer release()
		_, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.4"})
		wantBusy(t, "UpdateServerVersion", err)
		if r.backupCalled || len(ctl.heldAtLock) != 0 {
			t.Fatalf("snapshot=%v lock entries=%d — a refused version change must touch nothing", r.backupCalled, len(ctl.heldAtLock))
		}
	})
	t.Run("admin version change", func(t *testing.T) {
		svc, r, ctl, fc := adminVersionFixture("hibernated")
		release, _ := svc.BackupOpTryAcquire("s1")
		defer release()
		_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"})
		wantBusy(t, "AdminSetServerVersion", err)
		if r.backupCalled || fc.m["s1"].Type != "PAPER" || len(ctl.heldAtLock) != 0 {
			t.Fatalf("snapshot=%v type=%q lock entries=%d — a refused version change must touch nothing", r.backupCalled, fc.m["s1"].Type, len(ctl.heldAtLock))
		}
	})
}

func TestDestructiveOpsHoldTheGuardWhileTheyRun(t *testing.T) {
	t.Run("reset world", func(t *testing.T) {
		svc, r, ctl := probeSvc(oneServer("hibernated"), nil)
		if _, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"}); err != nil {
			t.Fatal(err)
		}
		if !r.resetCalled || !r.heldDuringReset {
			t.Fatalf("reset ran without the guard (called=%v held=%v)", r.resetCalled, r.heldDuringReset)
		}
		wantHeldAtLock(t, "ResetServerWorld", ctl)
		if svc.BackupOpBusy("s1") {
			t.Fatal("the guard stayed held after the reset returned")
		}
	})
	t.Run("delete world", func(t *testing.T) {
		svc, deleted, ctl := deleteWorldFixture(t, "hibernated", nil)
		held := false
		svc.router.(*worldsRouter).deleteFile = func(_ context.Context, id, path string) error {
			held = svc.BackupOpBusy(id)
			*deleted = append(*deleted, path)
			return nil
		}
		if _, err := svc.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "old"}); err != nil {
			t.Fatal(err)
		}
		if len(*deleted) == 0 || !held {
			t.Fatalf("delete ran without the guard (deleted=%v held=%v)", *deleted, held)
		}
		wantHeldAtLock(t, "DeleteServerWorld", ctl)
		if svc.BackupOpBusy("s1") {
			t.Fatal("the guard stayed held after the delete returned")
		}
	})
	t.Run("version change", func(t *testing.T) {
		svc, r, ctl := probeSvc(oneServer("hibernated"), nil)
		if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.4"}); err != nil {
			t.Fatal(err)
		}
		if !r.backupCalled || !r.heldDuringBk {
			t.Fatalf("the pre-change snapshot ran without the guard (called=%v held=%v)", r.backupCalled, r.heldDuringBk)
		}
		wantHeldAtLock(t, "UpdateServerVersion", ctl)
		if svc.BackupOpBusy("s1") {
			t.Fatal("the guard stayed held after the version change returned")
		}
	})
	t.Run("admin version change", func(t *testing.T) {
		svc, r, ctl, fc := adminVersionFixture("hibernated")
		if _, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"}); err != nil {
			t.Fatal(err)
		}
		if !r.backupCalled || !r.heldDuringBk || fc.m["s1"].Type != "PURPUR" {
			t.Fatalf("the admin change ran without the guard (snapshot=%v held=%v type=%q)", r.backupCalled, r.heldDuringBk, fc.m["s1"].Type)
		}
		wantHeldAtLock(t, "AdminSetServerVersion", ctl)
		if svc.BackupOpBusy("s1") {
			t.Fatal("the guard stayed held after the admin version change returned")
		}
	})
}

// A stranger never learns whether someone else's server is busy: ownership is
// checked before the guard (the same order RestoreBackup uses).
func TestDestructiveOpsCheckOwnershipBeforeTheGuard(t *testing.T) {
	svc, _, _ := probeSvc(oneServer("hibernated"), nil)
	release, _ := svc.BackupOpTryAcquire("s1")
	defer release()
	_, err := svc.ResetServerWorld(ownerCtx("intruder"), &pb.ResetServerWorldRequest{Id: "s1"})
	if c := status.Code(err); c != codes.NotFound && c != codes.PermissionDenied {
		t.Fatalf("a stranger got %v %q — the busy answer must not reach them", c, status.Convert(err).Message())
	}
}

// Reset and delete world are owner-only. A member hears that at once — not
// "busy, try again" while a backup runs and then "owner only" on the retry —
// and never claims the guard, so a backup of the server is not refused
// because of a request that was never going to run (R-N4 B2 review, M2).
func TestDestructiveOpsRefuseAMemberBeforeTheGuard(t *testing.T) {
	member := &fakeMembers{roles: map[string]map[string]string{"a": {"u-member": "member"}, "acct": {"u-member": "member"}}}
	wantOwnerOnly := func(t *testing.T, op string, err error, svc *Service, ctl *lockProbeCtl) {
		t.Helper()
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("%s by a member: %v %q, want PermissionDenied", op, status.Code(err), status.Convert(err).Message())
		}
		if len(ctl.heldAtLock) != 0 || svc.BackupOpBusy("s1") {
			t.Fatalf("%s by a member entered the lock %d time(s), guard left held=%v", op, len(ctl.heldAtLock), svc.BackupOpBusy("s1"))
		}
	}
	t.Run("reset world, guard free", func(t *testing.T) {
		svc, r, ctl := probeSvc(oneServer("hibernated"), member)
		_, err := svc.ResetServerWorld(userCtx("a", "u-member"), &pb.ResetServerWorldRequest{Id: "s1"})
		wantOwnerOnly(t, "ResetServerWorld", err, svc, ctl)
		if r.resetCalled {
			t.Fatal("a member reset the world")
		}
	})
	t.Run("reset world, guard held", func(t *testing.T) {
		svc, _, ctl := probeSvc(oneServer("hibernated"), member)
		release, _ := svc.BackupOpTryAcquire("s1")
		_, err := svc.ResetServerWorld(userCtx("a", "u-member"), &pb.ResetServerWorldRequest{Id: "s1"})
		release()
		wantOwnerOnly(t, "ResetServerWorld", err, svc, ctl)
	})
	t.Run("delete world, guard held", func(t *testing.T) {
		svc, deleted, ctl := deleteWorldFixture(t, "hibernated", member)
		release, _ := svc.BackupOpTryAcquire("s1")
		_, err := svc.DeleteServerWorld(userCtx("acct", "u-member"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "old"})
		release()
		wantOwnerOnly(t, "DeleteServerWorld", err, svc, ctl)
		if len(*deleted) != 0 {
			t.Fatalf("a member deleted %v", *deleted)
		}
	})
}

// A running, starting or stopping server is refused with the operation's own
// "stop the server" answer before the guard: while a backup runs the owner is
// not told "busy, try again" only to be told to stop the server after the
// wait, and a starting server is not held busy while the refused operation
// waits behind the start for the lifecycle lock (R-N4 B2 review, M1).
func TestDestructiveOpsRefuseALiveServerBeforeTheGuard(t *testing.T) {
	for _, state := range []string{"running", "starting", "stopping"} {
		t.Run(state, func(t *testing.T) {
			wantStopFirst := func(t *testing.T, op, want string, err error, svc *Service, ctl *lockProbeCtl) {
				t.Helper()
				st := status.Convert(err)
				if st.Code() != codes.FailedPrecondition || st.Message() != want {
					t.Fatalf("%s on a %s server with the guard held: %v %q, want FailedPrecondition %q", op, state, st.Code(), st.Message(), want)
				}
				if len(ctl.heldAtLock) != 0 {
					t.Fatalf("%s on a %s server entered the lifecycle lock", op, state)
				}
			}
			svc, _, ctl := probeSvc(oneServer(state), nil)
			release, _ := svc.BackupOpTryAcquire("s1")
			_, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
			wantStopFirst(t, "ResetServerWorld", resetStoppedFirstText, err, svc, ctl)
			_, err = svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.4"})
			wantStopFirst(t, "UpdateServerVersion", versionStoppedFirstText, err, svc, ctl)
			release()

			wsvc, deleted, wctl := deleteWorldFixture(t, state, nil)
			release, _ = wsvc.BackupOpTryAcquire("s1")
			_, err = wsvc.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "old"})
			release()
			wantStopFirst(t, "DeleteServerWorld", deleteWorldStoppedFirstText, err, wsvc, wctl)
			if len(*deleted) != 0 {
				t.Fatalf("deleted %v on a %s server", *deleted, state)
			}

			asvc, _, actl, _ := adminVersionFixture(state)
			release, _ = asvc.BackupOpTryAcquire("s1")
			_, err = asvc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"})
			release()
			wantStopFirst(t, "AdminSetServerVersion", versionStoppedFirstText, err, asvc, actl)
		})
	}
}

// The checks under the lifecycle lock are the authority; the early ones only
// answer sooner (R-N4 B2 delta review, I-1). Between the two a player's join
// can wake the server — the wake holds the lock through its readiness — or an
// owner can be demoted. Each case passes the early checks, then changes the
// row or the role as the lock is entered: the operation must still refuse and
// touch nothing. With the early checks in place no other test reaches the
// in-lock ones, so deleting those would otherwise leave every test green (the
// same gap TestRestoreBackupInLockGateIsRaceSafeAuthority closes for restore).
func TestDestructiveOpsInLockChecksAreTheAuthority(t *testing.T) {
	wake := func(fc *fakeCache) func() {
		return func() {
			srv := fc.m["s1"]
			srv.State = "starting"
			fc.m["s1"] = srv
		}
	}
	wantRefused := func(t *testing.T, op string, err error, code codes.Code, msg string) {
		t.Helper()
		st := status.Convert(err)
		if st.Code() != code || (msg != "" && st.Message() != msg) {
			t.Fatalf("%s: %v %q, want %v %q", op, st.Code(), st.Message(), code, msg)
		}
	}
	t.Run("reset world, woken", func(t *testing.T) {
		fc := oneServer("hibernated")
		svc, r, ctl := probeSvc(fc, nil)
		ctl.onLock = wake(fc)
		_, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
		wantRefused(t, "ResetServerWorld", err, codes.FailedPrecondition, resetStoppedFirstText)
		if r.resetCalled {
			t.Fatal("reset the world of a server that woke up")
		}
	})
	t.Run("reset world, demoted", func(t *testing.T) {
		fm := &fakeMembers{roles: map[string]map[string]string{"a": {"u1": "owner"}}}
		svc, r, ctl := probeSvc(oneServer("hibernated"), fm)
		ctl.onLock = func() { fm.roles["a"]["u1"] = "member" }
		_, err := svc.ResetServerWorld(userCtx("a", "u1"), &pb.ResetServerWorldRequest{Id: "s1"})
		wantRefused(t, "ResetServerWorld", err, codes.PermissionDenied, "")
		if r.resetCalled {
			t.Fatal("a demoted owner reset the world")
		}
	})
	t.Run("delete world, woken", func(t *testing.T) {
		svc, deleted, ctl := deleteWorldFixture(t, "hibernated", nil)
		ctl.onLock = wake(svc.cache.(*fakeCache))
		_, err := svc.DeleteServerWorld(ownerCtx("acct"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "old"})
		wantRefused(t, "DeleteServerWorld", err, codes.FailedPrecondition, deleteWorldStoppedFirstText)
		if len(*deleted) != 0 {
			t.Fatalf("deleted %v on a server that woke up", *deleted)
		}
	})
	t.Run("delete world, demoted", func(t *testing.T) {
		fm := &fakeMembers{roles: map[string]map[string]string{"acct": {"u1": "owner"}}}
		svc, deleted, ctl := deleteWorldFixture(t, "hibernated", fm)
		ctl.onLock = func() { fm.roles["acct"]["u1"] = "member" }
		_, err := svc.DeleteServerWorld(userCtx("acct", "u1"), &pb.DeleteServerWorldRequest{Id: "s1", Name: "old"})
		wantRefused(t, "DeleteServerWorld", err, codes.PermissionDenied, "")
		if len(*deleted) != 0 {
			t.Fatalf("a demoted owner deleted %v", *deleted)
		}
	})
	t.Run("version change, woken", func(t *testing.T) {
		fc := oneServer("hibernated")
		svc, r, ctl := probeSvc(fc, nil)
		ctl.onLock = wake(fc)
		_, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{Id: "s1", Type: "PURPUR", Version: "1.21.4"})
		wantRefused(t, "UpdateServerVersion", err, codes.FailedPrecondition, versionStoppedFirstText)
		if r.backupCalled || fc.m["s1"].Type != "PAPER" {
			t.Fatalf("changed the version of a server that woke up (snapshot=%v type=%q)", r.backupCalled, fc.m["s1"].Type)
		}
	})
	t.Run("admin version change, woken", func(t *testing.T) {
		svc, r, ctl, fc := adminVersionFixture("hibernated")
		ctl.onLock = wake(fc)
		_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"})
		wantRefused(t, "AdminSetServerVersion", err, codes.FailedPrecondition, versionStoppedFirstText)
		if r.backupCalled || fc.m["s1"].Type != "PAPER" {
			t.Fatalf("changed the version of a server that woke up (snapshot=%v type=%q)", r.backupCalled, fc.m["s1"].Type)
		}
	})
}
