package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// Recorded 2026-09-23: GET /v2/project/<id>/version?loaders=[…]&game_versions=[…],
// trimmed to the fields the catalog reads.
const (
	// Chunky (fALzjamp), fabric / 1.21.1 — 2 of 2. Both builds require Fabric
	// API (P7dR8mSH); without it Fabric Loader refuses to start the server.
	chunkyFabric1211 = `[{"id":"RVFHfo1D","name":"Chunky 1.4.23","version_number":"1.4.23","version_type":"release","loaders":["fabric"],"game_versions":["1.21","1.21.1"],"dependencies":[{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"Chunky-Fabric-1.4.23.jar"}]},{"id":"dPliWter","name":"Chunky 1.4.16","version_number":"1.4.16","version_type":"release","loaders":["fabric"],"game_versions":["1.21","1.21.1"],"dependencies":[{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"Chunky-1.4.16.jar"}]}]`
	// Ledger (LVN9ygNV), fabric / 1.21.1 — 1 of 2. Mixed dependency types:
	// an "incompatible" one that must not be installed, two required ones.
	ledgerFabric1211 = `[{"id":"t1AtqfxZ","name":"1.3.5","version_number":"1.3.5","version_type":"release","loaders":["fabric","quilt"],"game_versions":["1.21","1.21.1"],"dependencies":[{"version_id":null,"project_id":"MLYQ9VGP","file_name":null,"dependency_type":"incompatible"},{"version_id":null,"project_id":"Ha28R6CL","file_name":null,"dependency_type":"required"},{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"ledger-1.3.5.jar"},{"filename":"ledger-1.3.5-dev-all.jar"},{"filename":"ledger-1.3.5-sources.jar"}]}]`
	// TPS HUD (2UeET9aA), paper+spigot+bukkit / 1.21.8 — 1 of 2. ONE build for
	// six loaders, Fabric and Quilt among them, and its "required" list is the
	// Fabric side's: Fabric API and Fabric Language Kotlin, neither of which
	// has any Paper build.
	tpsHudPaper1218 = `[{"id":"uJS6jRGq","name":"1.9.0+1.21.8","version_number":"1.9.0+1.21.8","version_type":"release","loaders":["bukkit","fabric","paper","purpur","quilt","spigot"],"game_versions":["1.21.7","1.21.8"],"dependencies":[{"version_id":null,"project_id":"mOgUt4GM","file_name":null,"dependency_type":"optional"},{"version_id":null,"project_id":"1eAoo2KR","file_name":null,"dependency_type":"optional"},{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"},{"version_id":null,"project_id":"Ha28R6CL","file_name":null,"dependency_type":"required"}],"files":[{"filename":"tps-hud-1.9.0+1.21.8.jar"}]}]`
)

func buildServer(t *testing.T, routes map[string]string) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		key := r.URL.Path
		if q := r.URL.Query(); q.Get("loaders") != "" || q.Get("game_versions") != "" {
			key += "|" + q.Get("loaders") + "|" + q.Get("game_versions")
		}
		body, ok := routes[key]
		switch {
		case !ok:
			w.WriteHeader(404)
		case body == "500":
			w.WriteHeader(500)
		default:
			w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// cnt-01. Chunky's Fabric builds require Fabric API. Nothing read that: the
// gate wrote chunky alone, itzg installed chunky alone, and Fabric Loader
// refused to start the server — on a wake-on-join with a player waiting.
func TestModrinthProjectBuildReadsRequiredDependencies(t *testing.T) {
	up, _ := buildServer(t, map[string]string{
		`/v2/project/fALzjamp/version|["fabric"]|["1.21.1"]`: chunkyFabric1211,
		`/v2/project/LVN9ygNV/version|["fabric"]|["1.21.1"]`: ledgerFabric1211,
	})
	m := newModrinth(up.URL)
	ctx := context.Background()

	b, err := m.ProjectBuild(ctx, "fALzjamp", "", "FABRIC", "1.21.1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Requirement{{ProjectID: "P7dR8mSH"}}; !reflect.DeepEqual(b.Requires, want) {
		t.Errorf("chunky requires %+v, want %+v", b.Requires, want)
	}
	if b.ForeignLoaders {
		t.Error("chunky's build targets fabric only; ForeignLoaders must be false")
	}
	// Every build's file names, so a copy placed by hand is recognisable
	// whichever of them it is.
	if want := []string{"Chunky-Fabric-1.4.23.jar", "Chunky-1.4.16.jar"}; !reflect.DeepEqual(b.FileNames, want) {
		t.Errorf("file names %v, want %v", b.FileNames, want)
	}

	// Only "required" counts: an "incompatible" entry is the opposite of a
	// dependency, and optional ones are the owner's call.
	b, err = m.ProjectBuild(ctx, "LVN9ygNV", "", "FABRIC", "1.21.1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Requirement{{ProjectID: "Ha28R6CL"}, {ProjectID: "P7dR8mSH"}}; !reflect.DeepEqual(b.Requires, want) {
		t.Errorf("ledger requires %+v, want %+v", b.Requires, want)
	}
	// Ledger's build also lists quilt: a loader this FABRIC server is not.
	if !b.ForeignLoaders {
		t.Error("ledger's build also targets quilt; ForeignLoaders must be true")
	}
}

// A build shared across loaders carries the union of their dependency lists.
// TPS HUD's Paper jar "requires" Fabric API — true of its Fabric side only.
// The build says so by also targeting loaders outside this server's family.
func TestModrinthProjectBuildFlagsForeignLoaders(t *testing.T) {
	up, _ := buildServer(t, map[string]string{
		`/v2/project/2UeET9aA/version|["paper","spigot","bukkit"]|["1.21.8"]`: tpsHudPaper1218,
	})
	b, err := newModrinth(up.URL).ProjectBuild(context.Background(), "2UeET9aA", "", "PAPER", "1.21.8")
	if err != nil {
		t.Fatal(err)
	}
	if !b.ForeignLoaders {
		t.Error("tps-hud's build targets fabric and quilt too; ForeignLoaders must be true")
	}
	if want := []Requirement{{ProjectID: "P7dR8mSH"}, {ProjectID: "Ha28R6CL"}}; !reflect.DeepEqual(b.Requires, want) {
		t.Errorf("requires %+v, want %+v", b.Requires, want)
	}
}

// The build whose dependencies count is the one itzg installs: the newest
// release (Modrinth lists newest first, and itzg asks for versionType=release)
// or the pinned one. The shapes below are synthetic, built to isolate that
// choice; every field is one Modrinth really sends.
func TestModrinthProjectBuildPicksTheBuildItzgInstalls(t *testing.T) {
	const betaFirst = `[` +
		`{"id":"b2","version_number":"2.0-beta","version_type":"beta","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[{"project_id":"BETADEP1","dependency_type":"required"}],"files":[{"filename":"x-2.0-beta.jar"}]},` +
		`{"id":"r1","version_number":"1.0","version_type":"release","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[{"project_id":"RELDEP01","dependency_type":"required"}],"files":[{"filename":"x-1.0.jar"}]}]`
	const betasOnly = `[{"id":"b1","version_number":"1.0-beta","version_type":"beta","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[],"files":[]}]`
	const untyped = `[{"id":"u1","version_number":"3.0","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[{"project_id":"UNTYPED1","dependency_type":"required"}],"files":[]}]`
	up, _ := buildServer(t, map[string]string{
		`/v2/project/x/version|["fabric"]|["1.21.1"]`:       betaFirst,
		`/v2/project/betas/version|["fabric"]|["1.21.1"]`:   betasOnly,
		`/v2/project/untyped/version|["fabric"]|["1.21.1"]`: untyped,
		`/v2/project/none/version|["fabric"]|["1.21.1"]`:    `[]`,
	})
	m := newModrinth(up.URL)
	ctx := context.Background()
	req := func(ref, pin string) []Requirement {
		t.Helper()
		b, err := m.ProjectBuild(ctx, ref, pin, "FABRIC", "1.21.1")
		if err != nil {
			t.Fatalf("%s pin %q: %v", ref, pin, err)
		}
		return b.Requires
	}

	if got := req("x", ""); !reflect.DeepEqual(got, []Requirement{{ProjectID: "RELDEP01"}}) {
		t.Errorf("unpinned: %+v, want the newest RELEASE's dependencies", got)
	}
	// Pinned by id or by version number — itzg accepts either after the colon.
	for _, pin := range []string{"b2", "2.0-beta"} {
		if got := req("x", pin); !reflect.DeepEqual(got, []Requirement{{ProjectID: "BETADEP1"}}) {
			t.Errorf("pinned %q: %+v, want the pinned build's dependencies", pin, got)
		}
	}
	// A pin that is not one of this server's builds names a build we cannot
	// read: no dependencies claimed, and no verdict either — the compatibility
	// gate decided about the pin already.
	if got := req("x", "9.9"); len(got) != 0 {
		t.Errorf("unknown pin: %+v, want none", got)
	}
	// ProjectInstallable's own fail-open: no build states a type at all.
	if got := req("untyped", ""); !reflect.DeepEqual(got, []Requirement{{ProjectID: "UNTYPED1"}}) {
		t.Errorf("untyped: %+v", got)
	}
	if _, err := m.ProjectBuild(ctx, "betas", "", "FABRIC", "1.21.1"); !errors.Is(err, ErrPrereleaseOnly) {
		t.Errorf("betas only: want ErrPrereleaseOnly, got %v", err)
	}
	if _, err := m.ProjectBuild(ctx, "none", "", "FABRIC", "1.21.1"); !errors.Is(err, ErrIncompatible) {
		t.Errorf("no build: want ErrIncompatible, got %v", err)
	}
	if _, err := m.ProjectBuild(ctx, "gone", "", "FABRIC", "1.21.1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: want ErrNotFound, got %v", err)
	}
	// No Minecraft version to ask about: nothing is claimed.
	if b, err := m.ProjectBuild(ctx, "x", "", "FABRIC", "LATEST"); err != nil || len(b.Requires) != 0 {
		t.Errorf("LATEST: %+v, %v — want an empty build and no error", b, err)
	}
}

// Modrinth's dependency object may name the dependency by version id only
// (project_id null) or, for something outside Modrinth, by file name only.
// Surveyed 2026-09-23 — the newest release of the 100 most-downloaded Fabric
// 1.21.1 mods and of the 100 most-downloaded Paper 1.21.8 plugins — every
// required dependency carried its project id, but the API allows both other
// forms: a version id resolves to its project (GET /v2/version/<id>, recorded
// below; an unknown id answers 404), a bare file name is reported as something
// the catalog cannot install.
func TestModrinthProjectBuildResolvesOtherDependencyForms(t *testing.T) {
	const deps = `[{"id":"v1","version_number":"1.0","version_type":"release","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[` +
		`{"version_id":"Mys3P7lK","project_id":null,"file_name":null,"dependency_type":"required"},` +
		`{"version_id":null,"project_id":null,"file_name":"somelib-1.0.jar","dependency_type":"required"},` +
		`{"version_id":"GONE0000","project_id":null,"file_name":null,"dependency_type":"required"}],"files":[]}]`
	up, _ := buildServer(t, map[string]string{
		`/v2/project/x/version|["fabric"]|["1.21.1"]`: deps,
		// GET /v2/version/Mys3P7lK (recorded 2026-09-23, trimmed): Fabric API 0.116.17+1.21.1.
		`/v2/version/Mys3P7lK`: `{"id":"Mys3P7lK","project_id":"P7dR8mSH","version_number":"0.116.17+1.21.1"}`,
	})
	b, err := newModrinth(up.URL).ProjectBuild(context.Background(), "x", "", "FABRIC", "1.21.1")
	if err != nil {
		t.Fatal(err)
	}
	want := []Requirement{{ProjectID: "P7dR8mSH"}, {External: "somelib-1.0.jar"}, {External: "version GONE0000"}}
	if !reflect.DeepEqual(b.Requires, want) {
		t.Errorf("requires %+v, want %+v", b.Requires, want)
	}
}

func TestServiceProjectBuildCachesVerdictsNotFailures(t *testing.T) {
	up, calls := buildServer(t, map[string]string{
		`/v2/project/fALzjamp/version|["fabric"]|["1.21.1"]`: chunkyFabric1211,
		`/v2/project/none/version|["fabric"]|["1.21.1"]`:     `[]`,
		`/v2/project/boom/version|["fabric"]|["1.21.1"]`:     "500",
	})
	s := testService(t, up.URL)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if b, err := s.ProjectBuild(ctx, "modrinth", "fALzjamp", "", "FABRIC", "1.21.1"); err != nil || len(b.Requires) != 1 {
			t.Fatalf("call %d: %+v, %v", i, b, err)
		}
		if _, err := s.ProjectBuild(ctx, "modrinth", "none", "", "FABRIC", "1.21.1"); !errors.Is(err, ErrIncompatible) {
			t.Fatalf("call %d: want ErrIncompatible, got %v", i, err)
		}
	}
	if *calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (a build and a verdict, each cached)", *calls)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.ProjectBuild(ctx, "modrinth", "boom", "", "FABRIC", "1.21.1"); err == nil {
			t.Fatal("want an upstream error")
		}
	}
	if *calls != 4 {
		t.Errorf("upstream calls = %d, want 4 (failures re-asked)", *calls)
	}
}

// Dependencies are not modelled on the CurseForge rail yet (files carry a
// relationType list, never read here): an empty build that adds nothing, and
// no request spent on it.
func TestCurseForgeProjectBuildClaimsNoDependencies(t *testing.T) {
	up, calls := buildServer(t, map[string]string{})
	b, err := newCurseForge(up.URL, "k").ProjectBuild(context.Background(), "31043", "", "PAPER", "1.21.11")
	if err != nil || len(b.Requires) != 0 {
		t.Errorf("CurseForge build = %+v, %v; want empty, nil", b, err)
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}
