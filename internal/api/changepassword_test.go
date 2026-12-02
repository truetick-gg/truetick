package api

import (
	"testing"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func changePwService(fa *fakeAuth) *Service {
	return NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

func TestChangePassword(t *testing.T) {
	ctx := ownerCtx("acct_a")
	hash, _ := bcrypt.GenerateFromPassword([]byte("oldpassword"), bcrypt.MinCost)
	fa := &fakeAuth{users: map[string]store.User{
		"a@x.com": {Email: "a@x.com", PasswordHash: string(hash), AccountID: "acct_a"},
	}}
	svc := changePwService(fa)

	// wrong current password -> Unauthenticated, hash untouched
	_, err := svc.ChangePassword(ctx, &pb.ChangePasswordRequest{AccountId: "acct_a", CurrentPassword: "nope", NewPassword: "newpassword"})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong current: code = %v", status.Code(err))
	}
	// short new password -> InvalidArgument (checked before bcrypt work)
	_, err = svc.ChangePassword(ctx, &pb.ChangePasswordRequest{AccountId: "acct_a", CurrentPassword: "oldpassword", NewPassword: "short"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("short new: code = %v", status.Code(err))
	}
	// unknown account -> Unauthenticated (no enumeration), same code as wrong password
	_, err = svc.ChangePassword(ownerCtx("acct_ghost"), &pb.ChangePasswordRequest{AccountId: "acct_ghost", CurrentPassword: "oldpassword", NewPassword: "newpassword"})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unknown account: code = %v", status.Code(err))
	}
	// happy path -> hash replaced and the new password verifies
	if _, err = svc.ChangePassword(ctx, &pb.ChangePasswordRequest{AccountId: "acct_a", CurrentPassword: "oldpassword", NewPassword: "newpassword"}); err != nil {
		t.Fatalf("change: %v", err)
	}
	u := fa.users["a@x.com"]
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("newpassword")) != nil {
		t.Fatal("new password does not verify against stored hash")
	}
}
