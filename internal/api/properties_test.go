package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func TestSetServerPropertiesValidates(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	// Bad enum -> InvalidArgument (rejected by serverprops.Validate).
	if _, err := svc.SetServerProperties(ctx, &pb.SetServerPropertiesRequest{Id: "s1", Properties: map[string]string{"gamemode": "god"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad enum: want InvalidArgument, got %v", err)
	}

	// Idle timeout out of range -> InvalidArgument.
	if _, err := svc.SetServerProperties(ctx, &pb.SetServerPropertiesRequest{Id: "s1", IdleTimeoutMinutes: proto.Int32(9999)}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("idle 9999: want InvalidArgument, got %v", err)
	}

	// Valid round-trips through pb and the store.
	got, err := svc.SetServerProperties(ctx, &pb.SetServerPropertiesRequest{Id: "s1", Properties: map[string]string{"gamemode": "creative"}, IdleTimeoutMinutes: proto.Int32(15)})
	if err != nil {
		t.Fatalf("valid: unexpected err %v", err)
	}
	if got.Properties["gamemode"] != "creative" {
		t.Fatalf("pb properties[gamemode] = %q, want creative", got.Properties["gamemode"])
	}
	if got.IdleTimeoutMinutes != 15 {
		t.Fatalf("pb idle = %d, want 15", got.IdleTimeoutMinutes)
	}
	if fc.m["s1"].Properties["gamemode"] != "creative" || fc.m["s1"].IdleTimeoutMinutes != 15 {
		t.Fatalf("stored props=%v idle=%d", fc.m["s1"].Properties, fc.m["s1"].IdleTimeoutMinutes)
	}

	// Missing id -> NotFound.
	if _, err := svc.SetServerProperties(ctx, &pb.SetServerPropertiesRequest{Id: "missing", Properties: map[string]string{"gamemode": "creative"}}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing: want NotFound, got %v", err)
	}
}

// resetWorldRouter wraps fakeRouter and records ResetWorld calls.
type resetWorldRouter struct {
	fakeRouter
	resetWorldID string
}

func (r *resetWorldRouter) ResetWorld(_ context.Context, serverID string) error {
	r.resetWorldID = serverID
	return nil
}

func TestResetServerWorld(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "hibernated"},
		"s2": {ID: "s2", AccountID: "a", State: "running"},
	}}
	rr := &resetWorldRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, rr)

	if _, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"}); err != nil {
		t.Fatalf("reset stopped: %v", err)
	}
	if rr.resetWorldID != "s1" {
		t.Fatalf("router ResetWorld not called, got %q", rr.resetWorldID)
	}
	if _, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s2"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("reset running: want FailedPrecondition, got %v", err)
	}
}
