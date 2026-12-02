package catalog

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// One catalog add asks the identity gate (ProjectAliases) and the client-side
// check (ProjectInfo) about the same project, and both are the same
// GET /v2/project/<ref>. Cached under separate keys they cost two requests on
// a cold cache, inside the gate's 8 s budget and against Modrinth's 300
// requests a minute per IP. The identity is read off the cached info.
func TestServiceProjectAliasesReusesProjectInfo(t *testing.T) {
	up, calls := aliasServer(t)
	s := testService(t, up.URL)
	ctx := context.Background()

	ident, err := s.ProjectAliases(ctx, "modrinth", "multiverse-core")
	if err != nil {
		t.Fatal(err)
	}
	if want := (ProjectIdentity{ID: "3wmN97b8", Slug: "multiverse-core"}); ident != want {
		t.Fatalf("identity = %+v, want %+v", ident, want)
	}
	info, err := s.ProjectInfo(ctx, "modrinth", "multiverse-core")
	if err != nil || info.ProjectIdentity != ident || info.Title != "Multiverse-Core" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if *calls != 1 {
		t.Errorf("upstream calls = %d, want 1 — the identity and the info are one request", *calls)
	}
	// The other order too.
	if _, err := s.ProjectInfo(ctx, "modrinth", "3wmN97b8"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProjectAliases(ctx, "modrinth", "3wmN97b8"); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Errorf("upstream calls = %d, want 2", *calls)
	}
}

// The compatibility gate (ProjectInstallable) and the dependency read
// (ProjectBuild) ask Modrinth the same file-level question about the project
// being added — GET /v2/project/<ref>/version for the server's loaders and
// version — one right after the other. The answer is kept briefly, so the
// second costs no request.
func TestInstallableThenBuildAskModrinthOnce(t *testing.T) {
	up, calls := buildServer(t, map[string]string{
		`/v2/project/fALzjamp/version|["fabric"]|["1.21.1"]`: chunkyFabric1211,
		`/v2/project/boom/version|["fabric"]|["1.21.1"]`:     "500",
	})
	s := testService(t, up.URL)
	ctx := context.Background()

	if err := s.ProjectInstallable(ctx, "modrinth", "fALzjamp", "FABRIC", "1.21.1"); err != nil {
		t.Fatal(err)
	}
	b, err := s.ProjectBuild(ctx, "modrinth", "fALzjamp", "", "FABRIC", "1.21.1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Requirement{{ProjectID: "P7dR8mSH"}}; !reflect.DeepEqual(b.Requires, want) {
		t.Fatalf("requires %+v, want %+v", b.Requires, want)
	}
	if *calls != 1 {
		t.Errorf("upstream calls = %d, want 1 — the gate and the dependency read share one answer", *calls)
	}

	// A failure is not an answer: asked again every time.
	for i := 0; i < 2; i++ {
		if err := s.ProjectInstallable(ctx, "modrinth", "boom", "FABRIC", "1.21.1"); err == nil {
			t.Fatal("want an upstream error")
		}
	}
	if _, err := s.ProjectBuild(ctx, "modrinth", "boom", "", "FABRIC", "1.21.1"); err == nil {
		t.Fatal("want an upstream error")
	}
	if *calls != 4 {
		t.Errorf("upstream calls = %d, want 4 (three failures, each re-asked)", *calls)
	}
}

// The shared answer is kept for a short while only: past buildsTTL the
// provider asks again.
func TestModrinthBuildsAnswerExpires(t *testing.T) {
	up, calls := buildServer(t, map[string]string{
		`/v2/project/fALzjamp/version|["fabric"]|["1.21.1"]`: chunkyFabric1211,
	})
	m := newModrinth(up.URL)
	now := time.Now()
	m.now = func() time.Time { return now }
	ctx := context.Background()

	if err := m.ProjectInstallable(ctx, "fALzjamp", "FABRIC", "1.21.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ProjectBuild(ctx, "fALzjamp", "", "FABRIC", "1.21.1"); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Fatalf("upstream calls = %d, want 1 within the window", *calls)
	}
	now = now.Add(buildsTTL + time.Second)
	if _, err := m.ProjectBuild(ctx, "fALzjamp", "", "FABRIC", "1.21.1"); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Errorf("upstream calls = %d, want 2 after the window", *calls)
	}
}
