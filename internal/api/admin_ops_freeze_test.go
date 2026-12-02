package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// fakeAdminOpsStore implements AdminOpsStore for the freeze-precheck tests
// (admin-ops, slice 3, Task 2). frozenErr simulates a store-read failure to
// exercise the FAIL-OPEN contract: an error must be treated as NOT frozen.
type fakeAdminOpsStore struct {
	frozen    bool
	frozenErr error

	// setCalls records every SetAccountFrozen invocation, in call order
	// (admin-ops, slice 3, Task 3: AdminSetAccountFrozen tests assert the
	// exact (account, reason, frozen) tuple passed through).
	setCalls []fakeSetFrozenCall
	setErr   error

	// notifications records every InsertNotification call, in call order
	// (admin-ops, slice 3, Task 4: AdminResizeServerRam's notifyOwner call).
	notifications []store.Notification
}

// fakeSetFrozenCall is one recorded SetAccountFrozen call.
type fakeSetFrozenCall struct {
	Account string
	Reason  string
	Frozen  bool
}

func (f *fakeAdminOpsStore) AccountFrozen(_ context.Context, _ string) (bool, string, error) {
	if f.frozenErr != nil {
		return false, "", f.frozenErr
	}
	return f.frozen, "", nil
}
func (f *fakeAdminOpsStore) SetAccountFrozen(_ context.Context, accountID, reason string, frozen bool) error {
	f.setCalls = append(f.setCalls, fakeSetFrozenCall{Account: accountID, Reason: reason, Frozen: frozen})
	return f.setErr
}
func (f *fakeAdminOpsStore) InsertNotification(_ context.Context, n store.Notification) error {
	f.notifications = append(f.notifications, n)
	return nil
}

// freezeSvc builds a fully-wired Service (funded wallet, real router fake) with
// the given AdminOpsStore. nil ao leaves the freeze pre-check off (mirrors
// production before SetAdminOpsStore is called).
func freezeSvc(fc *fakeCache, fr *fakeRouter, ao AdminOpsStore) *Service {
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{},
		&fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	if ao != nil {
		svc.SetAdminOpsStore(ao)
	}
	return svc
}

// TestFreezeGateBlocksCreateServer verifies CreateServer refuses a frozen
// account with FailedPrecondition and never reaches the router.
func TestFreezeGateBlocksCreateServer(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{}
	svc := freezeSvc(fc, fr, &fakeAdminOpsStore{frozen: true})

	_, err := svc.CreateServer(ownerCtx("acc-frozen"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", AccountId: "acc-frozen", RamMb: 2048,
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("CreateServer on frozen account: code = %v, want FailedPrecondition (err=%v)", status.Code(err), err)
	}
	if fr.provisioned != "" {
		t.Fatalf("frozen account's server was provisioned: %q", fr.provisioned)
	}
}

// TestFreezeGateBlocksStartServer verifies StartServer refuses a frozen
// account's server with FailedPrecondition and never reaches the router.
func TestFreezeGateBlocksStartServer(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "acc-frozen"}}}
	fr := &fakeRouter{}
	svc := freezeSvc(fc, fr, &fakeAdminOpsStore{frozen: true})

	_, err := svc.StartServer(ownerCtx("acc-frozen"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("StartServer on frozen account: code = %v, want FailedPrecondition (err=%v)", status.Code(err), err)
	}
	if fr.started != "" {
		t.Fatalf("frozen account's server was started: %q", fr.started)
	}
}

// TestFreezeGateBlocksRestartServer verifies RestartServer refuses a frozen
// account's server with FailedPrecondition and never reaches the router.
func TestFreezeGateBlocksRestartServer(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "running", AccountID: "acc-frozen"}}}
	fr := &fakeRouter{}
	svc := freezeSvc(fc, fr, &fakeAdminOpsStore{frozen: true})

	_, err := svc.RestartServer(ownerCtx("acc-frozen"), &pb.RestartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("RestartServer on frozen account: code = %v, want FailedPrecondition (err=%v)", status.Code(err), err)
	}
	if fr.restarted != "" {
		t.Fatalf("frozen account's server was restarted: %q", fr.restarted)
	}
}

// TestFreezeGateUnfrozenPassesThrough verifies all three RPCs proceed to the
// router fake normally when the account is not frozen.
func TestFreezeGateUnfrozenPassesThrough(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s-start":   {ID: "s-start", State: "hibernated", AccountID: "acc-ok"},
		"s-restart": {ID: "s-restart", State: "running", AccountID: "acc-ok"},
	}}
	fr := &fakeRouter{}
	svc := freezeSvc(fc, fr, &fakeAdminOpsStore{frozen: false})
	ctx := ownerCtx("acc-ok")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s-create", Hostname: "h", AccountId: "acc-ok", RamMb: 2048}); err != nil {
		t.Fatalf("CreateServer unfrozen: %v", err)
	}
	if fr.provisioned != "s-create" {
		t.Fatalf("provisioned = %q, want s-create", fr.provisioned)
	}
	if _, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "s-start"}); err != nil {
		t.Fatalf("StartServer unfrozen: %v", err)
	}
	if fr.started != "s-start" {
		t.Fatalf("started = %q, want s-start", fr.started)
	}
	if _, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s-restart"}); err != nil {
		t.Fatalf("RestartServer unfrozen: %v", err)
	}
	if fr.restarted != "s-restart" {
		t.Fatalf("restarted = %q, want s-restart", fr.restarted)
	}
	if fr.restartedBlocking != "" {
		t.Fatalf("blocking Restart must not be called, got %q", fr.restartedBlocking)
	}
}

// TestFreezeGateNilAdminOpsStoreSkipsCheck verifies a nil AdminOpsStore (the
// setter never called — production default before this task's wiring, and
// every pre-existing test in this package) leaves the freeze pre-check off:
// CreateServer/StartServer/RestartServer behave exactly as before this task.
func TestFreezeGateNilAdminOpsStoreSkipsCheck(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "acc-x"}}}
	fr := &fakeRouter{}
	svc := freezeSvc(fc, fr, nil)
	ctx := ownerCtx("acc-x")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s2", Hostname: "h", AccountId: "acc-x", RamMb: 2048}); err != nil {
		t.Fatalf("CreateServer with nil adminOps: %v", err)
	}
	if _, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("StartServer with nil adminOps: %v", err)
	}
}

// TestFreezeGateFailsOpenOnStoreError verifies the FAIL-OPEN contract: a store
// read error from AccountFrozen must be treated as NOT frozen — a DB blip must
// never brick starts (freeze is ops tooling, not a security boundary).
func TestFreezeGateFailsOpenOnStoreError(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "acc-y"}}}
	fr := &fakeRouter{}
	svc := freezeSvc(fc, fr, &fakeAdminOpsStore{frozenErr: errors.New("db blip")})

	if _, err := svc.StartServer(ownerCtx("acc-y"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("StartServer must fail OPEN on a store error, got: %v", err)
	}
	if fr.started != "s1" {
		t.Fatalf("started = %q, want s1 (fail-open must still start)", fr.started)
	}
}

// TestStartServerMapsErrAccountFrozen verifies the errors.Is cascade in
// StartServer maps lifecycle.ErrAccountFrozen (surfaced by the admit() gate
// on a non-RPC wake path, or a freeze racing the explicit pre-check) to
// FailedPrecondition — the same defense-in-depth pattern already used for
// ErrInsufficientBalance/ErrEmailNotVerified. No AdminOpsStore wired, so this
// exercises the cascade in isolation from the explicit frozenPrecheck.
func TestStartServerMapsErrAccountFrozen(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	sr := &sentinelRouter{err: lifecycle.ErrAccountFrozen}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{},
		&fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, sr)

	_, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("account frozen code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "suspended") {
		t.Fatalf("message = %q, want mention of suspended", status.Convert(err).Message())
	}
}

// TestRestartServerMapsErrAccountFrozen mirrors
// TestStartServerMapsErrAccountFrozen for RestartServer's errors.Is cascade.
func TestRestartServerMapsErrAccountFrozen(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "running", AccountID: "a"}}}
	rr := &restartRouter{err: lifecycle.ErrAccountFrozen}
	svc := NewService(fc, &restartCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{},
		&fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, rr)

	_, err := svc.RestartServer(ownerCtx("a"), &pb.RestartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("account frozen code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "suspended") {
		t.Fatalf("message = %q, want mention of suspended", status.Convert(err).Message())
	}
}

// TestStartServerMapsErrServerMoving verifies the errors.Is cascade in
// StartServer maps lifecycle.ErrServerMoving (task 5's node-transfer gate,
// surfaced by admit()) to FailedPrecondition with an honest message — no
// invented ETA, since this call site has no measured transfer progress.
func TestStartServerMapsErrServerMoving(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a"}}}
	sr := &sentinelRouter{err: lifecycle.ErrServerMoving}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{},
		&fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, sr)

	_, err := svc.StartServer(ownerCtx("a"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("server moving code = %v, want FailedPrecondition", status.Code(err))
	}
	msg := status.Convert(err).Message()
	// Exact match against the single-source constant (review finding 7): this
	// is what proves StartServer reuses lifecycle.ErrServerMovingText instead
	// of restating its own copy that could silently drift from it.
	if msg != lifecycle.ErrServerMovingText {
		t.Fatalf("message = %q, want exactly %q", msg, lifecycle.ErrServerMovingText)
	}
	assertNoInventedETA(t, msg)
}

// TestRestartServerMapsErrServerMoving mirrors
// TestStartServerMapsErrServerMoving for RestartServer's errors.Is cascade.
func TestRestartServerMapsErrServerMoving(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "running", AccountID: "a"}}}
	rr := &restartRouter{err: lifecycle.ErrServerMoving}
	svc := NewService(fc, &restartCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{},
		&fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, rr)

	_, err := svc.RestartServer(ownerCtx("a"), &pb.RestartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("server moving code = %v, want FailedPrecondition", status.Code(err))
	}
	msg := status.Convert(err).Message()
	if msg != lifecycle.ErrServerMovingText {
		t.Fatalf("message = %q, want exactly %q", msg, lifecycle.ErrServerMovingText)
	}
	assertNoInventedETA(t, msg)
}

// TestAdminServerPowerMovingUsesSameText verifies adminPowerLifecycleErr
// (admin_ops.go, task 5 review finding 5) reuses lifecycle.ErrServerMovingText
// too — the admin console must not show a THIRD copy of the same claim
// (review finding 7: one source, not one copy per call site).
func TestAdminServerPowerMovingUsesSameText(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", State: "hibernated", AccountID: "a1"}}}
	sr := &sentinelRouter{err: lifecycle.ErrServerMoving}
	svc := powerSvc(fc, sr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	msg := status.Convert(err).Message()
	if msg != lifecycle.ErrServerMovingText {
		t.Fatalf("message = %q, want exactly %q", msg, lifecycle.ErrServerMovingText)
	}
}

// assertNoInventedETA is the honesty-invariant check for ErrServerMoving's
// text (task 5 review finding 4): the ORIGINAL check
// (strings.ContainsAny(msg, "0123456789")) only caught a NUMERIC ETA and let
// a word-based duration ("a few minutes") sail straight through — this was
// exactly the defect the review caught. Check digits AND actual time-unit
// words (a word-based duration, not merely optimistic-sounding language like
// "shortly"/"soon" — those don't quantify anything and are the SAME honest
// vagueness already used elsewhere in this codebase, e.g. ErrNodeAtCapacity's
// "try again shortly").
func assertNoInventedETA(t *testing.T, msg string) {
	t.Helper()
	if strings.ContainsAny(msg, "0123456789") {
		t.Fatalf("message = %q, contains a digit — no invented ETA allowed", msg)
	}
	lower := strings.ToLower(msg)
	for _, unit := range []string{"minute", "hour", "second", "day", "week"} {
		if strings.Contains(lower, unit) {
			t.Fatalf("message = %q, contains time unit %q — no invented duration allowed (task 5 review finding 4)", msg, unit)
		}
	}
}
