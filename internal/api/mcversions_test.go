package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/mcversions"
	"mchost/internal/store"
)

type fakeMCVersions struct {
	versions []string
	latest   string
	err      error
}

func (f *fakeMCVersions) Versions(ctx context.Context) ([]string, string, error) {
	return f.versions, f.latest, f.err
}

func TestListMinecraftVersions(t *testing.T) {
	svc, _ := newVersionSvc()
	svc.SetMCVersions(&fakeMCVersions{versions: []string{"1.21.4", "1.21.1", "1.0"}, latest: "1.21.4"})

	got, err := svc.ListMinecraftVersions(context.Background(), &pb.ListMinecraftVersionsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Latest != "1.21.4" {
		t.Fatalf("latest = %q, want 1.21.4", got.Latest)
	}
	want := []string{"1.21.4", "1.21.1", "1.0"}
	if len(got.Versions) != len(want) {
		t.Fatalf("versions = %v, want %v", got.Versions, want)
	}
	for i := range want {
		if got.Versions[i] != want[i] {
			t.Fatalf("versions = %v, want %v", got.Versions, want)
		}
	}
}

func TestListMinecraftVersionsNilFallback(t *testing.T) {
	svc, _ := newVersionSvc() // mcversions never wired
	got, err := svc.ListMinecraftVersions(context.Background(), &pb.ListMinecraftVersionsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Versions) != len(mcversions.DefaultFallback) {
		t.Fatalf("versions = %v, want DefaultFallback %v", got.Versions, mcversions.DefaultFallback)
	}
	if got.Latest != mcversions.DefaultFallback[0] {
		t.Fatalf("latest = %q, want %q", got.Latest, mcversions.DefaultFallback[0])
	}
}

// fakeMCVersionChecker is a version source that also knows every id's type.
type fakeMCVersionChecker struct {
	fakeMCVersions
	types map[string]string
	sure  bool
}

func (f *fakeMCVersionChecker) Lookup(ctx context.Context, v string) (string, string, bool) {
	return f.types[v], f.latest, f.sure
}

func newChecker(sure bool) *fakeMCVersionChecker {
	return &fakeMCVersionChecker{
		fakeMCVersions: fakeMCVersions{versions: []string{"26.3", "1.21.4", "1.20.6", "1.20.1"}, latest: "26.3"},
		types: map[string]string{"26.3": "release", "1.21.4": "release", "1.20.6": "release", "1.20.1": "release",
			"26.4-snapshot-4": "snapshot", "b1.7.3": "old_beta"},
		sure: sure,
	}
}

func newCheckedVersionSvc(sure bool) (*Service, *fakeCache) {
	svc, fc := newVersionSvc()
	svc.SetMCVersions(newChecker(sure))
	return svc, fc
}

func createReq(id, typ, version string) *pb.CreateServerRequest {
	return &pb.CreateServerRequest{Id: id, Hostname: id, Container: "mc_" + id, RamMb: 4096, Type: typ, Version: version, AccountId: "a"}
}

// two customers (2026-10-16): PAPER 1.26.44 — a Bedrock number — was stored
// through the API and every start failed in itzg.
func TestCreateServerRefusesUnknownMCVersion(t *testing.T) {
	svc, fc := newCheckedVersionSvc(true)
	ctx := ownerCtx("a")

	_, err := svc.CreateServer(ctx, createReq("s1", "PAPER", "1.26.44"))
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), "26.3") {
		t.Fatalf("err = %v, want InvalidArgument naming a real version", err)
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("a server with an unknown version was stored")
	}
	for i, c := range []struct{ typ, version string }{
		{"PAPER", "26.3"}, {"PAPER", "LATEST"}, {"PAPER", "latest"}, {"PAPER", ""},
		{"VANILLA", "26.4-snapshot-4"}, {"FABRIC", "1.20.1"}, {"FORGE", "1.20.1"}, {"NEOFORGE", "1.21.4"},
	} {
		id := fmt.Sprintf("ok%d", i)
		if _, err := svc.CreateServer(ctx, createReq(id, c.typ, c.version)); err != nil {
			t.Fatalf("%s %q: %v", c.typ, c.version, err)
		}
	}
	for i, c := range []struct{ typ, version string }{
		{"FORGE", "1.26.44"}, {"VANILLA", "1.26.44"},
	} {
		id := fmt.Sprintf("bad%d", i)
		if _, err := svc.CreateServer(ctx, createReq(id, c.typ, c.version)); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("%s %q: err = %v, want InvalidArgument", c.typ, c.version, err)
		}
	}
}

// Paper and Purpur build releases only: a snapshot is a real Mojang id, but
// itzg finds no Paper build for it and fails the start like an unknown id.
func TestCreateServerRefusesSnapshotForPaperAndPurpur(t *testing.T) {
	svc, fc := newCheckedVersionSvc(true)
	for _, typ := range []string{"PAPER", "PURPUR"} {
		_, err := svc.CreateServer(ownerCtx("a"), createReq("s1", typ, "26.4-snapshot-4"))
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), "releases only") {
			t.Fatalf("%s: err = %v, want InvalidArgument (releases only)", typ, err)
		}
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("a Paper server on a snapshot was stored")
	}
}

func TestUpdateServerVersionRefusesUnknownMCVersion(t *testing.T) {
	svc, fc := newCheckedVersionSvc(true)
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, createReq("s1", "PAPER", "1.20.6")); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1.26.44", "1.21;rm -rf", "b1.7.3"} {
		if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "PAPER", Version: v}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("version %q: err = %v, want InvalidArgument", v, err)
		}
		if fc.m["s1"].Version != "1.20.6" {
			t.Fatalf("version %q was stored: %q", v, fc.m["s1"].Version)
		}
	}
	// No guard was left behind: a valid change right after goes through.
	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "s1", Type: "PAPER", Version: "26.3"}); err != nil {
		t.Fatal(err)
	}
}

func TestAdminSetServerVersionRefusesUnknownMCVersion(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", State: "start_failed", Type: "PAPER", Version: "1.26.44", RamMB: 16384}}}
	svc := powerSvc(fc, &fakeRouter{}, nil, nil, false, nil, nil, nil)
	svc.SetMCVersions(newChecker(true))

	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PAPER", Version: "1.26.45"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
	// The repair the admin made for two customers goes through, guard free.
	if _, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "s1", Type: "PAPER", Version: "26.3"}); err != nil {
		t.Fatal(err)
	}
	if fc.m["s1"].Version != "26.3" {
		t.Fatalf("stored = %q, want 26.3", fc.m["s1"].Version)
	}
}

func TestMCVersionCheckWithoutManifestDoesNotRefuse(t *testing.T) {
	svc, _ := newCheckedVersionSvc(false)
	if _, err := svc.CreateServer(ownerCtx("a"), createReq("s1", "PAPER", "1.26.44")); err != nil {
		t.Fatalf("no manifest to judge by, yet refused: %v", err)
	}
}

func TestMCVersionCheckSkipsNonMinecraftCores(t *testing.T) {
	svc, _ := newCheckedVersionSvc(true)
	for _, typ := range []string{"VELOCITY", "PUMPKIN"} {
		if err := svc.checkMCVersionExists(context.Background(), typ, "3.4.0"); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
	}
}
