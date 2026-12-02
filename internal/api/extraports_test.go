package api

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newExtraPortSvc builds a service and fakeCache for extra-port tests,
// mirroring the pattern used in plan_test.go (newPlanSvc).
func newExtraPortSvc() (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	return svc, fc
}

// TestAddServerPortMeteredAllowed verifies that a metered server may add an
// extra port once the account's email is verified (ADR-0055): the port is a
// session companion, and a Java join wakes the server.
func TestAddServerPortMeteredAllowed(t *testing.T) {
	svc, fc := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 500, 10)
	svc.emailVerifyRequired = true
	svc.auth.(*fakeAuth).verified = map[string]bool{"a": true}
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a",
		// Plan omitted → defaults to "metered".
	}); err != nil {
		t.Fatal(err)
	}
	if fc.m["s1"].Plan != "metered" {
		t.Fatalf("expected metered plan, got %q", fc.m["s1"].Plan)
	}

	out, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "udp", ContainerPort: 24454, Label: "Voice",
	})
	if err != nil {
		t.Fatalf("metered add: %v", err)
	}
	if len(out.Ports) != 1 || out.Ports[0].ContainerPort != 24454 {
		t.Fatalf("port not stored: %+v", out.Ports)
	}
}

// TestAddServerPortMeteredNeedsVerifiedEmail verifies the ADR-0020 layer-2
// gate: on metered, an unverified account cannot open a public binding.
func TestAddServerPortMeteredNeedsVerifiedEmail(t *testing.T) {
	svc, _ := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 500, 10)
	svc.emailVerifyRequired = true // fakeAuth.verified is nil → EmailVerified == false
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "udp", ContainerPort: 24454, Label: "Voice",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
	if !strings.Contains(err.Error(), "verify your email to add ports") {
		t.Fatalf("wrong message: %v", err)
	}
}

// TestAddServerPortMeteredSkipsEmailGateWhenDisabled verifies the gate is
// conditional on emailVerifyRequired, exactly like StartServer's.
func TestAddServerPortMeteredSkipsEmailGateWhenDisabled(t *testing.T) {
	svc, _ := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 500, 10)
	// emailVerifyRequired stays false (NewService arg in newExtraPortSvc).
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 8100, Label: "map",
	}); err != nil {
		t.Fatalf("add with gate disabled: %v", err)
	}
}

// TestAddServerPortFreeRefused verifies the free plan keeps no extra ports:
// a public binding past the DDoS edge is not a free-tier primitive.
func TestAddServerPortFreeRefused(t *testing.T) {
	svc, fc := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 500, 10)
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Plan = "free"
	fc.m["s1"] = v

	_, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 8100, Label: "map",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for free, got %v", err)
	}
	if !strings.Contains(err.Error(), "extra ports need a paid plan") {
		t.Fatalf("wrong message: %v", err)
	}
}

// TestAddServerPortAssignsSlotAndDerivesHostPort verifies slot assignment,
// host-port derivation, over-max gate, and sequential slot numbering.
func TestAddServerPortAssignsSlotAndDerivesHostPort(t *testing.T) {
	svc, fc := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 1000, 2)
	ctx := ownerCtx("a")

	// Create a flat server.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	// Set the addr manually so HostPort → 25601 (game port).
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	// First add → slot 0, hostPort = ExtraHostPort(25601, 0, 2000, 1000) = 27601.
	out, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "udp", ContainerPort: 19132, Label: "Geyser",
	})
	if err != nil {
		t.Fatalf("first add: %v", err)
	}
	if len(out.Ports) != 1 || out.Ports[0].Slot != 0 || out.Ports[0].HostPort != 27601 {
		t.Fatalf("first port wrong: %+v", out.Ports)
	}

	// Second add → slot 1.
	out2, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 8100, Label: "map",
	})
	if err != nil {
		t.Fatalf("second add: %v", err)
	}
	if len(out2.Ports) != 2 || out2.Ports[1].Slot != 1 {
		t.Fatalf("second port wrong: %+v", out2.Ports)
	}

	// Third add → over max (max=2) → FailedPrecondition.
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 9000, Label: "x",
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want over-max refusal, got %v", err)
	}
}

// TestAddServerPortRemoteNodeAccepted verifies that a server on a remote node
// (Kind == "remote") now succeeds — the NA-only gate has been removed.
func TestAddServerPortRemoteNodeAccepted(t *testing.T) {
	svc, fc := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 500, 10)
	ctx := ownerCtx("a")

	// Seed the server directly into fakeCache to avoid CreateServer's region-routing gate
	// (which requires an "na" node). We're testing that the remote-node path succeeds.
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "a", State: "hibernated", Plan: "flat", NodeID: "eu-1", Addr: "127.0.0.1:25601"}

	// Wire a remote node registry entry AFTER seeding (so CreateServer isn't called).
	svc.SetNodeRegistry([]store.Node{
		{ID: "eu-1", Region: "eu", State: "active", Kind: "remote"},
	})

	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "udp", ContainerPort: 19132, Label: "Geyser",
	}); err != nil {
		t.Fatalf("AddServerPort on remote node must now succeed, got %v", err)
	}
}

// TestAddServerPortLocalNodeAccepted verifies that when the node registry is empty
// (dev/single-box path), AddServerPort is accepted.
func TestAddServerPortLocalNodeAccepted(t *testing.T) {
	svc, _ := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 1000, 5)
	ctx := ownerCtx("a")

	// No node registry → nodeByID is empty → add proceeds directly.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 8100, Label: "test",
	}); err != nil {
		t.Fatalf("local-node path: %v", err)
	}
}

// TestSetServerPlanFlatToMeteredKeepsExtraPort verifies that switching a flat
// server with an ordinary extra port to metered now succeeds and the port
// survives (ADR-0055, supersedes the old blanket "remove extra ports before
// switching to metered" refusal): the port simply closes while the server
// sleeps, it doesn't need a billing hook to exist.
func TestSetServerPlanFlatToMeteredKeepsExtraPort(t *testing.T) {
	svc, fc := newExtraPortSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	// Inject a port directly into the fakeCache (simulates existing port).
	v := fc.m["s1"]
	v.Ports = []store.ServerPort{{ServerID: "s1", Slot: 0, Proto: "udp", ContainerPort: 19132}}
	fc.m["s1"] = v

	// Ensure server is stopped (hibernated) so the plan switch is allowed.
	v = fc.m["s1"]
	v.State = "hibernated"
	fc.m["s1"] = v

	out, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "s1", Plan: "metered"})
	if err != nil {
		t.Fatalf("flat -> metered with an ordinary port: %v", err)
	}
	if out.Plan != "metered" {
		t.Fatalf("plan = %q, want metered", out.Plan)
	}
	// Assert the persisted row, not out.Ports: the real store's SetServerPlan
	// never hydrates Ports (only GetServer does) — out.Ports only passed here
	// because fakeCache.SetServerPlan returns the whole in-memory struct
	// (branch-review Finding 5, 2026-07-28).
	if len(fc.m["s1"].Ports) != 1 || fc.m["s1"].Ports[0].ContainerPort != 19132 {
		t.Fatalf("port lost on plan switch: %+v", fc.m["s1"].Ports)
	}
}

// TestAddServerPortValidation checks input validation errors.
func TestAddServerPortValidation(t *testing.T) {
	svc, _ := newExtraPortSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}

	// Bad proto.
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "sctp", ContainerPort: 1234, Label: "x",
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad proto: want InvalidArgument, got %v", err)
	}

	// Port out of range.
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 0, Label: "x",
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("port=0: want InvalidArgument, got %v", err)
	}

	// Label too long (> 40 runes).
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 1234, Label: "12345678901234567890123456789012345678901",
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("long label: want InvalidArgument, got %v", err)
	}
}

// TestAddServerPort_ReservedPorts verifies that AddServerPort rejects container ports
// 25565 (game) and 25575 (RCON) with InvalidArgument, preventing loopback binding exposure.
func TestAddServerPort_ReservedPorts(t *testing.T) {
	svc, fc := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 1000, 2)
	ctx := ownerCtx("a")

	// Create a flat server.
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	// Set the addr so the server passes the host-port derivation.
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	// RCON port 25575 must be rejected.
	_, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 25575, Label: "rcon-exposure",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("container_port=25575: want InvalidArgument, got %v", err)
	}

	// Game port 25565 must be rejected.
	_, err = svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 25565, Label: "game-exposure",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("container_port=25565: want InvalidArgument, got %v", err)
	}
}

// TestRemoveServerPort verifies that RemoveServerPort removes the port at the given slot.
func TestRemoveServerPort(t *testing.T) {
	svc, fc := newExtraPortSvc()
	svc.SetExtraPortConfig(2000, 1000, 5)
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}

	// Add two ports.
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "udp", ContainerPort: 19132, Label: "Geyser",
	}); err != nil {
		t.Fatalf("add port 0: %v", err)
	}
	if _, err := svc.AddServerPort(ctx, &pb.AddServerPortRequest{
		Id: "s1", Proto: "tcp", ContainerPort: 8100, Label: "map",
	}); err != nil {
		t.Fatalf("add port 1: %v", err)
	}

	// Remove slot 0.
	out, err := svc.RemoveServerPort(ctx, &pb.RemoveServerPortRequest{Id: "s1", Slot: 0})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(out.Ports) != 1 || out.Ports[0].Slot != 1 {
		t.Fatalf("after remove, want only slot 1: %+v", out.Ports)
	}
	// fakeCache should reflect the deletion.
	if len(fc.m["s1"].Ports) != 1 {
		t.Fatalf("fakeCache.Ports not updated: %+v", fc.m["s1"].Ports)
	}
}
