package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/fleet"
	pb "mchost/internal/genpb/controlplane/v1"
)

type fakeProvisioner struct {
	called   bool
	region   string
	snapshot fleet.SpendSnapshot
}

func (f *fakeProvisioner) Provision(_ context.Context, region string, _ fleet.Demand) (string, error) {
	f.called = true
	f.region = region
	return "eu-burst-x", nil
}

func (f *fakeProvisioner) SpendSnapshot(_ context.Context) fleet.SpendSnapshot {
	return f.snapshot
}

func TestAdminProvisionNode(t *testing.T) {
	// Use the real admin-test harness from this package:
	//   newAdminSvc(&fakeAdmin{}) builds a *Service with adminAcct seeded as "admin".
	//   adminCtx() returns platformCtx(adminAcct) — x-account-id=acc-admin plus its acting user.
	//   platformCtx("acc-user") carries x-account-id=acc-user and an acting user with no
	//   "admin" role → PermissionDenied.
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)

	fp := &fakeProvisioner{}
	svc.SetFleetManager(fp)

	adminCtxVal := adminCtx()
	nonAdminCtxVal := platformCtx("acc-user")

	// non-admin rejected
	if _, err := svc.AdminProvisionNode(nonAdminCtxVal, &pb.AdminProvisionNodeRequest{Region: "eu"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin: want PermissionDenied, got %v", err)
	}

	// empty region rejected
	if _, err := svc.AdminProvisionNode(adminCtxVal, &pb.AdminProvisionNodeRequest{Region: ""}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty region: want InvalidArgument, got %v", err)
	}

	// fleet nil → FailedPrecondition
	svcNoFleet := newAdminSvc(fa)
	// svcNoFleet.fleet is nil by default (no SetFleetManager call)
	if _, err := svcNoFleet.AdminProvisionNode(adminCtxVal, &pb.AdminProvisionNodeRequest{Region: "eu"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("fleet nil: want FailedPrecondition, got %v", err)
	}

	// valid → message returned, provisioner scheduled asynchronously
	resp, err := svc.AdminProvisionNode(adminCtxVal, &pb.AdminProvisionNodeRequest{Region: "eu", RamMb: 4096})
	if err != nil {
		t.Fatalf("AdminProvisionNode: %v", err)
	}
	if resp.Message == "" {
		t.Fatal("expected a non-empty message")
	}
}
