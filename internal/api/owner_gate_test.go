package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func ownerGateMembers() *fakeMembers {
	return &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "member-1": "member"},
	}}
}

func newOwnerGateSvc() (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{bal: 1_000_000}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, ownerGateMembers(), 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	return svc, fc
}

// --- GetWallet ---

func TestGetWalletOwnerOnly(t *testing.T) {
	svc, _ := newOwnerGateSvc()

	// member → PermissionDenied
	if _, err := svc.GetWallet(userCtx("acc-1", "member-1"), &pb.GetWalletRequest{AccountId: "acc-1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member GetWallet = %v, want PermissionDenied", status.Code(err))
	}
	// owner → OK
	if _, err := svc.GetWallet(userCtx("acc-1", "owner-1"), &pb.GetWalletRequest{AccountId: "acc-1"}); err != nil {
		t.Fatalf("owner GetWallet: %v", err)
	}
	// caller acts for the whole account (x-actor-kind) → OK
	if _, err := svc.GetWallet(ownerCtx("acc-1"), &pb.GetWalletRequest{AccountId: "acc-1"}); err != nil {
		t.Fatalf("actor-kind=account GetWallet: %v", err)
	}
}

// --- TopUp ---

func TestTopUpOwnerOnly(t *testing.T) {
	svc, _ := newOwnerGateSvc()

	// member → PermissionDenied
	if _, err := svc.TopUp(userCtx("acc-1", "member-1"), &pb.TopUpRequest{AccountId: "acc-1", AmountMicros: 1_000_000}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member TopUp = %v, want PermissionDenied", status.Code(err))
	}
	// owner → OK
	if _, err := svc.TopUp(userCtx("acc-1", "owner-1"), &pb.TopUpRequest{AccountId: "acc-1", AmountMicros: 1_000_000}); err != nil {
		t.Fatalf("owner TopUp: %v", err)
	}
	// caller acts for the whole account (x-actor-kind) → OK
	if _, err := svc.TopUp(ownerCtx("acc-1"), &pb.TopUpRequest{AccountId: "acc-1", AmountMicros: 1_000_000}); err != nil {
		t.Fatalf("actor-kind=account TopUp: %v", err)
	}
}

// --- ListLedger ---

func TestListLedgerOwnerOnly(t *testing.T) {
	svc, _ := newOwnerGateSvc()

	// member → PermissionDenied
	if _, err := svc.ListLedger(userCtx("acc-1", "member-1"), &pb.ListLedgerRequest{AccountId: "acc-1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member ListLedger = %v, want PermissionDenied", status.Code(err))
	}
	// owner → OK
	if _, err := svc.ListLedger(userCtx("acc-1", "owner-1"), &pb.ListLedgerRequest{AccountId: "acc-1"}); err != nil {
		t.Fatalf("owner ListLedger: %v", err)
	}
	// caller acts for the whole account (x-actor-kind) → OK
	if _, err := svc.ListLedger(ownerCtx("acc-1"), &pb.ListLedgerRequest{AccountId: "acc-1"}); err != nil {
		t.Fatalf("actor-kind=account ListLedger: %v", err)
	}
}

// --- DeleteServer ---

func TestDeleteServerOwnerOnly(t *testing.T) {
	svc, fc := newOwnerGateSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-1", State: "hibernated"}

	// member → PermissionDenied (owner gate rejects before deprovision)
	_, err := svc.DeleteServer(userCtx("acc-1", "member-1"), &pb.DeleteServerRequest{Id: "s1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member DeleteServer = %v, want PermissionDenied", status.Code(err))
	}
	// server must still exist (no side effect)
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("server was deleted despite member rejection")
	}

	// owner → OK
	if _, err := svc.DeleteServer(userCtx("acc-1", "owner-1"), &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("owner DeleteServer: %v", err)
	}
}

// Before this branch, the panel reached DeleteServer with no x-user-id and
// requireMemberOf read that absence as ownership. Pin the shape, not the role.
func TestDeleteServerRejectsCallerWithoutUserID(t *testing.T) {
	svc, fc := newOwnerGateSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-1", State: "hibernated"}

	_, err := svc.DeleteServer(panelNoUserCtx("acc-1"), &pb.DeleteServerRequest{Id: "s1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no acting user = %v, want PermissionDenied", status.Code(err))
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("server was deleted for a caller with no acting user")
	}
}

// --- SetServerPlan ---

func TestSetServerPlanOwnerOnly(t *testing.T) {
	svc, fc := newOwnerGateSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-1", State: "hibernated", Plan: "metered"}

	// member → PermissionDenied
	_, err := svc.SetServerPlan(userCtx("acc-1", "member-1"), &pb.SetServerPlanRequest{Id: "s1", Plan: "flat"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member SetServerPlan = %v, want PermissionDenied", status.Code(err))
	}
	// plan must be unchanged
	if fc.m["s1"].Plan != "metered" {
		t.Fatalf("plan changed on member rejection: %q", fc.m["s1"].Plan)
	}

	// owner → OK
	if _, err := svc.SetServerPlan(userCtx("acc-1", "owner-1"), &pb.SetServerPlanRequest{Id: "s1", Plan: "flat"}); err != nil {
		t.Fatalf("owner SetServerPlan: %v", err)
	}
	if fc.m["s1"].Plan != "flat" {
		t.Fatalf("plan not updated by owner: %q", fc.m["s1"].Plan)
	}
}

// --- ResetServerWorld ---

func TestResetServerWorldOwnerOnly(t *testing.T) {
	svc, fc := newOwnerGateSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-1", State: "hibernated"}

	// member → PermissionDenied (owner gate rejects before destructive reset)
	_, err := svc.ResetServerWorld(userCtx("acc-1", "member-1"), &pb.ResetServerWorldRequest{Id: "s1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member ResetServerWorld = %v, want PermissionDenied", status.Code(err))
	}

	// owner → OK
	if _, err := svc.ResetServerWorld(userCtx("acc-1", "owner-1"), &pb.ResetServerWorldRequest{Id: "s1"}); err != nil {
		t.Fatalf("owner ResetServerWorld: %v", err)
	}
}
