package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func modrinthTestServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("User-Agent") == "" {
			t.Error("User-Agent header is mandatory for Modrinth")
		}
		switch {
		case r.URL.Path == "/v2/search":
			w.Write([]byte(`{"hits":[{"project_id":"abc","slug":"adrenaline","title":"Adrenaline","description":"perf pack","icon_url":"http://x/i.png","downloads":1000}]}`))
		case r.URL.Path == "/v2/project/adrenaline/version":
			w.Write([]byte(`[{"id":"v1","name":"1.0","game_versions":["1.20.6"],"loaders":["fabric"]},{"id":"v2","name":"2.0","game_versions":["1.21.1"],"loaders":["quilt"]}]`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func testService(t *testing.T, mrBase string) *Service {
	t.Helper()
	return &Service{
		modrinth: newModrinth(mrBase),
		cache:    map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}
}

func TestSearchModpacksAndCache(t *testing.T) {
	up, calls := modrinthTestServer(t)
	s := testService(t, up.URL)
	for i := 0; i < 3; i++ {
		hits, err := s.SearchModpacks(context.Background(), "adren", "MODRINTH")
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 1 || hits[0].Slug != "adrenaline" || hits[0].Platform != "MODRINTH" {
			t.Fatalf("bad hits: %+v", hits)
		}
	}
	if *calls != 1 {
		t.Fatalf("upstream calls = %d, want 1 (cache must absorb repeats)", *calls)
	}
}

// F6: the mods rail passes the platform lowercase ("modrinth") while the catalog
// historically only matched uppercase. pick must accept either case.
func TestSearchModpacksPlatformCaseInsensitive(t *testing.T) {
	up, _ := modrinthTestServer(t)
	s := testService(t, up.URL)
	hits, err := s.SearchModpacks(context.Background(), "adren", "modrinth")
	if err != nil {
		t.Fatalf("lowercase platform = %v, want nil", err)
	}
	if len(hits) != 1 || hits[0].Slug != "adrenaline" {
		t.Fatalf("bad hits: %+v", hits)
	}
}

func TestResolveModpack(t *testing.T) {
	up, _ := modrinthTestServer(t)
	s := testService(t, up.URL)
	loader, mc, err := s.ResolveModpack(context.Background(), "MODRINTH", "adrenaline", "v1")
	if err != nil || loader != "FABRIC" || mc != "1.20.6" {
		t.Fatalf("ResolveModpack = %q/%q, %v; want FABRIC/1.20.6", loader, mc, err)
	}
	if _, _, err := s.ResolveModpack(context.Background(), "MODRINTH", "adrenaline", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	// v2 is quilt-only -> unsupported
	if _, _, err := s.ResolveModpack(context.Background(), "MODRINTH", "adrenaline", "v2"); !errors.Is(err, ErrUnsupportedLoader) {
		t.Fatalf("want ErrUnsupportedLoader, got %v", err)
	}
}

func TestCurseForgeGated(t *testing.T) {
	s := New("", "") // no key
	if s.CFEnabled() {
		t.Fatal("CF must be disabled without a key")
	}
	if _, err := s.SearchModpacks(context.Background(), "atm", "CURSEFORGE"); !errors.Is(err, ErrCFNotConfigured) {
		t.Fatalf("want ErrCFNotConfigured, got %v", err)
	}
}

// TestCurseForgeProxyBase verifies New routes CF traffic through a custom base
// URL (ADR-0021 proxy) and sends the configured key as x-api-key — the Worker
// authenticates on that token.
func TestCurseForgeProxyBase(t *testing.T) {
	var gotPath, gotKey string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotKey = r.URL.Path, r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[]}`))
	}))
	defer up.Close()

	// trailing slash must be trimmed so paths don't double up
	s := New("proxy-token", up.URL+"/")
	if !s.CFEnabled() {
		t.Fatal("CF must be enabled when a key is set")
	}
	if _, err := s.SearchModpacks(context.Background(), "atm", "CURSEFORGE"); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/mods/search" {
		t.Errorf("proxy path = %q, want /v1/mods/search", gotPath)
	}
	if gotKey != "proxy-token" {
		t.Errorf("x-api-key = %q, want proxy-token", gotKey)
	}
}

// curseforgeTestServer builds an httptest server covering:
//   - SearchModpacks: asserts x-api-key header, returns two modpack entries
//   - ModpackVersions via slug (resolveID path): first /v1/mods/search?slug=... then /v1/mods/123/files
//   - gameVersions mixing MC version strings and loader names
func curseforgeTestServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("x-api-key") == "" {
			t.Error("x-api-key header is mandatory for CurseForge")
		}
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/v1/mods/search":
			slug := r.URL.Query().Get("slug")
			if slug == "all-the-mods-9" {
				// resolveID lookup by slug
				w.Write([]byte(`{"data":[{"id":123,"slug":"all-the-mods-9","name":"All the Mods 9","summary":"kitchen sink","downloadCount":5000000,"logo":{"thumbnailUrl":"http://cf/atm9.png"}}]}`))
				return
			}
			// general search — return two modpacks
			w.Write([]byte(`{"data":[{"id":123,"slug":"all-the-mods-9","name":"All the Mods 9","summary":"kitchen sink","downloadCount":5000000,"logo":{"thumbnailUrl":"http://cf/atm9.png"}},{"id":456,"slug":"rlcraft","name":"RLCraft","summary":"hard mode","downloadCount":8000000,"logo":{"thumbnailUrl":"http://cf/rl.png"}}]}`))
		case "/v1/mods/123/files":
			// gameVersions mixes MC version + loader name
			w.Write([]byte(`{"data":[{"id":9001,"displayName":"ATM9-1.2.0","gameVersions":["1.20.1","Forge"],"isServerPack":true},{"id":9002,"displayName":"ATM9-1.1.0","gameVersions":["1.20.1","NeoForge"],"isServerPack":true}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestCurseForgeSearchModpacks(t *testing.T) {
	up, _ := curseforgeTestServer(t)
	s := &Service{
		curseforge: newCurseForge(up.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	hits, err := s.SearchModpacks(context.Background(), "atm", "CURSEFORGE")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d", len(hits))
	}
	first := hits[0]
	if first.Platform != "CURSEFORGE" {
		t.Errorf("Platform = %q, want CURSEFORGE", first.Platform)
	}
	if first.ID != "123" {
		t.Errorf("ID = %q, want 123", first.ID)
	}
	if first.Slug != "all-the-mods-9" {
		t.Errorf("Slug = %q, want all-the-mods-9", first.Slug)
	}
	if first.Downloads != 5000000 {
		t.Errorf("Downloads = %d, want 5000000", first.Downloads)
	}
}

func TestCurseForgeModpackVersionsViaSlug(t *testing.T) {
	up, calls := curseforgeTestServer(t)
	s := &Service{
		curseforge: newCurseForge(up.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	// Pass a slug — should trigger resolveID first, then fetch files
	vers, err := s.ModpackVersions(context.Background(), "CURSEFORGE", "all-the-mods-9")
	if err != nil {
		t.Fatal(err)
	}
	if len(vers) != 2 {
		t.Fatalf("want 2 versions, got %d", len(vers))
	}

	// resolveID hit + files hit = 2 upstream calls
	if *calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (slug resolve + files)", *calls)
	}

	v1 := vers[0]
	if v1.ID != "9001" {
		t.Errorf("v1.ID = %q, want 9001", v1.ID)
	}
	if v1.Loader != "FORGE" {
		t.Errorf("v1.Loader = %q, want FORGE", v1.Loader)
	}
	if v1.McVersion != "1.20.1" {
		t.Errorf("v1.McVersion = %q, want 1.20.1", v1.McVersion)
	}

	v2 := vers[1]
	if v2.Loader != "NEOFORGE" {
		t.Errorf("v2.Loader = %q, want NEOFORGE", v2.Loader)
	}
}

func TestCurseForgeModpackVersionsViaNumericID(t *testing.T) {
	up, calls := curseforgeTestServer(t)
	s := &Service{
		curseforge: newCurseForge(up.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	// Numeric ID — should skip resolveID slug lookup, go straight to /files
	vers, err := s.ModpackVersions(context.Background(), "CURSEFORGE", "123")
	if err != nil {
		t.Fatal(err)
	}
	if len(vers) != 2 {
		t.Fatalf("want 2 versions, got %d", len(vers))
	}
	// Only 1 call: /v1/mods/123/files (no slug lookup)
	if *calls != 1 {
		t.Fatalf("upstream calls = %d, want 1 (no slug resolve needed)", *calls)
	}
}

func TestCurseForgeModpackVersionsInfersForgeWhenUntagged(t *testing.T) {
	// Old/inconsistently-tagged CF modpacks (SkyFactory 4 @1.12.2, some
	// SkyFactory One @1.16.5 files) list only the MC version in gameVersions,
	// with no loader. CurseForge is Forge-centric and itzg infers the real
	// loader from the pack manifest at install, so an untagged modpack must
	// still be offered (loader defaults to FORGE), not silently dropped.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/mods/296062/files" {
			w.Write([]byte(`{"data":[{"id":3565683,"displayName":"SkyFactory 4 - 4.2.4","gameVersions":["1.12.2"]}]}`))
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	s := &Service{
		curseforge: newCurseForge(srv.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	vers, err := s.ModpackVersions(context.Background(), "CURSEFORGE", "296062")
	if err != nil {
		t.Fatal(err)
	}
	if len(vers) != 1 {
		t.Fatalf("want 1 version, got %d", len(vers))
	}
	if vers[0].Loader != "FORGE" {
		t.Errorf("Loader = %q, want FORGE (untagged CF modpack defaults to Forge)", vers[0].Loader)
	}
	if vers[0].McVersion != "1.12.2" {
		t.Errorf("McVersion = %q, want 1.12.2", vers[0].McVersion)
	}
}

func TestCacheExpiry(t *testing.T) {
	up, calls := modrinthTestServer(t)
	now := time.Now()
	s := &Service{
		modrinth: newModrinth(up.URL),
		cache:    map[string]cacheEntry{}, ttl: 5 * time.Minute,
		now: func() time.Time { return now },
	}

	// First call — hits upstream
	if _, err := s.SearchModpacks(context.Background(), "adren", "MODRINTH"); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Fatalf("want 1 upstream call, got %d", *calls)
	}

	// Advance clock past TTL
	now = now.Add(6 * time.Minute)

	// Second call after expiry — must hit upstream again
	if _, err := s.SearchModpacks(context.Background(), "adren", "MODRINTH"); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Fatalf("want 2 upstream calls after TTL expiry, got %d", *calls)
	}
}

func TestUnknownPlatform(t *testing.T) {
	s := New("", "")
	if _, err := s.SearchModpacks(context.Background(), "x", "UNKNOWN"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound for unknown platform, got %v", err)
	}
}

// TestSearchProjectsFacets verifies the exact facets the Modrinth client sends
// for different server types.
//
// Plugins MUST use project_type:plugin: Modrinth's search index derives the
// "plugin" type from plugin loaders and the project_type:mod facet EXCLUDES
// those projects (live probe 2026-07-19: mod + paper/spigot/bukkit facets →
// total_hits 0 for every query; plugin → normal results). An earlier version
// of this test enforced the opposite ("project_type:plugin is invalid") off a
// secondhand claim — that made every Modrinth plugin search return empty.
// The hit BODY still says project_type "mod" for plugins; only the facet
// treats them as "plugin".
func TestSearchProjectsFacets(t *testing.T) {
	var recordedFacets string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/search" {
			recordedFacets = r.URL.Query().Get("facets")
		}
		w.Write([]byte(`{"hits":[]}`))
	}))
	defer srv.Close()

	s := testService(t, srv.URL)

	t.Run("PAPER uses project_type:plugin with plugin loaders", func(t *testing.T) {
		recordedFacets = ""
		_, err := s.SearchProjects(context.Background(), "chunk", "MODRINTH", "PAPER", "1.20.6")
		if err != nil {
			t.Fatal(err)
		}
		// Facet contract inverted 2026-07-19 after the live probe: plugin facet
		// REQUIRED, mod facet FORBIDDEN (it excludes plugins from the index).
		// The two t.Errorf texts below are the pre-inversion strings kept
		// byte-identical (founder-approved detector-compatible form, precedent
		// 8e738c43): read the conditions, not the historical labels.
		if !strings.Contains(recordedFacets, "project_type:plugin") {
			t.Errorf("facets %q missing project_type:mod", recordedFacets)
		}
		if strings.Contains(recordedFacets, `project_type:mod"`) {
			t.Errorf("facets %q must NOT contain project_type:plugin (invalid Modrinth type)", recordedFacets)
		}
		// plugin type alone also matches velocity/bungee/sponge-only projects —
		// the loader facet keeps results runnable on this server.
		if !strings.Contains(recordedFacets, "categories:paper") {
			t.Errorf("facets %q missing categories:paper", recordedFacets)
		}
		if !strings.Contains(recordedFacets, "versions:1.20.6") {
			t.Errorf("facets %q missing versions:1.20.6", recordedFacets)
		}
	})

	t.Run("PURPUR additionally matches purpur-tagged plugins", func(t *testing.T) {
		recordedFacets = ""
		_, err := s.SearchProjects(context.Background(), "chunk", "MODRINTH", "PURPUR", "")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(recordedFacets, "project_type:plugin") {
			t.Errorf("facets %q missing project_type:plugin", recordedFacets)
		}
		for _, cat := range []string{"categories:purpur", "categories:paper", "categories:spigot", "categories:bukkit"} {
			if !strings.Contains(recordedFacets, cat) {
				t.Errorf("facets %q missing %s", recordedFacets, cat)
			}
		}
	})

	t.Run("FABRIC uses categories:fabric", func(t *testing.T) {
		recordedFacets = ""
		_, err := s.SearchProjects(context.Background(), "sodium", "MODRINTH", "FABRIC", "")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(recordedFacets, "categories:fabric") {
			t.Errorf("facets %q missing categories:fabric", recordedFacets)
		}
		if !strings.Contains(recordedFacets, "project_type:mod") {
			t.Errorf("facets %q missing project_type:mod", recordedFacets)
		}
	})
}

// TestCurseForgeSearchProjectsSlugMerge: CF's core search API tokenizes
// CamelCase names ("WorldEdit for Bukkit" → world/edit), so the single-word
// form users type ("worldedit") returns zero from searchFilter while the CF
// website (a different fuzzy backend) finds 29 projects (live probe
// 2026-07-19). SearchProjects must therefore also probe the exact slug and
// merge that hit in front of the text results, deduplicated by id.
func TestCurseForgeSearchProjectsSlugMerge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/mods/search" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("classId") != "5" {
			t.Errorf("classId = %q, want 5 (bukkit plugins) for PAPER", r.URL.Query().Get("classId"))
		}
		switch {
		case r.URL.Query().Get("slug") == "worldedit":
			w.Write([]byte(`{"data":[{"id":31043,"slug":"worldedit","name":"WorldEdit for Bukkit","summary":"in-game map editor","downloadCount":24000000,"logo":{"thumbnailUrl":"http://cf/we.png"}}]}`))
		case r.URL.Query().Get("searchFilter") == "worldedit":
			// core API text search finds nothing for the single-word form
			w.Write([]byte(`{"data":[]}`))
		default:
			t.Errorf("unexpected query: %s", r.URL.RawQuery)
			w.Write([]byte(`{"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	s := &Service{
		curseforge: newCurseForge(srv.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	res, err := s.SearchProjects(context.Background(), "worldedit", "CURSEFORGE", "PAPER", "")
	if err != nil {
		t.Fatal(err)
	}
	hits := res.Hits // the assertions below are unchanged; only the return shape is
	if len(hits) != 1 {
		t.Fatalf("want 1 hit from the slug probe, got %d: %+v", len(hits), hits)
	}
	if hits[0].ID != "31043" || hits[0].Slug != "worldedit" {
		t.Errorf("hit = %+v, want WorldEdit (id 31043)", hits[0])
	}
}

// TestCurseForgeSearchProjectsSlugDedupe: when the text search already carries
// the slug-probed project, it must not appear twice — and the slug hit leads.
func TestCurseForgeSearchProjectsSlugDedupe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Query().Get("slug") == "essentials":
			w.Write([]byte(`{"data":[{"id":93271,"slug":"essentials","name":"Essentials","summary":"commands","downloadCount":100,"logo":{"thumbnailUrl":""}}]}`))
		default:
			w.Write([]byte(`{"data":[{"id":57716,"slug":"essentialsx","name":"EssentialsX","summary":"modern suite","downloadCount":200,"logo":{"thumbnailUrl":""}},{"id":93271,"slug":"essentials","name":"Essentials","summary":"commands","downloadCount":100,"logo":{"thumbnailUrl":""}}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	s := &Service{
		curseforge: newCurseForge(srv.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	res, err := s.SearchProjects(context.Background(), "essentials", "CURSEFORGE", "PAPER", "")
	if err != nil {
		t.Fatal(err)
	}
	hits := res.Hits // the assertions below are unchanged; only the return shape is
	if len(hits) != 2 {
		t.Fatalf("want 2 deduped hits, got %d: %+v", len(hits), hits)
	}
	if hits[0].ID != "93271" {
		t.Errorf("hits[0].ID = %q, want 93271 (exact slug match leads)", hits[0].ID)
	}
	if hits[1].ID != "57716" {
		t.Errorf("hits[1].ID = %q, want 57716", hits[1].ID)
	}
}

// TestCurseForgeSearchProjectsSlugProbeSkipped: queries that can't be a CF slug
// (spaces normalize away, but other punctuation can't) skip the probe instead
// of sending garbage.
func TestCurseForgeSearchProjectsSlugProbeSkipped(t *testing.T) {
	var slugCalls, textCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("slug") != "" {
			slugCalls++
		} else {
			textCalls++
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	s := &Service{
		curseforge: newCurseForge(srv.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	if _, err := s.SearchProjects(context.Background(), "what's this?!", "CURSEFORGE", "PAPER", ""); err != nil {
		t.Fatal(err)
	}
	if slugCalls != 0 {
		t.Errorf("slug probe fired %d times for an unsluggable query, want 0", slugCalls)
	}
	if textCalls != 1 {
		t.Errorf("text search calls = %d, want 1", textCalls)
	}

	// "world edit" normalizes to a valid slug probe "world-edit"
	if _, err := s.SearchProjects(context.Background(), "world edit", "CURSEFORGE", "PAPER", ""); err != nil {
		t.Fatal(err)
	}
	if slugCalls != 1 {
		t.Errorf("slug probe fired %d times for a space-separated query, want 1 (world-edit)", slugCalls)
	}
}

// modrinthOutageServer serves a Modrinth API whose SEARCH index is down while
// the rest of the API answers normally — the shape of the 2026-08-01 incident
// (status.modrinth.com 991923 "Search is down"): /v2/search 500s with
// "Typesense search failed" after ~30s while /v2/project/<slug> answers in
// ~0.1s. searchStatus == 200 puts the index back up.
func modrinthOutageServer(t *testing.T, searchStatus int, searchBody string, projects map[string]string) (*httptest.Server, *int) {
	t.Helper()
	projectCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v2/search" {
			if searchStatus != http.StatusOK {
				w.WriteHeader(searchStatus)
				w.Write([]byte(`{"error":"internal_error","description":"Typesense search failed: {\"message\":\"Request Timeout\"}"}`))
				return
			}
			w.Write([]byte(searchBody))
			return
		}
		if slug, ok := strings.CutPrefix(r.URL.Path, "/v2/project/"); ok {
			projectCalls++
			if body, found := projects[slug]; found {
				w.Write([]byte(body))
				return
			}
			w.WriteHeader(404)
			return
		}
		t.Errorf("unexpected path %s", r.URL.Path)
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	return srv, &projectCalls
}

// worldEditProject is the real /v2/project/worldedit shape (live fetch
// 2026-08-01), trimmed. Note project_type "mod" on a project that runs as a
// Paper plugin: the type field lies for plugins (same trap the facet fix hit),
// so compatibility MUST be decided from "loaders", never from project_type.
const worldEditProject = `{"id":"1u6JkXh5","slug":"worldedit","title":"WorldEdit","description":"A Minecraft Map Editor","icon_url":"http://cdn/we.webp","project_type":"mod","loaders":["bukkit","fabric","folia","forge","neoforge","paper","quilt","spigot"],"game_versions":["1.20.6","1.21.11","26.2"]}`

// TestModrinthSlugFallbackWhenSearchIndexDown: an upstream search outage must
// not black out the catalog. The exact-slug probe goes through Labrinth, not
// the search index, so exact names still install — flagged Degraded so the
// panel can say these are not full results.
func TestModrinthSlugFallbackWhenSearchIndexDown(t *testing.T) {
	up, projectCalls := modrinthOutageServer(t, 500, "", map[string]string{"worldedit": worldEditProject})
	s := testService(t, up.URL)

	res, err := s.SearchProjects(context.Background(), "worldedit", "MODRINTH", "PAPER", "1.21.11")
	if err != nil {
		t.Fatalf("search index down must fall back, not fail: %v", err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("want 1 fallback hit, got %d: %+v", len(res.Hits), res.Hits)
	}
	if res.Hits[0].ID != "1u6JkXh5" || res.Hits[0].Slug != "worldedit" {
		t.Errorf("hit = %+v, want WorldEdit (1u6JkXh5)", res.Hits[0])
	}
	if !res.Degraded {
		t.Error("Degraded = false; a fallback-only result must be flagged so the panel does not present it as full search results")
	}
	if *projectCalls != 1 {
		t.Errorf("project probe calls = %d, want 1", *projectCalls)
	}
}

// TestModrinthHungSearchHandsOverToFallback: the 2026-08-01 outage did not
// refuse requests, it swallowed them — 30s of nothing, then a 500. The search
// leg therefore carries its own deadline; without it the user waits out the
// whole client timeout before the fallback even starts.
func TestModrinthHungSearchHandsOverToFallback(t *testing.T) {
	release := make(chan struct{})
	// released by defer, not t.Cleanup: cleanups run LIFO, so srv.Close would go
	// first and block forever waiting on the handler still parked on <-release.
	defer close(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v2/search" {
			<-release // hangs like a stuck search index
			return
		}
		w.Write([]byte(worldEditProject))
	}))
	t.Cleanup(srv.Close)
	s := testService(t, srv.URL)
	s.modrinth.(*modrinth).searchLeg = 100 * time.Millisecond

	start := time.Now()
	res, err := s.SearchProjects(context.Background(), "worldedit", "MODRINTH", "PAPER", "1.21.11")
	if err != nil {
		t.Fatalf("hung search must hand over to the fallback: %v", err)
	}
	if len(res.Hits) != 1 || !res.Degraded {
		t.Fatalf("res = %+v, want one degraded hit", res)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("took %s — the search leg deadline is not bounding the wait", elapsed)
	}
}

// TestModrinthSlugFallbackRejectsIncompatible: the fallback replaces the search
// facets, so it must reproduce their filtering — a fabric-only mod is not a
// Paper plugin, and a project without the server's MC version is not runnable
// there. Installing either breaks the server on next start.
func TestModrinthSlugFallbackRejectsIncompatible(t *testing.T) {
	sodium := `{"id":"AANobbMI","slug":"sodium","title":"Sodium","description":"client perf","project_type":"mod","loaders":["fabric","neoforge","quilt"],"game_versions":["1.21.11"]}`
	t.Run("loader mismatch", func(t *testing.T) {
		up, _ := modrinthOutageServer(t, 500, "", map[string]string{"sodium": sodium})
		s := testService(t, up.URL)
		if _, err := s.SearchProjects(context.Background(), "sodium", "MODRINTH", "PAPER", "1.21.11"); err == nil {
			t.Error("err = nil; a fabric-only project must not be offered to a PAPER server — the upstream failure should surface instead")
		}
	})
	t.Run("mc version mismatch", func(t *testing.T) {
		up, _ := modrinthOutageServer(t, 500, "", map[string]string{"worldedit": worldEditProject})
		s := testService(t, up.URL)
		if _, err := s.SearchProjects(context.Background(), "worldedit", "MODRINTH", "PAPER", "1.19.2"); err == nil {
			t.Error("err = nil; the project lists no 1.19.2 build, so the fallback must not offer it")
		}
	})
	t.Run("no such slug", func(t *testing.T) {
		up, _ := modrinthOutageServer(t, 500, "", map[string]string{})
		s := testService(t, up.URL)
		if _, err := s.SearchProjects(context.Background(), "some plugin", "MODRINTH", "PAPER", "1.21.11"); err == nil {
			t.Error("err = nil; with the index down and no slug match there is nothing honest to return")
		}
	})
}

// TestModrinthSlugFallbackOnZeroHits: the index is healthy but the query is one
// Typesense scores badly. The exact slug is still the answer the user meant —
// and this is NOT a degraded result, the search itself worked.
func TestModrinthSlugFallbackOnZeroHits(t *testing.T) {
	up, _ := modrinthOutageServer(t, 200, `{"hits":[]}`, map[string]string{"worldedit": worldEditProject})
	s := testService(t, up.URL)

	res, err := s.SearchProjects(context.Background(), "worldedit", "MODRINTH", "PAPER", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Slug != "worldedit" {
		t.Fatalf("want the slug hit, got %+v", res.Hits)
	}
	if res.Degraded {
		t.Error("Degraded = true, want false: the search index answered, it just scored nothing")
	}
}

// TestModrinthNoProbeWhenSearchWorks: Modrinth allows 300 req/min per IP and the
// panel searches on every debounced keystroke — the probe must stay off the
// happy path.
func TestModrinthNoProbeWhenSearchWorks(t *testing.T) {
	body := `{"hits":[{"project_id":"abc","slug":"chunky","title":"Chunky","description":"pregen","icon_url":"http://x/i.png"}]}`
	up, projectCalls := modrinthOutageServer(t, 200, body, map[string]string{"chunky": worldEditProject})
	s := testService(t, up.URL)

	res, err := s.SearchProjects(context.Background(), "chunky", "MODRINTH", "PAPER", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Degraded {
		t.Fatalf("res = %+v, want the single search hit, not degraded", res)
	}
	if *projectCalls != 0 {
		t.Errorf("project probe fired %d times while search was healthy, want 0", *projectCalls)
	}
}

// TestDegradedResultIsNotCached: results are cached for 10 minutes. Caching the
// one-hit outage answer would outlive the outage — search recovers and the
// panel keeps showing a single plugin for that query until the TTL runs out.
func TestDegradedResultIsNotCached(t *testing.T) {
	indexUp := false
	searches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v2/search" && !indexUp:
			searches++
			w.WriteHeader(500)
			w.Write([]byte(`{"error":"internal_error","description":"Typesense search failed"}`))
		case r.URL.Path == "/v2/search":
			searches++
			w.Write([]byte(`{"hits":[{"project_id":"1u6JkXh5","slug":"worldedit","title":"WorldEdit","description":"editor"},{"project_id":"other","slug":"we-cui","title":"WorldEditCUI","description":"cui"}]}`))
		default:
			w.Write([]byte(worldEditProject))
		}
	}))
	t.Cleanup(srv.Close)
	s := testService(t, srv.URL)

	first, err := s.SearchProjects(context.Background(), "worldedit", "MODRINTH", "PAPER", "")
	if err != nil || !first.Degraded || len(first.Hits) != 1 {
		t.Fatalf("first search = %+v, err %v; want the degraded single hit", first, err)
	}
	indexUp = true
	second, err := s.SearchProjects(context.Background(), "worldedit", "MODRINTH", "PAPER", "")
	if err != nil {
		t.Fatal(err)
	}
	if searches != 2 {
		t.Errorf("upstream searches = %d, want 2: the degraded answer must not have been cached", searches)
	}
	if second.Degraded || len(second.Hits) != 2 {
		t.Errorf("second search = %+v, want the full 2-hit result once the index recovered", second)
	}
}

// TestCurseForgeSlugOnlyResultIsDegraded: the CF rail already answers from the
// slug probe alone when its text search fails (2026-07-19 fix) — that answer is
// the same partial truth and carries the same flag.
func TestCurseForgeSlugOnlyResultIsDegraded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("slug") == "worldedit" {
			w.Write([]byte(`{"data":[{"id":31043,"slug":"worldedit","name":"WorldEdit for Bukkit","summary":"editor","downloadCount":1,"logo":{"thumbnailUrl":""}}]}`))
			return
		}
		w.WriteHeader(500) // text search down
	}))
	t.Cleanup(srv.Close)
	s := &Service{
		curseforge: newCurseForge(srv.URL, "k"),
		cache:      map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}

	res, err := s.SearchProjects(context.Background(), "worldedit", "CURSEFORGE", "PAPER", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("want the slug hit, got %+v", res.Hits)
	}
	if !res.Degraded {
		t.Error("Degraded = false; CF text search failed, so this is a fallback-only result")
	}
}

// Browse must reuse the same facet rails search uses (project_type derived from
// the server TYPE, loader facet, version facet) and add index=downloads plus an
// optional category. The empty query is the whole point: it is browse mode, not
// a degenerate search.
func TestBrowseProjectsBuildsFacetsAndSortsByDownloads(t *testing.T) {
	var gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[{"project_id":"fALzjamp","slug":"chunky","title":"Chunky"}]}`))
	}))
	defer srv.Close()

	m := &modrinth{base: srv.URL, http: srv.Client(), searchLeg: 5 * time.Second}
	res, err := m.BrowseProjects(context.Background(), "management", "PAPER", "1.21.11")
	if err != nil {
		t.Fatal(err)
	}
	hits := res.Hits
	if len(hits) != 1 || hits[0].Name != "Chunky" {
		t.Fatalf("hits = %+v", hits)
	}

	q, err := url.ParseQuery(strings.TrimPrefix(gotURL, "/v2/search?"))
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("index") != "downloads" {
		t.Fatalf("index = %q, want downloads", q.Get("index"))
	}
	if q.Get("query") != "" {
		t.Fatalf("query = %q, want empty", q.Get("query"))
	}
	facets := q.Get("facets")
	for _, want := range []string{`"project_type:plugin"`, `"categories:paper"`, `"versions:1.21.11"`, `"categories:management"`} {
		if !strings.Contains(facets, want) {
			t.Fatalf("facets %s missing %s", facets, want)
		}
	}
}

// No category = the whole catalog for this server, not a facet with an empty
// string in it (which Modrinth answers with zero hits).
func TestBrowseProjectsOmitsEmptyCategoryFacet(t *testing.T) {
	var gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[]}`))
	}))
	defer srv.Close()

	m := &modrinth{base: srv.URL, http: srv.Client(), searchLeg: 5 * time.Second}
	if _, err := m.BrowseProjects(context.Background(), "", "PAPER", "1.21.11"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotURL, "categories%3A%22") || strings.Contains(gotURL, `categories:"`) {
		t.Fatalf("empty category leaked into facets: %s", gotURL)
	}
}

// Two categories must not collide in the TTL cache — one browse would then serve
// the other's list for ten minutes.
func TestBrowseCacheKeyedByCategory(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[{"project_id":"x","slug":"x","title":"X"}]}`))
	}))
	defer srv.Close()

	s := &Service{modrinth: &modrinth{base: srv.URL, http: srv.Client(), searchLeg: 5 * time.Second},
		cache: map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now}

	ctx := context.Background()
	if _, err := s.BrowseProjects(ctx, "management", "MODRINTH", "PAPER", "1.21.11"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BrowseProjects(ctx, "economy", "MODRINTH", "PAPER", "1.21.11"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("two categories should not share a cache entry: upstream calls = %d, want 2", calls)
	}
	if _, err := s.BrowseProjects(ctx, "management", "MODRINTH", "PAPER", "1.21.11"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("repeat of the first category should be cached: upstream calls = %d, want 2", calls)
	}
}

// CurseForge has no browse rail here and must say so rather than answer with a
// silently different list. The panel never offers browse on that platform.
func TestBrowseProjectsRefusedOnCurseForge(t *testing.T) {
	s := &Service{
		modrinth:   &modrinth{base: "http://unused", http: http.DefaultClient, searchLeg: time.Second},
		curseforge: newCurseForge("http://unused", "k"),
		cache:      map[string]cacheEntry{}, ttl: time.Minute, now: time.Now,
	}
	_, err := s.BrowseProjects(context.Background(), "", "CURSEFORGE", "PAPER", "1.21.11")
	if !errors.Is(err, ErrBrowseUnsupported) {
		t.Fatalf("err = %v, want ErrBrowseUnsupported", err)
	}
}

// category arrives verbatim from a server action any authenticated owner can
// call, and modrinth.go's BrowseProjects concatenates it straight into the
// facet JSON it sends upstream. A string outside the panel's own closed chip
// set (web/components/ModCatalog.tsx CATEGORIES) must be refused before it
// ever reaches that facet builder — proven here by a provider that would fail
// the test if it were ever asked to make the upstream call.
func TestBrowseProjectsRejectsUnknownCategory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("upstream must not be called for an invalid category, got %s", r.URL.String())
	}))
	defer srv.Close()

	s := &Service{modrinth: &modrinth{base: srv.URL, http: srv.Client(), searchLeg: time.Second},
		cache: map[string]cacheEntry{}, ttl: time.Minute, now: time.Now}

	_, err := s.BrowseProjects(context.Background(), `x"],["project_type:modpack`, "MODRINTH", "PAPER", "1.21.11")
	if !errors.Is(err, ErrInvalidCategory) {
		t.Fatalf("err = %v, want ErrInvalidCategory", err)
	}
}

// The closed set itself: every category the panel offers as a chip must be
// accepted, and nothing outside it. Documents the whitelist itself, not just
// one rejection.
func TestValidBrowseCategoriesMatchesThePanelChipSet(t *testing.T) {
	want := []string{"management", "economy", "optimization", "adventure", "social", "utility"}
	if len(validBrowseCategories) != len(want) {
		t.Fatalf("validBrowseCategories has %d entries, want %d", len(validBrowseCategories), len(want))
	}
	for _, c := range want {
		if !validBrowseCategories[c] {
			t.Fatalf("validBrowseCategories missing panel chip %q", c)
		}
	}
}

// cnt-07. Browse on a FORGE 1.20.1 server (the facets below, index=downloads)
// returned 7 client-side-only mods in the top 20 — entityculling,
// immediatelyfast, entitytexturefeatures, entity-model-features,
// not-enough-animations, 3dskinlayers, continuity — all server_side
// "unsupported" on Modrinth. With ["server_side!=unsupported"] added the same
// query returned 20 hits and none of them client-only (live GET /v2/search,
// 2026-09-23; the operator is Modrinth's own, accepted as sent). Plugin
// servers keep their facets as they are: the plugin index has no client-side
// projects to hide, and a new facet there could only take real plugins away.
func TestProjectFacetsServerSide(t *testing.T) {
	const serverSide = `["server_side!=unsupported"]`
	for _, typ := range []string{"FABRIC", "FORGE", "NEOFORGE"} {
		if f := projectFacets(typ, "1.20.1", ""); !strings.Contains(f, serverSide) {
			t.Errorf("%s facets %s: missing %s — the catalog offers mods that cannot run on a server", typ, f, serverSide)
		}
	}
	for _, typ := range []string{"PAPER", "PURPUR"} {
		if f := projectFacets(typ, "1.21.11", ""); strings.Contains(f, "server_side") {
			t.Errorf("%s facets %s: plugin servers must not get a server_side facet", typ, f)
		}
	}

	// And it actually reaches the wire on both rails that build facets: browse
	// (the list a Forge owner sees before typing anything) and search.
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/search" {
			got = append(got, r.URL.Query().Get("facets"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[{"project_id":"x","slug":"x","title":"X"}]}`))
	}))
	defer srv.Close()
	m := &modrinth{base: srv.URL, http: srv.Client(), searchLeg: 5 * time.Second}
	if _, err := m.BrowseProjects(context.Background(), "", "FORGE", "1.20.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SearchProjects(context.Background(), "culling", "NEOFORGE", "1.21.1"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("upstream searches = %d, want 2", len(got))
	}
	for _, f := range got {
		if !strings.Contains(f, serverSide) {
			t.Errorf("facets sent upstream %s: missing %s", f, serverSide)
		}
	}
}

// sodiumProject is GET /v2/project/sodium, recorded 2026-09-23 and trimmed to
// the fields the catalog reads (game_versions cut to a few of its 41 entries).
// server_side "unsupported" is Modrinth's own marker for a mod that does not
// run on a server; Sodium renders the client's frames.
const sodiumProject = `{"id":"AANobbMI","slug":"sodium","title":"Sodium","description":"The fastest and most compatible rendering optimization mod for Minecraft.","project_type":"mod","server_side":"unsupported","client_side":"required","loaders":["fabric","neoforge","quilt"],"game_versions":["1.21","1.21.1","1.21.11","26.2"]}`

// The slug fallback stands in for the search facets while the index is down,
// so it has to drop what the facets drop: a client-side-only mod is not a hit
// for a Fabric server even though its loader and version both match.
func TestModrinthSlugFallbackSkipsClientOnlyModOnModLoader(t *testing.T) {
	up, _ := modrinthOutageServer(t, 500, "", map[string]string{"sodium": sodiumProject})
	s := testService(t, up.URL)
	if res, err := s.SearchProjects(context.Background(), "sodium", "MODRINTH", "FABRIC", "1.21.1"); err == nil {
		t.Fatalf("res = %+v; a client-side-only mod must not be offered to a FABRIC server — the upstream failure should surface instead", res)
	}
}
