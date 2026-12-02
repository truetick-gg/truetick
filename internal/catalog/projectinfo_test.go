package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Recorded GET /v2/project/<ref> answers (2026-09-23), trimmed to the fields
// the catalog reads. server_side is Modrinth's own marker:
//
//	sodium   AANobbMI "unsupported" — renders the client's frames
//	chunky   fALzjamp "optional"
//	dynmap   fRQREgAc "unknown"     — a project that never said
const (
	chunkyProject = `{"id":"fALzjamp","slug":"chunky","title":"Chunky","project_type":"mod","server_side":"optional","client_side":"optional","loaders":["bukkit","fabric","folia","forge","neoforge","paper","spigot","sponge"],"game_versions":["1.21.1","1.21.11","26.2"]}`
	dynmapProject = `{"id":"fRQREgAc","slug":"dynmap","title":"Dynmap®","project_type":"mod","server_side":"unknown","client_side":"unknown","loaders":["fabric","forge","paper","spigot"],"game_versions":["1.21.4"]}`
)

func projectInfoServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/v2/project/sodium", "/v2/project/AANobbMI":
			w.Write([]byte(sodiumProject))
		case "/v2/project/chunky":
			w.Write([]byte(chunkyProject))
		case "/v2/project/dynmap":
			w.Write([]byte(dynmapProject))
		case "/v2/project/hollow":
			w.Write([]byte(`{}`))
		case "/v2/project/boom":
			w.WriteHeader(500)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// cnt-07, the add-time half. The search facet keeps client-side-only mods out
// of the list, but an add can still name one directly (the public API, the
// CLI, a project id copied from Modrinth), and the compatibility gate passes
// it: Sodium HAS Fabric builds for 1.21.1. What it lacks is a server side.
func TestModrinthProjectInfoMarksClientOnlyMods(t *testing.T) {
	up, _ := projectInfoServer(t)
	m := newModrinth(up.URL)
	ctx := context.Background()

	sodium, err := m.ProjectInfo(ctx, "sodium")
	if err != nil {
		t.Fatal(err)
	}
	if sodium.ID != "AANobbMI" || sodium.Slug != "sodium" || sodium.Title != "Sodium" {
		t.Errorf("sodium = %+v", sodium)
	}
	if !sodium.ClientOnly {
		t.Error("sodium: ClientOnly = false; Modrinth lists it server_side unsupported")
	}
	for _, typ := range []string{"FABRIC", "FORGE", "NEOFORGE"} {
		if err := sodium.RunsOnServer(typ); !errors.Is(err, ErrClientOnly) {
			t.Errorf("sodium on %s: want ErrClientOnly, got %v", typ, err)
		}
	}

	chunky, err := m.ProjectInfo(ctx, "chunky")
	if err != nil {
		t.Fatal(err)
	}
	if chunky.ClientOnly || chunky.RunsOnServer("FABRIC") != nil {
		t.Errorf("chunky (server_side optional) must run on a server: %+v", chunky)
	}
	// "unknown" is a project that never said. Refusing it would put words in
	// its author's mouth.
	dynmap, err := m.ProjectInfo(ctx, "dynmap")
	if err != nil {
		t.Fatal(err)
	}
	if dynmap.ClientOnly {
		t.Errorf("dynmap (server_side unknown) must not read as client-only: %+v", dynmap)
	}
}

// The verdict is about mod loaders, where the facet applies too. A plugin
// server never gets a client-side mod past the loader check in the first place,
// and a plugin project with odd metadata is not this check's business.
func TestProjectInfoRunsOnServerIgnoresPluginServers(t *testing.T) {
	info := ProjectInfo{ProjectIdentity: ProjectIdentity{ID: "AANobbMI", Slug: "sodium"}, Title: "Sodium", ClientOnly: true}
	for _, typ := range []string{"PAPER", "PURPUR"} {
		if err := info.RunsOnServer(typ); err != nil {
			t.Errorf("%s: want nil, got %v", typ, err)
		}
	}
}

func TestModrinthProjectInfoFailures(t *testing.T) {
	up, _ := projectInfoServer(t)
	m := newModrinth(up.URL)
	ctx := context.Background()

	if _, err := m.ProjectInfo(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: want ErrNotFound, got %v", err)
	}
	// 200 with no id is a non-answer, not a project (same rule as ProjectAliases).
	if _, err := m.ProjectInfo(ctx, "hollow"); !errors.Is(err, ErrNotFound) {
		t.Errorf("empty body: want ErrNotFound, got %v", err)
	}
	_, err := m.ProjectInfo(ctx, "boom")
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrClientOnly) {
		t.Errorf("upstream 500: want a transport error, got %v", err)
	}
}

// Cached like an identity — a property of the project, not of the server
// asking — and a failure is never cached.
func TestServiceProjectInfoCaches(t *testing.T) {
	up, calls := projectInfoServer(t)
	s := testService(t, up.URL)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		info, err := s.ProjectInfo(ctx, "modrinth", "sodium")
		if err != nil || !info.ClientOnly {
			t.Fatalf("call %d: %+v, %v", i, info, err)
		}
	}
	if *calls != 1 {
		t.Errorf("upstream calls = %d, want 1 (cached)", *calls)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.ProjectInfo(ctx, "modrinth", "boom"); err == nil {
			t.Fatal("want an error from the 500 fixture")
		}
	}
	if *calls != 3 {
		t.Errorf("upstream calls = %d, want 3 (failures re-asked)", *calls)
	}
}

// CurseForge marks client/server per FILE (the Client/Server tags in a file's
// gameVersions), not per project, so there is no project-level answer to give
// — and no reason to spend a request to give none.
func TestCurseForgeProjectInfoIsLocal(t *testing.T) {
	up, calls := projectInfoServer(t)
	c := newCurseForge(up.URL, "k")
	info, err := c.ProjectInfo(context.Background(), "238222")
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != "238222" || info.ClientOnly {
		t.Errorf("info = %+v, want {ID:238222} and not client-only", info)
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}
