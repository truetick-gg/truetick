package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newBedrockSvc builds a service and fakeCache/fakeMods for Bedrock crossplay
// tests, mirroring the pattern used in extraports_test.go (newExtraPortSvc)
// and mods_test.go (newFakeMods).
func newBedrockSvc() (*Service, *fakeCache, *fakeMods) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fm := newFakeMods()
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetExtraPortConfig(2000, 1000, 5)
	return svc, fc, fm
}

// hasBedrockPort reports whether the server has a 19132/udp extra port.
func hasBedrockPort(fc *fakeCache, id string) bool {
	for _, p := range fc.m[id].Ports {
		if p.Proto == "udp" && p.ContainerPort == 19132 {
			return true
		}
	}
	return false
}

// hasPort reports whether the server has an extra port with the given
// proto/container port (used with bedrockPort/bedrockPortProto so the tests
// exercise the same constants the implementation does).
func hasPort(t *testing.T, svc *Service, id, proto string, containerPort int) bool {
	t.Helper()
	got, ok := svc.cache.GetServer(t.Context(), id)
	if !ok {
		t.Fatalf("server %q not found", id)
	}
	for _, p := range got.Ports {
		if p.Proto == proto && p.ContainerPort == containerPort {
			return true
		}
	}
	return false
}

// listMods returns the modrinth-sourced mods on a server, via the same fakeMods
// map every other test in this package reads.
func listMods(t *testing.T, svc *Service, id string) []store.ServerMod {
	t.Helper()
	fm, ok := svc.mods.(*fakeMods)
	if !ok {
		t.Fatalf("svc.mods is not *fakeMods: %T", svc.mods)
	}
	return fm.mods[id]
}

func TestSetBedrockCrossplaySetsFlagAndPort(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a1")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a1",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	got, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a1", Enabled: true})
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !got.BedrockCrossplay {
		t.Fatalf("flag not reported back")
	}
	if !hasPort(t, svc, "s1", "udp", 19132) {
		t.Fatalf("bedrock port not added")
	}
	// No mod rows any more: the Modrinth rail is what broke Paper boots.
	if mods := listMods(t, svc, "s1"); len(mods) != 0 {
		t.Fatalf("bundle must not create server_mods rows, got %v", mods)
	}
}

func TestSetBedrockCrossplayDisableClearsBoth(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a1")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a1",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	if _, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a1", Enabled: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}

	got, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a1", Enabled: false})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got.BedrockCrossplay {
		t.Fatalf("flag not cleared")
	}
	if hasPort(t, svc, "s1", "udp", 19132) {
		t.Fatalf("bedrock port not removed")
	}
}

// The bundle's URLs are Spigot builds and BuildEnv skips modpacks, so promising
// crossplay there would be a flag the server can never honour.
func TestSetBedrockCrossplayRejectsModpackServer(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	fc.m["s2"] = store.Server{ID: "s2", AccountID: "a1", Plan: "flat", Type: "FABRIC", ModpackPlatform: "MODRINTH", State: "hibernated"}

	_, err := svc.SetBedrockCrossplay(ownerCtx("a1"), &pb.SetBedrockCrossplayRequest{ServerId: "s2", AccountId: "a1", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err = %v, want FailedPrecondition", err)
	}
}

func TestBedrockCrossplayEnableOnFlat(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	out, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if out == nil || out.Id != "s1" {
		t.Fatalf("expected refreshed Server, got %+v", out)
	}
	if !out.BedrockCrossplay {
		t.Fatalf("expected BedrockCrossplay flag set on response, got %+v", out)
	}
	if !hasBedrockPort(fc, "s1") {
		t.Fatalf("expected 19132/udp port present, got %+v", fc.m["s1"].Ports)
	}
	// Response Server also reflects the port (toPB hydrates Ports).
	found := false
	for _, p := range out.Ports {
		if p.Proto == "udp" && p.ContainerPort == 19132 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected response Server.Ports to include 19132/udp, got %+v", out.Ports)
	}
}

func TestBedrockCrossplayEnableIdempotent(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	var last *pb.Server
	for i := 0; i < 2; i++ {
		out, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: true})
		if err != nil {
			t.Fatalf("enable #%d: %v", i, err)
		}
		last = out
	}

	if last == nil || !last.BedrockCrossplay {
		t.Fatalf("expected flag set after repeated enable, got %+v", last)
	}
	portCount := 0
	for _, p := range fc.m["s1"].Ports {
		if p.Proto == "udp" && p.ContainerPort == 19132 {
			portCount++
		}
	}
	if portCount != 1 {
		t.Fatalf("expected exactly one 19132/udp port, got %d", portCount)
	}
}

func TestBedrockCrossplayDisable(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	if _, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}

	// First disable clears the flag and removes the port.
	out, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: false})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if out.BedrockCrossplay {
		t.Fatalf("expected flag cleared, got %+v", out)
	}
	if hasBedrockPort(fc, "s1") {
		t.Fatalf("expected port removed, got %+v", fc.m["s1"].Ports)
	}
	if out == nil || out.Id != "s1" {
		t.Fatalf("expected refreshed Server, got %+v", out)
	}

	// Second disable is a no-op success.
	if _, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: false}); err != nil {
		t.Fatalf("second disable: %v", err)
	}
}

func TestBedrockCrossplayMeteredRejected(t *testing.T) {
	svc, _, _ := newBedrockSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "a",
		// Plan omitted -> defaults to "metered".
	}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for metered, got %v", err)
	}
}

func TestBedrockCrossplayOwnership(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", Plan: "flat", State: "hibernated"}

	// Caller acc-B asserting a foreign account_id (acc-A, not their own) must
	// be rejected before the server is even touched.
	_, err := svc.SetBedrockCrossplay(ownerCtx("acc-B"), &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "acc-A", Enabled: true})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for foreign account_id, got %v", err)
	}
}

// TestBedrockCrossplaySeversForeignServerMasked mirrors
// TestStartServerRejectsNonOwner (ownership_test.go): the caller is honest
// about their OWN account_id (passes requireMemberOf), but the server_id they
// name belongs to a different account. Existence must be masked as NotFound
// (not PermissionDenied, which would leak that the server exists under
// someone else's account) — regression coverage for the most sensitive branch
// in SetBedrockCrossplay's ownership check.
func TestBedrockCrossplaySeversForeignServerMasked(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", Plan: "flat", State: "hibernated"}

	_, err := svc.SetBedrockCrossplay(ownerCtx("acc-B"), &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "acc-B", Enabled: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for foreign server, got %v", err)
	}
}

// TestSetBedrockCrossplayRejectsNonPaperType is the whole-branch-review
// regression test (Critical finding, 2026-07-21): before this fix the enable
// branch only rejected Type == "VANILLA" and ModpackPlatform != "", so a flat
// plain FABRIC server (neither) passed the RPC, got the flag and the
// 19132/udp port, and the panel would claim the bundle was installed while
// provision.BuildEnv's bedrockBundleEnabled (gated on paperFamilyPlain) had
// silently emitted PLUGINS="" and installed nothing. The gate now shares
// provision.PaperFamilyPlain with the installer, so FABRIC is rejected the
// same way VANILLA and modpacks already were.
func TestSetBedrockCrossplayRejectsNonPaperType(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", Type: "FABRIC", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	_, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for fabric, got %v", err)
	}
	if fc.m["s1"].BedrockCrossplay {
		t.Fatalf("expected flag not set for rejected fabric enable, got %+v", fc.m["s1"])
	}
	if hasBedrockPort(fc, "s1") {
		t.Fatalf("expected no port added for rejected fabric enable, got %+v", fc.m["s1"].Ports)
	}
}

func TestBedrockCrossplayVanillaRejected(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", Type: "VANILLA", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	fc.m["s1"] = v

	_, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for vanilla, got %v", err)
	}
	if fc.m["s1"].BedrockCrossplay {
		t.Fatalf("expected flag not set for rejected vanilla enable, got %+v", fc.m["s1"])
	}
	if hasBedrockPort(fc, "s1") {
		t.Fatalf("expected no port added for rejected vanilla enable, got %+v", fc.m["s1"].Ports)
	}
}

func TestBedrockCrossplayEnableAtomicOnPortLimit(t *testing.T) {
	svc, fc, _ := newBedrockSvc()
	ctx := ownerCtx("a")

	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 4096, Plan: "flat", AccountId: "a",
	}); err != nil {
		t.Fatal(err)
	}
	v := fc.m["s1"]
	v.Addr = "127.0.0.1:25601"
	// newBedrockSvc configures a max of 5 extra ports (SetExtraPortConfig(2000,
	// 1000, 5)); fill all 5 slots with unrelated dummy ports so the 19132/udp
	// port bedrockEnable wants to add has nowhere to go.
	for i := 0; i < 5; i++ {
		v.Ports = append(v.Ports, store.ServerPort{ServerID: "s1", Slot: i, Proto: "tcp", ContainerPort: 30000 + i, Label: "dummy"})
	}
	fc.m["s1"] = v

	_, err := svc.SetBedrockCrossplay(ctx, &pb.SetBedrockCrossplayRequest{ServerId: "s1", AccountId: "a", Enabled: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for port limit reached, got %v", err)
	}
	// Atomic ordering (check-then-mutate): the port-limit check must fail
	// before the flag is set, or the flag would be left on with no port to
	// match on the next restart.
	if fc.m["s1"].BedrockCrossplay {
		t.Fatalf("expected flag not set when port limit blocks enable, got %+v", fc.m["s1"])
	}
	if hasBedrockPort(fc, "s1") {
		t.Fatalf("expected no bedrock port added, got %+v", fc.m["s1"].Ports)
	}
	if len(fc.m["s1"].Ports) != 5 {
		t.Fatalf("expected the 5 dummy ports untouched, got %d: %+v", len(fc.m["s1"].Ports), fc.m["s1"].Ports)
	}
}
