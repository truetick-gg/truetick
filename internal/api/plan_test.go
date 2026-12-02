package api

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func newPlanSvc() (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	return svc, fc
}

func TestCreateServerPlan(t *testing.T) {
	svc, fc := newPlanSvc()
	ctx := ownerCtx("a")

	// Explicit flat plan is stored.
	got, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "flat" || fc.m["s1"].Plan != "flat" {
		t.Fatalf("plan flat: pb=%q stored=%q", got.Plan, fc.m["s1"].Plan)
	}

	// Empty plan defaults to metered.
	got, err = svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s2", Hostname: "h2", Container: "mc_s2", RamMb: 2048, AccountId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "metered" || fc.m["s2"].Plan != "metered" {
		t.Fatalf("default plan: pb=%q stored=%q, want metered", got.Plan, fc.m["s2"].Plan)
	}

	// Garbage plan -> InvalidArgument, nothing persisted.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s3", Hostname: "h3", Container: "mc_s3", RamMb: 2048, Plan: "gold", AccountId: "a"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("garbage plan: want InvalidArgument, got %v", err)
	}
	if _, ok := fc.m["s3"]; ok {
		t.Fatal("garbage plan was persisted")
	}
}

func TestSetServerPlan(t *testing.T) {
	svc, fc := newPlanSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}

	// Running server -> FailedPrecondition, plan unchanged.
	v := fc.m["s1"]
	v.State = "running"
	fc.m["s1"] = v
	if _, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "flat"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("running: want FailedPrecondition, got %v", err)
	}
	if fc.m["s1"].Plan != "metered" {
		t.Fatalf("plan changed on a running server: %q", fc.m["s1"].Plan)
	}

	// Transitional state (starting) -> FailedPrecondition, plan unchanged.
	v = fc.m["s1"]
	v.State = "starting"
	fc.m["s1"] = v
	if _, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "flat"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("starting: want FailedPrecondition, got %v", err)
	}
	if fc.m["s1"].Plan != "metered" {
		t.Fatalf("plan changed on a starting server: %q", fc.m["s1"].Plan)
	}

	// Stopped server -> plan changes and the new plan is returned.
	v = fc.m["s1"]
	v.State = "hibernated"
	fc.m["s1"] = v
	got, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "flat"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "flat" || fc.m["s1"].Plan != "flat" {
		t.Fatalf("set plan: pb=%q stored=%q, want flat", got.Plan, fc.m["s1"].Plan)
	}

	// Garbage plan -> InvalidArgument.
	if _, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "gold"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("garbage plan: want InvalidArgument, got %v", err)
	}

	// Missing id -> NotFound.
	if _, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "missing", Plan: "flat"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing: want NotFound, got %v", err)
	}
}

// TestSetServerPlanKeepsOrdinaryPorts verifies that flat -> metered no longer
// requires stripping ordinary extra ports (ADR-0055): they simply close while
// the server sleeps.
func TestSetServerPlanKeepsOrdinaryPorts(t *testing.T) {
	svc, fc := newPlanSvc()
	svc.SetExtraPortConfig(2000, 500, 10)
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "udp", ContainerPort: 24454, Label: "Voice",
	}); err != nil {
		t.Fatalf("add port: %v", err)
	}

	out, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "metered"})
	if err != nil {
		t.Fatalf("flat -> metered with ports: %v", err)
	}
	if out.Plan != "metered" {
		t.Fatalf("plan = %q, want metered", out.Plan)
	}
	// Assert the persisted row, not out.Ports: the real store's SetServerPlan
	// (internal/store/store.go) never hydrates Ports — only GetServer does —
	// so out.Ports only passed here because fakeCache.SetServerPlan happens to
	// return the whole in-memory struct (branch-review Finding 5, 2026-07-28;
	// mirrors admin_power_plan_version_test.go's TestAdminSetServerPlanKeepsExtraPort).
	if len(fc.m["s1"].Ports) != 1 || fc.m["s1"].Ports[0].ContainerPort != 24454 {
		t.Fatalf("ports lost on plan switch: %+v", fc.m["s1"].Ports)
	}
}

// TestSetServerPlanRefusesMeteredWithCrossplay verifies the wake-dependent
// guard: Bedrock joins cannot wake a sleeping server, so the flag must be off
// before the server goes metered.
func TestSetServerPlanRefusesMeteredWithCrossplay(t *testing.T) {
	svc, fc := newPlanSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.BedrockCrossplay = true
	fc.m["s1"] = v

	_, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "metered"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
	if !strings.Contains(err.Error(), "turn off Bedrock crossplay before switching to metered") {
		t.Fatalf("wrong message: %v", err)
	}
}

// TestSetServerPlanRefusesMeteredWithExternalBackend verifies the second
// wake-dependent guard: an external proxy dials the backend port directly,
// bypassing the wake proxy, so a sleeping server would break that network.
func TestSetServerPlanRefusesMeteredWithExternalBackend(t *testing.T) {
	svc, fc := newPlanSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.ExternalBackendPort = 33001
	fc.m["s1"] = v

	_, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "metered"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
	if !strings.Contains(err.Error(), "remove the external backend port before switching to metered") {
		t.Fatalf("wrong message: %v", err)
	}
}
