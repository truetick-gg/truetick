package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// compatServer serves /v2/project/<ref>/version filtered the way Modrinth does:
// it echoes back only files matching the loaders + game_versions query. The
// fixtures mirror a live probe on 2026-08-04:
//
//	spark           loaders=[paper spigot bukkit] mc=1.21.11 -> 0 files
//	spark           loaders=[fabric]              mc=1.21.11 -> 2 files
//	multiverse-core loaders=[paper spigot bukkit] mc=1.21.11 -> 45 files
//
// version_type is present on every real Modrinth version object. The slatesmp
// incident (2026-08-23) was four projects — Emotecraft, Geyser, Typewriter,
// ClearLag++ — whose only 1.21.11 paper builds are beta, which itzg refuses
// with "matched versionType=release", killing the container before Java.
// emotecraft below is that shape. spark/fabric deliberately keeps the field
// ABSENT: see TestModrinthProjectInstallableAllowsWhenVersionTypeIsAbsent.
func compatServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		loaders := r.URL.Query().Get("loaders")
		switch r.URL.Path {
		case "/v2/project/spark/version":
			// spark publishes mod loaders only — no paper/spigot/bukkit build.
			if loaders == `["fabric"]` {
				w.Write([]byte(`[{"id":"f1","name":"1.10","game_versions":["1.21.11"],"loaders":["fabric"]}]`))
				return
			}
			w.Write([]byte(`[]`))
		case "/v2/project/multiverse-core/version":
			w.Write([]byte(`[{"id":"p1","name":"5.7.3","game_versions":["1.21.11"],"loaders":["paper"],"version_type":"release"}]`))
		case "/v2/project/emotecraft/version":
			// Every matching build is a pre-release — the slatesmp shape.
			w.Write([]byte(`[{"id":"b1","name":"3.2.0-b.163","game_versions":["1.21.11"],"loaders":["paper"],"version_type":"beta"},` +
				`{"id":"a1","name":"3.2.0-a.133","game_versions":["1.21.11"],"loaders":["paper"],"version_type":"alpha"}]`))
		case "/v2/project/mixed/version":
			// One stable build among pre-releases is enough for itzg.
			w.Write([]byte(`[{"id":"b2","name":"2.1-beta","game_versions":["1.21.11"],"loaders":["paper"],"version_type":"beta"},` +
				`{"id":"r2","name":"2.0","game_versions":["1.21.11"],"loaders":["paper"],"version_type":"release"}]`))
		case "/v2/project/boom/version":
			w.WriteHeader(500)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestModrinthProjectInstallable(t *testing.T) {
	up, _ := compatServer(t)
	m := newModrinth(up.URL)
	ctx := context.Background()

	// The incident: spark on a Paper server has no file for 1.21.11.
	if err := m.ProjectInstallable(ctx, "spark", "PAPER", "1.21.11"); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("spark/PAPER: want ErrIncompatible, got %v", err)
	}
	// The regression guard: the same project IS installable on FABRIC, where a
	// live prod server (ashsmp) runs it. The gate must not break that.
	if err := m.ProjectInstallable(ctx, "spark", "FABRIC", "1.21.11"); err != nil {
		t.Fatalf("spark/FABRIC: want installable, got %v", err)
	}
	if err := m.ProjectInstallable(ctx, "multiverse-core", "PAPER", "1.21.11"); err != nil {
		t.Fatalf("multiverse-core/PAPER: want installable, got %v", err)
	}
	// An unknown project is not installable either, but it is a distinct error.
	if err := m.ProjectInstallable(ctx, "nope", "PAPER", "1.21.11"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project: want ErrNotFound, got %v", err)
	}
	// Upstream failure must NOT be reported as "incompatible": fail-closed means
	// refusing with an honest "could not verify", never a fabricated verdict.
	err := m.ProjectInstallable(ctx, "boom", "PAPER", "1.21.11")
	if err == nil || errors.Is(err, ErrIncompatible) || errors.Is(err, ErrNotFound) {
		t.Fatalf("upstream 500: want a transport error, got %v", err)
	}
}

// The slatesmp incident (2026-08-23). Emotecraft HAS paper builds for 1.21.11 —
// fifteen of them — so the "does any file exist" check passed it, and the gate
// that exists to stop exactly this ("installing it would stop this server from
// starting") waved four such projects through. itzg then aborted init with
// "No candidate versions of 'Emotecraft' [...] matched versionType=release",
// exit 2, before Java. A pre-release-only project is a DISTINCT verdict from
// "no build at all": the sentence the customer needs is different, and so is
// the fix (pin a version vs. change MC version).
func TestModrinthProjectInstallableRefusesPrereleaseOnly(t *testing.T) {
	up, _ := compatServer(t)
	m := newModrinth(up.URL)

	err := m.ProjectInstallable(context.Background(), "emotecraft", "PAPER", "1.21.11")
	if !errors.Is(err, ErrPrereleaseOnly) {
		t.Fatalf("emotecraft/PAPER: want ErrPrereleaseOnly, got %v", err)
	}
	// It must NOT collapse into ErrIncompatible: "has no build for PAPER
	// 1.21.11" is a false sentence about a project with fifteen of them.
	if errors.Is(err, ErrIncompatible) {
		t.Errorf("pre-release-only must not be reported as incompatible: %v", err)
	}
}

// One stable build among pre-releases is what itzg resolves, so the gate must
// not refuse it. Without this, the check would reject half the catalog.
func TestModrinthProjectInstallableAllowsWhenOneStableBuildExists(t *testing.T) {
	up, _ := compatServer(t)
	if err := newModrinth(up.URL).ProjectInstallable(context.Background(), "mixed", "PAPER", "1.21.11"); err != nil {
		t.Fatalf("mixed/PAPER: want installable, got %v", err)
	}
}

// Fail-OPEN on an unreadable field, deliberately. If Modrinth renames or drops
// version_type, treating "" as "not release" would refuse every add on the
// platform at once. The blast radii are not symmetric: a wrong refusal breaks
// every customer's Plugins tab, while a wrong pass costs one server a failed
// start that internal/diag already explains by name. Transport failures stay
// fail-closed — that is a different question, and TestModrinthProjectInstallable
// covers it.
func TestModrinthProjectInstallableAllowsWhenVersionTypeIsAbsent(t *testing.T) {
	up, _ := compatServer(t)
	if err := newModrinth(up.URL).ProjectInstallable(context.Background(), "spark", "FABRIC", "1.21.11"); err != nil {
		t.Fatalf("spark/FABRIC (no version_type in payload): want installable, got %v", err)
	}
}

func TestModrinthProjectInstallableSendsLoaderAndVersionFilters(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Write([]byte(`[{"id":"v","name":"n","game_versions":["1.21.11"],"loaders":["paper"]}]`))
	}))
	t.Cleanup(srv.Close)

	if err := newModrinth(srv.URL).ProjectInstallable(context.Background(), "x", "PAPER", "1.21.11"); err != nil {
		t.Fatal(err)
	}
	// The oracle must be the FILE level. Asking without these filters would ask
	// the project-level union instead, which passes a project whose paper build
	// exists only for another MC version.
	if got.Get("loaders") != `["paper","spigot","bukkit"]` {
		t.Errorf("loaders = %q", got.Get("loaders"))
	}
	if got.Get("game_versions") != `["1.21.11"]` {
		t.Errorf("game_versions = %q", got.Get("game_versions"))
	}
}

func TestCheckable(t *testing.T) {
	cases := []struct {
		typ, mc string
		want    bool
	}{
		{"PAPER", "1.21.11", true},
		{"FABRIC", "1.21.11", true},
		{"PAPER", "", false},       // target version unknown
		{"PAPER", "LATEST", false}, // ditto
		// Both sentinels reach servers.version in any case: internal/api's
		// validMCVersion names LATEST and SNAPSHOT as accepted values and its
		// charset check is case-blind. LATEST is additionally matched with
		// strings.EqualFold in internal/provision (javaTagForVersion,
		// isConcreteRelease); SNAPSHOT is not compared there at all — the version
		// is handed to itzg verbatim. Either way a server created through the
		// public API with "latest" or "SNAPSHOT" used to read as checkable here,
		// so the gate queried the upstream with a sentinel where a Minecraft
		// version belongs, got zero files back, and refused EVERY mod add on that
		// server forever — with a reason that was not true.
		{"PAPER", "latest", false},
		{"PAPER", "SNAPSHOT", false},
		{"PAPER", "snapshot", false},
		{"PUMPKIN", "1.21.11", false}, // no loader model for this core (2 live in prod)
		{"VELOCITY", "1.21.11", false},
	}
	for _, c := range cases {
		if got := Checkable(c.typ, c.mc); got != c.want {
			t.Errorf("Checkable(%q,%q) = %v, want %v", c.typ, c.mc, got, c.want)
		}
	}
}

// cfCompatServer mirrors /v1/mods/<id> (project, carries classId) and
// /v1/mods/<id>/files. Fixtures are the REAL shapes from live probes against
// the CF API (via our Worker proxy), 2026-08-04 — not an invented shape. The
// two classes tag things differently:
//
//   - classId=5 (bukkit plugins): gameVersions carries ONLY MC version strings.
//     The loader ("Bukkit") lives in displayName, never in gameVersions.
//     worldedit (id 31043, classId 5, project name "WorldEdit for Bukkit")
//     file "WorldEdit 7.4.4 (Bukkit for 1.21.4-26.2)" ->
//     ["1.21.8","1.21.4","1.21.5","1.21.7","1.21.6","1.21.9","1.21.10","1.21.11",
//     "26.1.1","26.1","26.1.2","26.2"]. placeholderapi (id 1609296, classId 5)
//     "PlaceholderAPI-2.12.3.jar" -> ["1.21.1"] only.
//   - classId=6 (mods): gameVersions DOES carry a loader tag, plus "Client"/
//     "Server" environment tags that are neither a version nor a loader.
//     jei (real id 238222, classId 6, project name "Just Enough Items (JEI)")
//     "15.48.0.179 for Forge 1.20.1" -> ["Client","1.20.1","Forge","Server"];
//     the sibling "15.48.0.179 for Fabric 1.20.1" ->
//     ["Client","Fabric","1.20.1","Server"]. Fixture ids 333/444 below stand
//     in for two jei-shaped projects (one per loader) rather than the real id.
func cfCompatServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/mods/31043": // worldedit: classId 5 (bukkit plugin)
			w.Write([]byte(`{"data":{"id":31043,"name":"WorldEdit for Bukkit","classId":5}}`))
		case "/v1/mods/31043/files": // worldedit: plugin file matching 1.21.11
			w.Write([]byte(`{"data":[{"id":1,"displayName":"WorldEdit 7.4.4 (Bukkit for 1.21.4-26.2)","gameVersions":["1.21.8","1.21.4","1.21.5","1.21.7","1.21.6","1.21.9","1.21.10","1.21.11","26.1.1","26.1","26.1.2","26.2"]}]}`))
		case "/v1/mods/1609296": // placeholderapi: classId 5 (bukkit plugin)
			w.Write([]byte(`{"data":{"id":1609296,"name":"PlaceholderAPI","classId":5}}`))
		case "/v1/mods/1609296/files": // placeholderapi: plugin file, only 1.21.1
			w.Write([]byte(`{"data":[{"id":2,"displayName":"PlaceholderAPI-2.12.3.jar","gameVersions":["1.21.1"]}]}`))
		case "/v1/mods/333": // jei-shaped mod: classId 6
			w.Write([]byte(`{"data":{"id":333,"name":"Just Enough Items (JEI)","classId":6}}`))
		case "/v1/mods/333/files": // jei-shaped mod file, Forge-tagged only, 1.20.1
			w.Write([]byte(`{"data":[{"id":3,"displayName":"jei-15.48.0.179 for Forge 1.20.1","gameVersions":["Client","1.20.1","Forge","Server"]}]}`))
		case "/v1/mods/444": // jei-shaped mod: classId 6
			w.Write([]byte(`{"data":{"id":444,"name":"Just Enough Items (JEI)","classId":6}}`))
		case "/v1/mods/444/files": // jei-shaped mod file, Fabric-tagged only, 1.20.1
			w.Write([]byte(`{"data":[{"id":4,"displayName":"jei-15.48.0.179 for Fabric 1.20.1","gameVersions":["Client","Fabric","1.20.1","Server"]}]}`))
		case "/v1/mods/555": // upstream failure at the class-lookup step
			w.WriteHeader(500)
		case "/v1/mods/555/files": // upstream failure if ever reached
			w.WriteHeader(500)
		case "/v1/mods/777": // 200 with no classId: an empty envelope, not an answer
			w.Write([]byte(`{"data":{}}`))
		case "/v1/mods/777/files": // would satisfy the files predicate if ever reached
			w.Write([]byte(`{"data":[{"id":7,"displayName":"whatever.jar","gameVersions":["1.21.11"]}]}`))
		case "/v1/mods/888": // a MODPACK (classId 4471) — neither a plugin nor a mod
			w.Write([]byte(`{"data":{"id":888,"name":"All the Mods 9","classId":4471}}`))
		case "/v1/mods/888/files": // would satisfy the files predicate if ever reached
			w.Write([]byte(`{"data":[{"id":8,"displayName":"ATM9.zip","gameVersions":["1.21.11","Forge"]}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCurseForgeProjectInstallable(t *testing.T) {
	c := newCurseForge(cfCompatServer(t).URL, "k")
	ctx := context.Background()

	// Plugin rail (PAPER/PURPUR), correct class (5): no loader tag exists on CF
	// plugin files at all, so an MC-version match is sufficient. This is the
	// defect the symmetric predicate had: worldedit genuinely has a 1.21.11
	// file and was being refused because "1.21.11" never equals a loader name.
	if err := c.ProjectInstallable(ctx, "31043", "PAPER", "1.21.11"); err != nil {
		t.Fatalf("worldedit/PAPER: want installable, got %v", err)
	}
	// This is the firsmp class: the project exists, class is right, but there
	// is simply no file for the server's MC version (placeholderapi only ships
	// 1.21.1).
	if err := c.ProjectInstallable(ctx, "1609296", "PAPER", "1.21.11"); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("placeholderapi/PAPER: want ErrIncompatible, got %v", err)
	}
	// The Critical this round fixes: a classId=6 mod (JEI, Forge-tagged) whose
	// file happens to carry "1.20.1" in gameVersions must NOT install on PAPER
	// just because the MC-version-only plugin-rail check finds a string match.
	// PAPER requires classId 5; this project is classId 6. Before the class
	// check existed, this returned nil (installable) — a Forge-only mod
	// reported installable on a Paper server.
	//
	// It is ErrWrongProjectKind, NOT ErrIncompatible: "no build for PAPER
	// 1.21.11" would be a false sentence about a project that may well have a
	// build for that version — it is simply a mod, and this server takes
	// plugins. Two different refusals deserve two different reasons.
	if err := c.ProjectInstallable(ctx, "333", "PAPER", "1.20.1"); !errors.Is(err, ErrWrongProjectKind) {
		t.Fatalf("jei-forge/PAPER (wrong class): want ErrWrongProjectKind, got %v", err)
	}
	// Symmetric case: a genuine plugin (classId 5) must not install on a mod
	// rail either, regardless of MC version.
	if err := c.ProjectInstallable(ctx, "31043", "FABRIC", "1.21.11"); !errors.Is(err, ErrWrongProjectKind) {
		t.Fatalf("worldedit/FABRIC (wrong class): want ErrWrongProjectKind, got %v", err)
	}
	// A modpack id (classId 4471) is the third kind, and neither rail takes it.
	if err := c.ProjectInstallable(ctx, "888", "FORGE", "1.21.11"); !errors.Is(err, ErrWrongProjectKind) {
		t.Fatalf("modpack id/FORGE: want ErrWrongProjectKind, got %v", err)
	}
	// A wrong-kind verdict must NOT be reported as "incompatible" — the two are
	// mapped to different sentences at the API edge, and collapsing them would
	// bring the false one back.
	if err := c.ProjectInstallable(ctx, "888", "PAPER", "1.21.11"); errors.Is(err, ErrIncompatible) {
		t.Fatalf("modpack id/PAPER: wrong-kind must not read as ErrIncompatible, got %v", err)
	}
	// Mod rail (FORGE/NEOFORGE/FABRIC), correct class (6): unlike the plugin
	// rail, a loader tag IS present and must match — the MC version alone is
	// not sufficient here, or a Forge file would satisfy a Fabric server.
	if err := c.ProjectInstallable(ctx, "333", "FABRIC", "1.20.1"); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("jei-forge/FABRIC: want ErrIncompatible (mc matches, loader doesn't), got %v", err)
	}
	if err := c.ProjectInstallable(ctx, "444", "FABRIC", "1.20.1"); err != nil {
		t.Fatalf("jei-fabric/FABRIC: want installable, got %v", err)
	}
	// Upstream failure at the class-lookup step (which now runs before the
	// files request) must NOT be reported as "incompatible" or "not found":
	// fail-closed means an honest "could not verify", never a fabricated
	// verdict. Mirrors the Modrinth "boom" case above.
	err := c.ProjectInstallable(ctx, "555", "PAPER", "1.21.11")
	if err == nil || errors.Is(err, ErrIncompatible) || errors.Is(err, ErrNotFound) {
		t.Fatalf("upstream 500 on class lookup: want a transport error, got %v", err)
	}
}

// A 200 whose body carries no classId is a NON-ANSWER: an empty envelope, an
// error page from the Worker proxy, a CF shape change. Decoding it yields the
// zero int, which equals neither 5 nor 6 — so before this fix it walked into
// the class-mismatch branch and became a VERDICT. Worse, Service.ProjectInstallable
// caches verdicts for 10 minutes: the customer was told a plugin has no build
// for their server when we never evaluated it, and a retry inside the TTL
// repeated it without touching the network. Fail-closed means an upstream that
// cannot answer must refuse, never render a verdict.
func TestCurseForgeMissingClassIDIsNotAVerdict(t *testing.T) {
	c := newCurseForge(cfCompatServer(t).URL, "k")
	err := c.ProjectInstallable(context.Background(), "777", "PAPER", "1.21.11")
	if err == nil {
		t.Fatal("empty classId envelope: want an error, got nil (installable)")
	}
	for _, verdict := range []struct {
		name string
		err  error
	}{{"ErrIncompatible", ErrIncompatible}, {"ErrNotFound", ErrNotFound}, {"ErrWrongProjectKind", ErrWrongProjectKind}} {
		if errors.Is(err, verdict.err) {
			t.Fatalf("empty classId envelope: got %s (%v), want a transport-class error — a non-answer is not a verdict", verdict.name, err)
		}
	}
}

// A CurseForge SLUG on the mod/plugin rail was refused with "not found on
// curseforge", which is false: resolveID only ever searched the MODPACK class,
// so the lookup never went where a mod or plugin lives. (The branch also
// measured that CF slug search is unreliable there at all: luckperms is not
// found by slug under classId=5.) The honest refusal names what we actually
// require — the numeric project id.
func TestCurseForgeSlugRefAsksForNumericID(t *testing.T) {
	c := newCurseForge(cfCompatServer(t).URL, "k")
	err := c.ProjectInstallable(context.Background(), "luckperms", "PAPER", "1.21.11")
	if !errors.Is(err, ErrCFNumericIDRequired) {
		t.Fatalf("slug ref: want ErrCFNumericIDRequired, got %v", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatal("slug ref must not claim the project was not found — we never looked in its class")
	}
}

// cfLoaderNames and loadersFor are two tables that must stay in step. A server
// type modelled by loadersFor but absent from cfLoaderNames gets `want == nil`
// on the CF mod rail, where no gameVersions tag can ever match — every CF mod
// add for that type would be refused with "no build for X", a false reason.
// Adding a type to one table and not the other is a silent, total refusal.
func TestCFLoaderNamesCoversEveryModelledModRailType(t *testing.T) {
	// Every TYPE the API accepts today (internal/api/service.go validServerTypes
	// plus the allowlist-gated PUMPKIN), so a new type shows up here as a fail
	// rather than as a silent gap.
	for _, typ := range []string{"PAPER", "PURPUR", "VANILLA", "FORGE", "NEOFORGE", "FABRIC", "VELOCITY", "PUMPKIN"} {
		if loadersFor(typ) == nil {
			continue // the gate has no model for this type at all — Checkable is false
		}
		if InstallKind(typ) == "plugin" {
			continue // plugin rail: CF plugin files carry no loader tag to match (see ProjectInstallable)
		}
		if cfLoaderNames(typ) == nil {
			t.Errorf("%s is modelled by loadersFor and is not on the plugin rail, but cfLoaderNames has no entry — every CurseForge mod add for it would be refused", typ)
		}
	}
}

// cfVersionFilterServer mirrors /v1/mods/<id>/files but only returns a file
// for the target MC version when the request actually carries the
// gameVersion filter (ADR-0062 §2). When the filter is absent, it simulates
// the un-filtered page being full of files for an unrelated MC version —
// the exact false negative the finding described: a project with many builds
// since the customer's MC version gets buried past the pageSize=50 cap and
// reads as incompatible even though a compatible file exists upstream.
func cfVersionFilterServer(t *testing.T, id, mcVersion string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/mods/" + id:
			// Test targets PAPER: the class check runs before the files request,
			// so this project must answer classId 5 or the call never reaches
			// the gameVersion-filter behaviour this test exists to check.
			w.Write([]byte(`{"data":{"id":` + id + `,"classId":5}}`))
		case "/v1/mods/" + id + "/files":
			if r.URL.Query().Get("gameVersion") == mcVersion {
				w.Write([]byte(`{"data":[{"id":4,"displayName":"new.jar","gameVersions":["` + mcVersion + `"]}]}`))
				return
			}
			// No server-side version filter applied in the request: the page is
			// "full" of files for a different MC version, burying the real match.
			w.Write([]byte(`{"data":[{"id":9,"displayName":"other.jar","gameVersions":["1.19.4"]}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCurseForgeProjectInstallableSendsGameVersionFilter(t *testing.T) {
	c := newCurseForge(cfVersionFilterServer(t, "444", "1.21.11").URL, "k")
	// This fails against code that queries only ?pageSize=50: the handler then
	// serves the "other MC version" payload and the call reports ErrIncompatible
	// instead of installable.
	if err := c.ProjectInstallable(context.Background(), "444", "PAPER", "1.21.11"); err != nil {
		t.Fatalf("444/PAPER: want installable via server-side gameVersion filter, got %v", err)
	}
}

func TestServiceProjectInstallableCachesVerdictsNotFailures(t *testing.T) {
	up, calls := compatServer(t)
	s := testService(t, up.URL)
	ctx := context.Background()

	// A verdict is stable and worth caching: three asks, one upstream call.
	for i := 0; i < 3; i++ {
		if err := s.ProjectInstallable(ctx, "MODRINTH", "spark", "PAPER", "1.21.11"); !errors.Is(err, ErrIncompatible) {
			t.Fatalf("call %d: want ErrIncompatible, got %v", i, err)
		}
	}
	if *calls != 1 {
		t.Fatalf("upstream calls for a cached verdict = %d, want 1", *calls)
	}

	// ErrPrereleaseOnly is a verdict about the project, not a hiccup, so it
	// caches like the others. Left out of the cacheable set it would still be
	// correct, just re-asked upstream on every add.
	before := *calls
	for i := 0; i < 3; i++ {
		if err := s.ProjectInstallable(ctx, "MODRINTH", "emotecraft", "PAPER", "1.21.11"); !errors.Is(err, ErrPrereleaseOnly) {
			t.Fatalf("call %d: want ErrPrereleaseOnly, got %v", i, err)
		}
	}
	if got := *calls - before; got != 1 {
		t.Fatalf("upstream calls for a cached pre-release verdict = %d, want 1", got)
	}

	// An upstream failure is NOT a verdict. Caching it would keep a one-minute
	// outage refusing adds for the whole 10-minute TTL — the same reason a
	// Degraded search result is never cached.
	before = *calls
	for i := 0; i < 3; i++ {
		if err := s.ProjectInstallable(ctx, "MODRINTH", "boom", "PAPER", "1.21.11"); err == nil {
			t.Fatalf("call %d: want an upstream error", i)
		}
	}
	if got := *calls - before; got != 3 {
		t.Fatalf("upstream calls after failures = %d, want 3 (failures must not cache)", got)
	}

	// A nil verdict (installable) must round-trip through the cache too: the
	// stored value is a nil `any`, and cacheGet returning (nil, true) has to be
	// read back as "installable", not as a miss. spark/FABRIC is the fixture's
	// installable case (compatServer answers loaders=["fabric"] with a file).
	before = *calls
	for i := 0; i < 3; i++ {
		if err := s.ProjectInstallable(ctx, "MODRINTH", "spark", "FABRIC", "1.21.11"); err != nil {
			t.Fatalf("call %d: want installable (nil), got %v", i, err)
		}
	}
	if got := *calls - before; got != 1 {
		t.Fatalf("upstream calls for a cached nil verdict = %d, want 1", got)
	}
}

func TestServiceProjectInstallableRejectsUnknownPlatform(t *testing.T) {
	up, _ := compatServer(t)
	s := testService(t, up.URL)
	if err := s.ProjectInstallable(context.Background(), "steam", "x", "PAPER", "1.21.11"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown platform: want ErrNotFound, got %v", err)
	}
}
