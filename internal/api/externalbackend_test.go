package api

import (
	"strconv"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newExternalBackendSvc builds a service and fakeCache for external-backend
// port tests, mirroring newBedrockSvc (bedrock_test.go).
func newExternalBackendSvc() (*Service, *fakeCache) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fm := newFakeMods()
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetExternalBackendPortRange(33000, 33511)
	return svc, fc
}

func TestSetExternalBackendEnableAllocatesPort(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	resp, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if resp.ExternalBackendPort < 33000 || resp.ExternalBackendPort > 33511 {
		t.Fatalf("port not allocated in range: %d", resp.ExternalBackendPort)
	}
	if fc.m["s1"].ExternalBackendPort != int(resp.ExternalBackendPort) {
		t.Fatalf("store row not updated: %+v", fc.m["s1"])
	}
}

// TestSetExternalBackendEnableIdempotent asserts TRUE idempotency: a repeat
// enable on an already-enabled server returns the SAME port, not just "some"
// port in range. This matters because the port is pinned in an EXTERNAL
// proxy's config on another host we can't push updates to — a silent port
// change on a re-click (double-submit / retry) would break that config
// invisibly (Task 5 review). The handler now short-circuits on
// srv.ExternalBackendPort > 0 before ever reaching cache.SetExternalBackend,
// so the store/fake's own no-self-exclusion re-allocation behavior (Task 1,
// internal/store/externalbackend.go; see fakeCache.SetExternalBackend's doc)
// is never exercised by a repeat enable.
func TestSetExternalBackendEnableIdempotent(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	first, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if err != nil {
		t.Fatalf("enable #1: %v", err)
	}
	if first.ExternalBackendPort < 33000 || first.ExternalBackendPort > 33511 {
		t.Fatalf("port not allocated in range: %d", first.ExternalBackendPort)
	}
	second, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if err != nil {
		t.Fatalf("enable #2: %v", err)
	}
	if second.ExternalBackendPort != first.ExternalBackendPort {
		t.Fatalf("repeat enable changed the port: first=%d second=%d (must be identical — an external proxy's config is pinned to this port)", first.ExternalBackendPort, second.ExternalBackendPort)
	}
	if fc.m["s1"].ExternalBackendPort != int(first.ExternalBackendPort) {
		t.Fatalf("store row does not match first-allocated port: %+v", fc.m["s1"])
	}
}

func TestSetExternalBackendDisableClearsPort(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	if _, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	out, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: false})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if out.ExternalBackendPort != 0 {
		t.Fatalf("expected port cleared, got %d", out.ExternalBackendPort)
	}
	if fc.m["s1"].ExternalBackendPort != 0 {
		t.Fatalf("store row port not cleared: %+v", fc.m["s1"])
	}

	// Second disable is a no-op success (always allowed, never plan-gated).
	if _, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: false}); err != nil {
		t.Fatalf("second disable: %v", err)
	}
}

// Disable must be possible even on a metered server (e.g. after a downgrade
// with the flag already on) — it is deliberately NOT plan-gated, mirroring
// bedrockDisable.
func TestSetExternalBackendDisableAllowedOnMetered(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "a", Plan: "metered", ExternalBackendPort: 33005, State: "hibernated"}

	out, err := svc.SetExternalBackend(ownerCtx("a"), &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: false})
	if err != nil {
		t.Fatalf("disable on metered: %v", err)
	}
	if out.ExternalBackendPort != 0 {
		t.Fatalf("expected port cleared, got %d", out.ExternalBackendPort)
	}
}

func TestSetExternalBackendRejectsMeteredPlan(t *testing.T) {
	svc, _ := newExternalBackendSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a",
		// Plan omitted -> defaults to "metered".
	}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition (flat-only), got %v", err)
	}
}

func TestSetExternalBackendRejectsNonPaper(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", Type: "VANILLA", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	_, err := svc.SetExternalBackend(ctx, &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition (paper-only), got %v", err)
	}
	if fc.m["s1"].ExternalBackendPort != 0 {
		t.Fatalf("expected no port allocated for rejected vanilla enable, got %+v", fc.m["s1"])
	}
}

func TestSetExternalBackendRejectsModpack(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "a", Plan: "flat", Type: "FABRIC", ModpackPlatform: "MODRINTH", State: "hibernated"}

	_, err := svc.SetExternalBackend(ownerCtx("a"), &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition (paper-only), got %v", err)
	}
}

func TestSetExternalBackendOwnershipRejectsForeignAccountId(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", Plan: "flat", State: "hibernated"}

	// Caller acc-B asserting a foreign account_id (acc-A, not their own) must
	// be rejected before the server is even touched.
	_, err := svc.SetExternalBackend(ownerCtx("acc-B"), &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "acc-A", Enabled: true})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for foreign account_id, got %v", err)
	}
}

// TestSetExternalBackendForeignServerMasked mirrors
// TestBedrockCrossplaySeversForeignServerMasked: the caller is honest about
// their OWN account_id (passes requireMemberOf), but the server_id they name
// belongs to a different account. Existence must be masked as NotFound.
func TestSetExternalBackendForeignServerMasked(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", Plan: "flat", State: "hibernated"}

	_, err := svc.SetExternalBackend(ownerCtx("acc-B"), &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "acc-B", Enabled: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for foreign server, got %v", err)
	}
}

func TestSetExternalBackendResourceExhausted(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	// Range is a single port [33000,33000]; fill it with another server first.
	svc.SetExternalBackendPortRange(33000, 33000)
	fc.m["taken"] = store.Server{ID: "taken", AccountID: "a", Plan: "flat", ExternalBackendPort: 33000, State: "hibernated"}
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "a", Plan: "flat", State: "hibernated"}

	_, err := svc.SetExternalBackend(ownerCtx("a"), &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want ResourceExhausted, got %v", err)
	}
}

// TestSetExternalBackendAddressUsesNodePublicIP confirms toPB computes the
// dial address (net.JoinHostPort(node.PublicIP, port)) once the node registry
// is wired and the node has a public IP.
func TestSetExternalBackendAddressUsesNodePublicIP(t *testing.T) {
	svc, fc := newExternalBackendSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "a", Plan: "flat", NodeID: "na-1", State: "hibernated"}
	svc.SetNodeRegistry([]store.Node{{ID: "na-1", Region: "na", PublicIP: "203.0.113.5"}})

	out, err := svc.SetExternalBackend(ownerCtx("a"), &pb.SetExternalBackendRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	want := "203.0.113.5:" + strconv.Itoa(int(out.ExternalBackendPort))
	if out.ExternalBackendAddress != want {
		t.Fatalf("ExternalBackendAddress = %q, want %q", out.ExternalBackendAddress, want)
	}
}
