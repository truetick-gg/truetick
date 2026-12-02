package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// powerSvc builds a Service for the AdminServerPower/AdminSetServerPlan/
// AdminSetServerVersion tests (admin-ops, slice 3, Task 5). It mirrors
// opsSvc/resizeSvc (admin role for adminAcct, plain "user" role for
// "acc-user") but additionally takes billing/auth fakes and the
// emailVerifyRequired flag, since AdminServerPower's start branch exercises
// both gates, and a RouterPort (not a concrete *fakeRouter) so version tests
// can pass the backup-recording versionBackupRouter from version_test.go. nil
// fb/fauth fall back to a funded wallet / no verified-email requirement so
// tests that don't care about those gates don't have to wire them.
func powerSvc(fc *fakeCache, router RouterPort, fb *fakeBilling, fauth *fakeAuth, emailVerifyRequired bool, ao AdminOpsStore, ff ForensicsStore, as AuditStore) *Service {
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin", "acc-user": "user"}}
	if fb == nil {
		fb = &fakeBilling{walletPos: true}
	}
	if fauth == nil {
		fauth = &fakeAuth{users: map[string]store.User{}}
	}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{},
		fauth, nil, &fakeBackupStore{},
		nil, fa, members, 0, 0, 0, "", nil, nil, emailVerifyRequired, "", nil, 0, router)
	if ao != nil {
		svc.SetAdminOpsStore(ao)
	}
	if ff != nil {
		svc.SetForensicsStore(ff)
	}
	if as != nil {
		svc.SetAuditStore(as)
	}
	return svc
}

// --- AdminServerPower ---

func TestAdminServerPowerRequiresAdmin(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(platformCtx("acc-user"), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
	if fr.started != "" {
		t.Errorf("StartAsync called for a non-admin caller: %q", fr.started)
	}
}

func TestAdminServerPowerInvalidAction(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "pause"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if fr.started != "" {
		t.Errorf("StartAsync called for an invalid action: %q", fr.started)
	}
}

func TestAdminServerPowerMissingServer(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "missing", Action: "start"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
}

// TestAdminServerPowerStartRefusesFrozenAccount is the brief's explicit
// freeze-semantics decision: an admin start of a frozen account's server is
// refused with an admin-actionable message ("unfreeze first"), not the
// owner-facing "contact support" text frozenPrecheck uses — the admin is the
// one who can unfreeze, one click away in the same console.
func TestAdminServerPowerStartRefusesFrozenAccount(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a-frozen", State: "hibernated"}}}
	fr := &fakeRouter{}
	ao := &fakeAdminOpsStore{frozen: true}
	svc := powerSvc(fc, fr, nil, nil, false, ao, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "unfreeze first") {
		t.Errorf("error = %q, want it to mention unfreezing", err.Error())
	}
	if fr.started != "" {
		t.Errorf("StartAsync called on a frozen account: %q", fr.started)
	}
}

// TestAdminServerPowerRestartRefusesFrozenAccount mirrors the start case for
// the restart branch (both branches carry the explicit frozen pre-check).
func TestAdminServerPowerRestartRefusesFrozenAccount(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a-frozen", State: "running"}}}
	fr := &fakeRouter{}
	ao := &fakeAdminOpsStore{frozen: true}
	svc := powerSvc(fc, fr, nil, nil, false, ao, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "restart"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "unfreeze first") {
		t.Errorf("error = %q, want it to mention unfreezing", err.Error())
	}
	if fr.restarted != "" {
		t.Errorf("Restart called on a frozen account: %q", fr.restarted)
	}
}

// TestAdminServerPowerStartMapsErrServerMoving is task 5 review finding 5:
// adminPowerLifecycleErr's errors.Is cascade did not know lifecycle.
// ErrServerMoving and fell into the `default: return nil` branch, so
// AdminServerPower logged the raw error and returned codes.Internal — the
// operator, who is the most likely person to press Start during a rebalance,
// saw a meaningless "internal error" instead of the honest reason.
func TestAdminServerPowerStartMapsErrServerMoving(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated"}}}
	sr := &sentinelRouter{err: lifecycle.ErrServerMoving}
	svc := powerSvc(fc, sr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	// "moving to another node" was generalized to "moved or renamed" so the
	// same text is honest for a rename too (ADR-0083, Task 17, M5) — both
	// share the same latch (lifecycle.ErrServerMoving), so this cascade fires
	// for either.
	if !strings.Contains(err.Error(), "being moved or renamed") {
		t.Errorf("error = %q, want it to mention being moved or renamed", err.Error())
	}
}

// TestAdminServerPowerRestartMapsErrServerMoving mirrors
// TestAdminServerPowerStartMapsErrServerMoving for the restart branch.
func TestAdminServerPowerRestartMapsErrServerMoving(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "running"}}}
	rr := &restartRouter{err: lifecycle.ErrServerMoving}
	svc := powerSvc(fc, rr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "restart"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "being moved or renamed") {
		t.Errorf("error = %q, want it to mention being moved or renamed", err.Error())
	}
}

// TestAdminServerPowerStartRefusesEmptyWallet verifies the wallet-positive
// gate is KEPT (not skipped) on the admin path: an admin start of an unpaid
// account's server would still burn metered service that account can't be
// billed for.
func TestAdminServerPowerStartRefusesEmptyWallet(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, &fakeBilling{walletPos: false}, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "top up") {
		t.Errorf("error = %q, want it to mention topping up", err.Error())
	}
	if fr.started != "" {
		t.Errorf("StartAsync called despite an empty wallet: %q", fr.started)
	}
}

// TestAdminServerPowerStartRefusesUnverifiedEmail verifies the
// email-verification gate is likewise KEPT on the admin path.
func TestAdminServerPowerStartRefusesUnverifiedEmail(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated"}}}
	fr := &fakeRouter{}
	fauth := &fakeAuth{users: map[string]store.User{}, verified: map[string]bool{}}
	svc := powerSvc(fc, fr, &fakeBilling{walletPos: true}, fauth, true, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "verify your email") {
		t.Errorf("error = %q, want it to mention email verification", err.Error())
	}
	if fr.started != "" {
		t.Errorf("StartAsync called despite an unverified email: %q", fr.started)
	}
}

func TestAdminServerPowerStartHappyPath(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated"}}}
	fr := &fakeRouter{}
	as := &fakeAuditStore{}
	svc := powerSvc(fc, fr, &fakeBilling{walletPos: true}, nil, false, nil, nil, as)

	if _, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "start"}); err != nil {
		t.Fatalf("AdminServerPower start: %v", err)
	}
	if fr.started != "s1" {
		t.Errorf("started = %q, want s1", fr.started)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1: %+v", len(as.inserted), as.inserted)
	}
	if a := as.inserted[0]; a.Action != "power.start" || a.Detail != "admin" || a.AccountID != "a1" {
		t.Errorf("audit row = %+v, want action=power.start detail=admin account=a1", a)
	}
}

func TestAdminServerPowerStopHappyPath(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "running"}}}
	fr := &fakeRouter{}
	as := &fakeAuditStore{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, as)

	if _, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "stop"}); err != nil {
		t.Fatalf("AdminServerPower stop: %v", err)
	}
	if fr.stopped != "s1" {
		t.Errorf("stopped = %q, want s1", fr.stopped)
	}
	if fr.stoppedBlocking != "" {
		t.Errorf("blocking Hibernate called: %q, want async-only submit", fr.stoppedBlocking)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1: %+v", len(as.inserted), as.inserted)
	}
	if a := as.inserted[0]; a.Action != "power.stop" || a.Detail != "admin" || a.AccountID != "a1" {
		t.Errorf("audit row = %+v, want action=power.stop detail=admin account=a1", a)
	}
}

func TestAdminServerPowerRestartHappyPath(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "running"}}}
	fr := &fakeRouter{}
	as := &fakeAuditStore{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, as)

	if _, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "restart"}); err != nil {
		t.Fatalf("AdminServerPower restart: %v", err)
	}
	if fr.restarted != "s1" {
		t.Errorf("restarted = %q, want s1", fr.restarted)
	}
	if fr.restartedBlocking != "" {
		t.Errorf("blocking Restart called: %q, want async-only submit", fr.restartedBlocking)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1: %+v", len(as.inserted), as.inserted)
	}
	if a := as.inserted[0]; a.Action != "power.restart" || a.Detail != "admin" || a.AccountID != "a1" {
		t.Errorf("audit row = %+v, want action=power.restart detail=admin account=a1", a)
	}
}

// TestAdminServerPowerUsesAsyncRouter is Task 6's admin-console counterpart to
// TestStopAndRestartUseAsyncRouter (service_test.go): the admin console's
// stop/restart actions must submit through the async router methods too — an
// admin waiting on a container's full stop grace before the tab responds is
// the same frozen-tab bug the panel fix addresses (user complaint
// 2026-07-23).
func TestAdminServerPowerUsesAsyncRouter(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "running"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	if _, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "stop"}); err != nil {
		t.Fatalf("AdminServerPower stop: %v", err)
	}
	if fr.stopped != "s1" || fr.stoppedBlocking != "" {
		t.Fatalf("stop: async=%q blocking=%q — want async-only", fr.stopped, fr.stoppedBlocking)
	}

	// State stays "running" in the fake cache (this fake doesn't model the
	// real state machine's transition) — restart's running-state gate still
	// passes.
	if _, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "restart"}); err != nil {
		t.Fatalf("AdminServerPower restart: %v", err)
	}
	if fr.restarted != "s1" || fr.restartedBlocking != "" {
		t.Fatalf("restart: async=%q blocking=%q — want async-only", fr.restarted, fr.restartedBlocking)
	}
}

func TestAdminServerPowerRestartRefusesNonRunning(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminServerPower(adminCtx(), &pb.AdminServerPowerRequest{ServerId: "s1", Action: "restart"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if fr.restarted != "" {
		t.Errorf("Restart called for a non-running server: %q", fr.restarted)
	}
}

// --- AdminSetServerPlan ---

func TestAdminSetServerPlanRequiresAdmin(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Plan: "metered"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerPlan(platformCtx("acc-user"), &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "flat"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
	if fc.m["s1"].Plan != "metered" {
		t.Errorf("plan mutated for a non-admin caller: %q", fc.m["s1"].Plan)
	}
}

func TestAdminSetServerPlanInvalidValue(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Plan: "metered"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "gold"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
}

func TestAdminSetServerPlanRunningRefused(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "running", Plan: "metered"}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "flat"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if fc.m["s1"].Plan != "metered" {
		t.Errorf("plan mutated on a running server: %q", fc.m["s1"].Plan)
	}
}

// TestAdminSetServerPlanKeepsExtraPort mirrors
// TestSetServerPlanFlatToMeteredKeepsExtraPort (extraports_test.go) for the
// admin path: switching a flat server with an ordinary extra port to metered
// succeeds and the port survives (ADR-0055) — setServerPlanLocked is shared
// between the owner and admin paths, so this only needed rewriting once the
// blanket port guard was replaced with the two wake-dependent ones below.
func TestAdminSetServerPlanKeepsExtraPort(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {
		ID: "s1", AccountID: "a1", State: "hibernated", Plan: "flat",
		Ports: []store.ServerPort{{ServerID: "s1", Slot: 0, Proto: "udp", ContainerPort: 19132}},
	}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	out, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "metered"})
	if err != nil {
		t.Fatalf("flat -> metered with an ordinary port: %v", err)
	}
	if out.Plan != "metered" || fc.m["s1"].Plan != "metered" {
		t.Fatalf("plan = %q, want metered", fc.m["s1"].Plan)
	}
	if len(fc.m["s1"].Ports) != 1 || fc.m["s1"].Ports[0].ContainerPort != 19132 {
		t.Errorf("port lost on plan switch: %+v", fc.m["s1"].Ports)
	}
}

// TestAdminSetServerPlanRefusesMeteredWithCrossplay verifies the admin path
// shares the wake-dependent Bedrock-crossplay guard with the owner path
// (setServerPlanLocked, ADR-0055).
func TestAdminSetServerPlanRefusesMeteredWithCrossplay(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {
		ID: "s1", AccountID: "a1", State: "hibernated", Plan: "flat", BedrockCrossplay: true,
	}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "metered"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if fc.m["s1"].Plan != "flat" {
		t.Errorf("plan mutated despite Bedrock crossplay: %q", fc.m["s1"].Plan)
	}
}

// TestAdminSetServerPlanRefusesMeteredWithExternalBackend verifies the admin
// path shares the wake-dependent external-backend-port guard with the owner
// path (setServerPlanLocked, ADR-0055).
func TestAdminSetServerPlanRefusesMeteredWithExternalBackend(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {
		ID: "s1", AccountID: "a1", State: "hibernated", Plan: "flat", ExternalBackendPort: 33001,
	}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "metered"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if fc.m["s1"].Plan != "flat" {
		t.Errorf("plan mutated despite the external backend port: %q", fc.m["s1"].Plan)
	}
}

func TestAdminSetServerPlanHappyPath(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Plan: "metered"}}}
	fr := &fakeRouter{}
	as := &fakeAuditStore{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, as)

	got, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "s1", Plan: "flat"})
	if err != nil {
		t.Fatalf("AdminSetServerPlan: %v", err)
	}
	if got.Plan != "flat" || fc.m["s1"].Plan != "flat" {
		t.Fatalf("plan = %q / stored %q, want flat", got.Plan, fc.m["s1"].Plan)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1: %+v", len(as.inserted), as.inserted)
	}
	if a := as.inserted[0]; a.Action != "settings.plan" || a.Detail != "flat (admin)" || a.AccountID != "a1" {
		t.Errorf("audit row = %+v, want action=settings.plan detail=\"flat (admin)\" account=a1", a)
	}
}

func TestAdminSetServerPlanMissingServer(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "missing", Plan: "flat"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
}

// --- AdminSetServerVersion ---

func TestAdminSetServerVersionRequiresAdmin(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerVersion(platformCtx("acc-user"), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
	if fc.m["s1"].Type != "PAPER" {
		t.Errorf("type mutated for a non-admin caller: %q", fc.m["s1"].Type)
	}
}

func TestAdminSetServerVersionInvalidType(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "BUKKIT", Version: "1.21.4"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
}

func TestAdminSetServerVersionRunningRefused(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "running", Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if fc.m["s1"].Type != "PAPER" {
		t.Errorf("type mutated on a running server: %q", fc.m["s1"].Type)
	}
}

func TestAdminSetServerVersionModpackRefused(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"m1": {
		ID: "m1", AccountID: "a1", State: "hibernated", Type: "FABRIC", Version: "1.20.1", RamMB: 4096,
		ModpackPlatform: "modrinth", ModpackRef: "some-pack", ModpackVersion: "v1",
	}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "m1", Type: "PAPER", Version: "1.21.4"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if fc.m["m1"].Type != "FABRIC" {
		t.Errorf("modpack server mutated: %q", fc.m["m1"].Type)
	}
}

func TestAdminSetServerVersionModdedRAMFloorRefused(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "FORGE", Version: "1.20.1"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if fc.m["s1"].Type != "PAPER" {
		t.Errorf("undersized modded switch mutated server: %q", fc.m["s1"].Type)
	}
}

// TestAdminSetServerVersionHappyPath reuses versionBackupRouter (version_test.go)
// to prove the pre-change backup fires on the admin path too, exactly like the
// owner path (TestUpdateServerVersionTakesAutoBackupBeforeChange).
func TestAdminSetServerVersionHappyPath(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "hibernated", Type: "PAPER", Version: "1.20.6", RamMB: 2048}}}
	vbr := &versionBackupRouter{}
	as := &fakeAuditStore{}
	svc := powerSvc(fc, vbr, nil, nil, false, nil, nil, as)

	got, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PURPUR", Version: "1.21.4"})
	if err != nil {
		t.Fatalf("AdminSetServerVersion: %v", err)
	}
	if got.Type != "PURPUR" || got.Version != "1.21.4" {
		t.Fatalf("response = %q %q, want PURPUR 1.21.4", got.Type, got.Version)
	}
	if fc.m["s1"].Type != "PURPUR" || fc.m["s1"].Version != "1.21.4" {
		t.Fatalf("stored = %q %q, want PURPUR 1.21.4", fc.m["s1"].Type, fc.m["s1"].Version)
	}
	if vbr.backupCalledFor != "s1" {
		t.Errorf("CreateBackup not called: backupCalledFor=%q, want s1", vbr.backupCalledFor)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1: %+v", len(as.inserted), as.inserted)
	}
	if a := as.inserted[0]; a.Action != "settings.version" || a.Detail != "PURPUR 1.21.4 (admin)" || a.AccountID != "a1" {
		t.Errorf("audit row = %+v, want action=settings.version detail=\"PURPUR 1.21.4 (admin)\" account=a1", a)
	}
}

func TestAdminSetServerVersionMissingServer(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{}
	svc := powerSvc(fc, fr, nil, nil, false, nil, nil, nil)

	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "missing", Type: "PAPER", Version: "1.21.4"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
}

// TestAdminSetServerVersionInvalidatesModVerdicts mirrors
// TestUpdateServerVersionInvalidatesModVerdicts (mods_test.go): the
// invalidation lives in applyServerVersion, shared by both callers,
// precisely so the admin path — the one support uses when a customer asks
// for a version change — doesn't leak stale verdicts forward.
// powerSvc always wires mods=nil (that helper backs power/plan tests that
// never touch mods), so this test builds the Service directly with a real
// fakeMods.
func TestAdminSetServerVersionInvalidatesModVerdicts(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"vv1": {ID: "vv1", AccountID: "a1", Type: "PAPER", Version: "1.21.11", State: "hibernated"},
		"vv2": {ID: "vv2", AccountID: "a1", Type: "PAPER", Version: "1.21.11", State: "hibernated"},
	}}
	cat := &compatCatalog{err: nil}
	fm := newFakeMods()
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin", "a1": "user"}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, cat, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	for _, id := range []string{"vv1", "vv2"} {
		if _, err := svc.AddServerMod(ownerCtx("a1"), &pb.AddServerModRequest{
			Id: id, Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{
		ServerId: "vv1", Type: "PAPER", Version: "1.21.12",
	}); err != nil {
		t.Fatalf("AdminSetServerVersion: %v", err)
	}

	mine, _ := svc.mods.ListServerMods(context.Background(), "vv1")
	if len(mine) != 1 || mine[0].InstallState != "" || mine[0].CheckedAt != nil {
		t.Fatalf("verdict survived an admin version change: %+v", mine)
	}
	theirs, _ := svc.mods.ListServerMods(context.Background(), "vv2")
	if len(theirs) != 1 || theirs[0].InstallState != store.ModStateOK {
		t.Fatalf("another server's verdicts must not be touched: %+v", theirs)
	}
}

// Same shape as TestAdminSetServerVersionInvalidatesModVerdicts, proving the
// type-only branch of the guard on the admin path too — cheap since the
// scaffolding already exists here.
func TestAdminSetServerVersionInvalidatesModVerdictsOnTypeChange(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"tt1": {ID: "tt1", AccountID: "a1", Type: "PAPER", Version: "1.21.11", RamMB: 4096, State: "hibernated"},
	}}
	cat := &compatCatalog{err: nil}
	fm := newFakeMods()
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin", "a1": "user"}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, cat, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	if _, err := svc.AddServerMod(ownerCtx("a1"), &pb.AddServerModRequest{
		Id: "tt1", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{
		ServerId: "tt1", Type: "FABRIC", Version: "1.21.11",
	}); err != nil {
		t.Fatalf("AdminSetServerVersion: %v", err)
	}

	mods, _ := svc.mods.ListServerMods(context.Background(), "tt1")
	if len(mods) != 1 || mods[0].InstallState != "" || mods[0].CheckedAt != nil {
		t.Fatalf("verdict survived an admin type-only change (PAPER->FABRIC): %+v", mods)
	}
}

// Same shape as TestUpdateServerVersionNoOpDoesNotInvalidateModVerdicts, on
// the admin path: a true no-op resubmit must not throw away a verdict.
func TestAdminSetServerVersionNoOpDoesNotInvalidateModVerdicts(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"nn1": {ID: "nn1", AccountID: "a1", Type: "PAPER", Version: "1.21.11", State: "hibernated"},
	}}
	cat := &compatCatalog{err: nil}
	fm := newFakeMods()
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin", "a1": "user"}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, cat, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	if _, err := svc.AddServerMod(ownerCtx("a1"), &pb.AddServerModRequest{
		Id: "nn1", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{
		ServerId: "nn1", Type: "PAPER", Version: "1.21.11",
	}); err != nil {
		t.Fatalf("AdminSetServerVersion: %v", err)
	}

	mods, _ := svc.mods.ListServerMods(context.Background(), "nn1")
	if len(mods) != 1 || mods[0].InstallState != store.ModStateOK || mods[0].CheckedAt == nil {
		t.Fatalf("no-op admin resubmit cleared a verdict it should not have touched: %+v", mods)
	}
}
