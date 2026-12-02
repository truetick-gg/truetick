package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// aliasServer serves /v2/project/<ref> the way Modrinth does: the SAME project
// object comes back whether the ref was the canonical id or the slug. That
// symmetry is the whole point — it is what lets one lookup answer "is this the
// thing already installed under its other name?" from either direction.
//
// Fixture mirrors a live probe on 2026-08-28:
//
//	GET /v2/project/3wmN97b8       -> id 3wmN97b8, slug multiverse-core
//	GET /v2/project/multiverse-core -> the same object
func aliasServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/v2/project/3wmN97b8", "/v2/project/multiverse-core":
			w.Write([]byte(`{"id":"3wmN97b8","slug":"multiverse-core","title":"Multiverse-Core"}`))
		case "/v2/project/hollow":
			// 200 with no id: a non-answer, not a project without an identity.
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

// yew-smp, 2026-08-28: Multiverse-Core rode into MODRINTH_PROJECTS twice,
// as 3wmN97b8 and as multiverse-core. itzg's bulk lookup asked for 13 refs, got
// 12 projects back, and killed the container over the leftover key. Both names
// must resolve to one identity, or the gate that stops that can only catch half
// the orderings.
func TestModrinthProjectAliases(t *testing.T) {
	up, calls := aliasServer(t)
	m := newModrinth(up.URL)
	ctx := context.Background()

	want := ProjectIdentity{ID: "3wmN97b8", Slug: "multiverse-core"}
	for _, ref := range []string{"3wmN97b8", "multiverse-core"} {
		got, err := m.ProjectAliases(ctx, ref)
		if err != nil {
			t.Fatalf("ProjectAliases(%q): %v", ref, err)
		}
		if got != want {
			t.Errorf("ProjectAliases(%q) = %+v, want %+v", ref, got, want)
		}
	}
	if *calls != 2 {
		t.Errorf("upstream calls = %d, want 2 (one per ref, no retries)", *calls)
	}

	if _, err := m.ProjectAliases(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: want ErrNotFound, got %v", err)
	}
	// A body with no id is a non-answer. Returning ProjectIdentity{} with a nil
	// error would hand the caller an identity that matches nothing and quietly
	// disable the duplicate check for that add.
	if _, err := m.ProjectAliases(ctx, "hollow"); !errors.Is(err, ErrNotFound) {
		t.Errorf("empty project body: want ErrNotFound, got %v", err)
	}
	// Upstream trouble must stay distinguishable from "no such project": the
	// caller fails closed on both, but only one of them is worth a retry.
	_, err := m.ProjectAliases(ctx, "boom")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("upstream 500: want a transport error, got %v", err)
	}
}

// On the CurseForge rail a mod or plugin is referenced by numeric project id
// and nothing else (ProjectInstallable refuses anything else outright), so
// there is no second name to collide with — and no reason to spend a request
// proving it.
func TestCurseForgeProjectAliasesIsLocal(t *testing.T) {
	up, calls := aliasServer(t)
	c := newCurseForge(up.URL, "k")

	got, err := c.ProjectAliases(context.Background(), "238222")
	if err != nil {
		t.Fatal(err)
	}
	if (got != ProjectIdentity{ID: "238222"}) {
		t.Errorf("ProjectAliases = %+v, want {ID:238222}", got)
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}

// The Service layer caches an identity — it is a property of the project, not
// of the server asking, so a second add on the same rail must not re-ask.
func TestServiceProjectAliasesCaches(t *testing.T) {
	up, calls := aliasServer(t)
	s := New("", "")
	s.modrinth = newModrinth(up.URL)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := s.ProjectAliases(ctx, "modrinth", "multiverse-core"); err != nil {
			t.Fatal(err)
		}
	}
	if *calls != 1 {
		t.Errorf("upstream calls = %d, want 1 (cached)", *calls)
	}
	// A failure is never cached: cached() stores successes only, so an upstream
	// blip cannot pin a wrong identity for a whole TTL.
	for i := 0; i < 2; i++ {
		if _, err := s.ProjectAliases(ctx, "modrinth", "boom"); err == nil {
			t.Fatal("want an error from the 500 fixture")
		}
	}
	if *calls != 3 {
		t.Errorf("upstream calls = %d, want 3 (the two failures were re-asked)", *calls)
	}
}
