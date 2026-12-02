package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func TestWhoAmIReportsEmailVerified(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	auth := &fakeAuth{users: map[string]store.User{
		"u@x.com": {ID: "u-1", Email: "u@x.com", AccountID: "a", Role: "user", EmailVerified: true},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, auth, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})

	resp, err := svc.WhoAmI(ownerCtx("a"), &pb.WhoAmIRequest{})
	if err != nil {
		t.Fatalf("WhoAmI: %v", err)
	}
	if !resp.EmailVerified {
		t.Fatalf("EmailVerified = false, want true")
	}
	if resp.Email != "u@x.com" {
		t.Fatalf("Email = %q, want u@x.com", resp.Email)
	}
}

func TestWhoAmIReturnsBoundAccount(t *testing.T) {
	svc, _ := newAlertSvc()
	// ownerCtx sets x-account-id (what applyKeyAuth's rewrite produces for a key caller)
	res, err := svc.WhoAmI(ownerCtx("a"), &pb.WhoAmIRequest{})
	if err != nil || res.AccountId != "a" {
		t.Fatalf("whoami: acc=%q err=%v", res.GetAccountId(), err)
	}
	// no caller account → PermissionDenied
	if _, err := svc.WhoAmI(context.Background(), &pb.WhoAmIRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("anon whoami: want PermissionDenied, got %v", status.Code(err))
	}
}
