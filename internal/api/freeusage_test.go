package api

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func newFreeUsageTestService(fb *fakeBilling, grantSeconds int64) *Service {
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetFreeGrantSeconds(grantSeconds)
	return svc
}

// Case 1: happy path mirrors grant (from config) and used (from the store) verbatim.
func TestGetFreeUsage(t *testing.T) {
	fb := &fakeBilling{freeUsedSecs: 3600}
	svc := newFreeUsageTestService(fb, 72000) // 20h grant

	resp, err := svc.GetFreeUsage(ownerCtx("acc-1"), &pb.GetFreeUsageRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.GrantSeconds != 72000 || resp.UsedSeconds != 3600 {
		t.Fatalf("resp = %+v, want grant=72000 used=3600", resp)
	}
}

// Case 2: an account with no usage yet gets an honest zero, not an error.
func TestGetFreeUsageEmptyAccount(t *testing.T) {
	fb := &fakeBilling{}
	svc := newFreeUsageTestService(fb, 72000)

	resp, err := svc.GetFreeUsage(ownerCtx("acc-1"), &pb.GetFreeUsageRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.UsedSeconds != 0 {
		t.Fatalf("used_seconds = %d, want 0", resp.UsedSeconds)
	}
	if resp.GrantSeconds != 72000 {
		t.Fatalf("grant_seconds = %d, want 72000", resp.GrantSeconds)
	}
}

// Case 3: a member (non-owner) of the account may read GetFreeUsage.
func TestGetFreeUsageAllowsMember(t *testing.T) {
	fb := &fakeBilling{freeUsedSecs: 1800}
	svc := newFreeUsageTestService(fb, 72000)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))

	resp, err := svc.GetFreeUsage(ctx, &pb.GetFreeUsageRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("member GetFreeUsage: err = %v, want nil", err)
	}
	if resp.UsedSeconds != 1800 {
		t.Fatalf("used_seconds = %d, want 1800", resp.UsedSeconds)
	}
}

// Case 4: a caller asking for a different account's free usage is denied
// (account-scoping, foreign account).
func TestGetFreeUsageWrongAccount(t *testing.T) {
	svc := newFreeUsageTestService(&fakeBilling{}, 72000)

	_, err := svc.GetFreeUsage(ownerCtx("other"), &pb.GetFreeUsageRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

// Case 5: missing account_id is InvalidArgument.
func TestGetFreeUsageRequiresAccountID(t *testing.T) {
	svc := newFreeUsageTestService(&fakeBilling{}, 72000)

	_, err := svc.GetFreeUsage(context.Background(), &pb.GetFreeUsageRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// Case 6: a store error surfaces as Internal, not a leaked driver error.
func TestGetFreeUsageStoreError(t *testing.T) {
	fb := &fakeBilling{freeUsedErr: errors.New("db down")}
	svc := newFreeUsageTestService(fb, 72000)

	_, err := svc.GetFreeUsage(ownerCtx("acc-1"), &pb.GetFreeUsageRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}
