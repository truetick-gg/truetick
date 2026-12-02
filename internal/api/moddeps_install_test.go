package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Recorded 2026-09-23 from api.modrinth.com, trimmed to the fields the catalog
// reads; a version list keeps only its newest entries (count kept noted).
const (
	// GET /v2/project/fALzjamp
	recChunkyProject = `{"id":"fALzjamp","slug":"chunky","title":"Chunky","project_type":"mod","server_side":"optional","client_side":"optional"}`
	// GET /v2/project/fALzjamp/version?loaders=["fabric"]&game_versions=["1.21.1"] — 2 of 2
	recChunkyFabric1211 = `[{"id":"RVFHfo1D","name":"Chunky 1.4.23","version_number":"1.4.23","version_type":"release","loaders":["fabric"],"game_versions":["1.21","1.21.1"],"dependencies":[{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"Chunky-Fabric-1.4.23.jar"}]},{"id":"dPliWter","name":"Chunky 1.4.16","version_number":"1.4.16","version_type":"release","loaders":["fabric"],"game_versions":["1.21","1.21.1"],"dependencies":[{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"Chunky-1.4.16.jar"}]}]`
	// GET /v2/project/P7dR8mSH (and /v2/project/fabric-api: the same object)
	recFabricAPIProject = `{"id":"P7dR8mSH","slug":"fabric-api","title":"Fabric API","project_type":"mod","server_side":"optional","client_side":"optional"}`
	// GET /v2/project/P7dR8mSH/version?loaders=["fabric"]&game_versions=["1.21.1"] — 2 of 36
	recFabricAPIFabric1211 = `[{"id":"Mys3P7lK","name":"[1.21.1] Fabric API 0.116.17+1.21.1","version_number":"0.116.17+1.21.1","version_type":"release","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[],"files":[{"filename":"fabric-api-0.116.17+1.21.1.jar"}]},{"id":"fpB2VatZ","name":"[1.21.1] Fabric API 0.116.16+1.21.1","version_number":"0.116.16+1.21.1","version_type":"release","loaders":["fabric"],"game_versions":["1.21.1"],"dependencies":[],"files":[{"filename":"fabric-api-0.116.16+1.21.1.jar"}]}]`

	// GET /v2/project/8VMk6P0I/version?loaders=["paper","spigot","bukkit"]&game_versions=["1.21.11"] — 1 of 12
	recMVPortalsPaper12111 = `[{"id":"otf0vOqh","name":"5.3.0","version_number":"5.3.0","version_type":"release","loaders":["bukkit","paper","purpur","spigot"],"game_versions":["1.21.10","1.21.11","26.1"],"dependencies":[{"version_id":null,"project_id":"3wmN97b8","file_name":null,"dependency_type":"required"}],"files":[{"filename":"multiverse-portals-5.3.0.jar"}]}]`
	// GET /v2/project/3wmN97b8
	recMVCoreProject = `{"id":"3wmN97b8","slug":"multiverse-core","title":"Multiverse-Core","project_type":"mod","server_side":"required","client_side":"unsupported"}`
	// GET /v2/project/3wmN97b8/version?loaders=["paper","spigot","bukkit"]&game_versions=["1.21.11"] — 1 of 52
	recMVCorePaper12111 = `[{"id":"YZ2Ji4IS","name":"5.8.1","version_number":"5.8.1","version_type":"release","loaders":["bukkit","paper","purpur","spigot"],"game_versions":["1.21.10","1.21.11","26.1"],"dependencies":[{"version_id":null,"project_id":"qvdtDX3s","file_name":null,"dependency_type":"optional"},{"version_id":null,"project_id":"vtawPsTo","file_name":null,"dependency_type":"optional"},{"version_id":null,"project_id":"8VMk6P0I","file_name":null,"dependency_type":"optional"},{"version_id":null,"project_id":"WuErDeI1","file_name":null,"dependency_type":"optional"}],"files":[{"filename":"multiverse-core-5.8.1.jar"}]}]`

	// GET /v2/project/2UeET9aA/version?loaders=["paper","spigot","bukkit"]&game_versions=["1.21.8"] — 1 of 2
	recTPSHudPaper1218 = `[{"id":"uJS6jRGq","name":"1.9.0+1.21.8","version_number":"1.9.0+1.21.8","version_type":"release","loaders":["bukkit","fabric","paper","purpur","quilt","spigot"],"game_versions":["1.21.7","1.21.8"],"dependencies":[{"version_id":null,"project_id":"mOgUt4GM","file_name":null,"dependency_type":"optional"},{"version_id":null,"project_id":"1eAoo2KR","file_name":null,"dependency_type":"optional"},{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"},{"version_id":null,"project_id":"Ha28R6CL","file_name":null,"dependency_type":"required"}],"files":[{"filename":"tps-hud-1.9.0+1.21.8.jar"}]}]`
	// GET /v2/project/Ha28R6CL
	recFLKProject = `{"id":"Ha28R6CL","slug":"fabric-language-kotlin","title":"Fabric Language Kotlin","project_type":"mod","server_side":"optional","client_side":"optional"}`
)

// chunkyRoutes is Chunky on a FABRIC 1.21.1 server, Fabric API included.
func chunkyRoutes() map[string]string {
	return map[string]string{
		"/v2/project/fALzjamp":                               recChunkyProject,
		`/v2/project/fALzjamp/version|["fabric"]|["1.21.1"]`: recChunkyFabric1211,
		"/v2/project/P7dR8mSH":                               recFabricAPIProject,
		"/v2/project/fabric-api":                             recFabricAPIProject,
		`/v2/project/P7dR8mSH/version|["fabric"]|["1.21.1"]`: recFabricAPIFabric1211,
	}
}

// modsFolderRouter answers ListFiles from a scripted folder listing.
type modsFolderRouter struct {
	fakeRouter
	listing map[string][]cluster.FileEntry
	listErr error
	listed  []string
}

func (f *modsFolderRouter) ListFiles(_ context.Context, _, path string) ([]cluster.FileEntry, error) {
	f.listed = append(f.listed, path)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.listing[path], nil
}

var _ RouterPort = (*modsFolderRouter)(nil)

func depSvc(t *testing.T, cat Catalog, srv store.Server, router RouterPort) *Service {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{srv.ID: srv}}
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, cat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, router)
}

func modRow(t *testing.T, svc *Service, serverID, projectID string) (store.ServerMod, bool) {
	t.Helper()
	mods, _ := svc.mods.ListServerMods(context.Background(), serverID)
	for _, m := range mods {
		if m.ProjectID == projectID {
			return m, true
		}
	}
	return store.ServerMod{}, false
}

func fabricServer(id string) store.Server {
	return store.Server{ID: id, AccountID: "a", Type: "FABRIC", Version: "1.21.1", State: "hibernated"}
}

// cnt-01, the incident shape. A casual owner opens a Fabric server's Mods tab
// and clicks Add on Chunky (top of browse). Chunky's Fabric builds require
// Fabric API — Modrinth says so — and the gate wrote chunky alone; Fabric
// Loader then refused the next start, a wake-on-join with a player waiting
// included. The add now writes Fabric API as its own row, through the same
// checks an explicit add gets, verdict earned and recorded as such.
func TestAddChunkyOnFabricAddsFabricAPI(t *testing.T) {
	up, _ := modrinthReplay(t, chunkyRoutes())
	svc := compatSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"))
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
		t.Fatalf("add chunky: %v", err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
	if len(mods) != 2 {
		t.Fatalf("mods = %+v, want Chunky and Fabric API", mods)
	}
	api, ok := modRow(t, svc, "fab", "P7dR8mSH")
	if !ok {
		t.Fatalf("Fabric API (P7dR8mSH) not written: %+v", mods)
	}
	if api.Name != "Fabric API" || api.Source != "modrinth" || api.VersionSpec != "" {
		t.Errorf("dependency row = %+v, want modrinth/P7dR8mSH named Fabric API, unpinned", api)
	}
	for _, m := range mods {
		if m.InstallState != store.ModStateOK || m.CheckedAt == nil {
			t.Errorf("%s: verdict %q checked %v — both rows passed the same check and must say so", m.ProjectID, m.InstallState, m.CheckedAt)
		}
	}
	if got := svc.cache.(*fakeCache).repushed; len(got) != 1 || got[0] != "fab" {
		t.Errorf("repushed = %v, want one push for fab", got)
	}
	// Two rows appeared and the owner clicked once: the timeline has to say
	// where the second came from.
	if len(as.inserted) != 2 {
		t.Fatalf("audit rows = %+v, want one per written row", as.inserted)
	}
	var sawDep bool
	for _, e := range as.inserted {
		if e.Action != "mods.add" {
			t.Errorf("action = %q, want mods.add", e.Action)
		}
		if strings.Contains(e.Detail, "P7dR8mSH") {
			sawDep = true
			for _, w := range []string{"modrinth", "Fabric API", "dependency of Chunky"} {
				if !strings.Contains(e.Detail, w) {
					t.Errorf("dependency audit detail %q should contain %q", e.Detail, w)
				}
			}
		}
	}
	if !sawDep {
		t.Errorf("no audit row for the dependency: %+v", as.inserted)
	}
}

// The verifier's addendum to cnt-01: once a dependency is on the server under
// its project id, adding it again under its other name is the yew-smp
// duplicate — two names for one project in MODRINTH_PROJECTS, and itzg dies
// on it. The row the dependency add wrote is an ordinary row, so the same
// identity gate catches it. Re-adding it under the SAME name stays an upsert.
func TestExplicitDependencyAfterImplicitIsDuplicateGated(t *testing.T) {
	up, _ := modrinthReplay(t, chunkyRoutes())
	svc := compatSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"))
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fabric-api", Name: "Fabric API"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("explicit add under the other name: want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	for _, w := range []string{"already installed", "P7dR8mSH", "fabric-api"} {
		if !strings.Contains(msg, w) {
			t.Errorf("refusal %q should contain %q", msg, w)
		}
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 2 {
		t.Fatalf("mods = %+v, want still exactly Chunky and Fabric API", mods)
	}

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "P7dR8mSH", Name: "Fabric API"}); err != nil {
		t.Fatalf("re-adding the dependency under its own id is an upsert: %v", err)
	}
}

// The Paper shape of cnt-01: Multiverse-Portals without Multiverse-Core
// starts, and Paper disables the plugin while the panel lists it as
// installed. Recorded: 5.3.0 requires 3wmN97b8.
func TestMultiversePortalsBringsMultiverseCore(t *testing.T) {
	up, _ := modrinthReplay(t, map[string]string{
		`/v2/project/8VMk6P0I/version|["paper","spigot","bukkit"]|["1.21.11"]`: recMVPortalsPaper12111,
		"/v2/project/3wmN97b8": recMVCoreProject,
		`/v2/project/3wmN97b8/version|["paper","spigot","bukkit"]|["1.21.11"]`: recMVCorePaper12111,
	})
	svc := compatSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), store.Server{ID: "pp", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pp", Source: "modrinth", ProjectId: "8VMk6P0I", Name: "Multiverse-Portals"}); err != nil {
		t.Fatal(err)
	}
	core, ok := modRow(t, svc, "pp", "3wmN97b8")
	if !ok || core.Name != "Multiverse-Core" {
		t.Fatalf("Multiverse-Core not written as a dependency: %+v", core)
	}
	// Multiverse-Core's own dependencies are all optional: nothing further.
	if mods, _ := svc.mods.ListServerMods(context.Background(), "pp"); len(mods) != 2 {
		t.Errorf("mods = %+v, want exactly Portals and Core", mods)
	}
}

// TPS HUD ships ONE jar for Paper, Fabric and Quilt, and that build's
// "required" list — Fabric API, Fabric Language Kotlin — is its Fabric side's.
// Neither has any Paper build (both recorded answers are []), so on a Paper
// server they are another loader's dependencies: skipped, not a refusal, and
// certainly not written.
func TestDependencyOfAnotherLoaderIsSkipped(t *testing.T) {
	up, _ := modrinthReplay(t, map[string]string{
		`/v2/project/2UeET9aA/version|["paper","spigot","bukkit"]|["1.21.8"]`: recTPSHudPaper1218,
		"/v2/project/P7dR8mSH": recFabricAPIProject,
		`/v2/project/P7dR8mSH/version|["paper","spigot","bukkit"]|["1.21.8"]`: `[]`,
		`/v2/project/P7dR8mSH/version|["paper","spigot","bukkit"]|`:           `[]`,
		"/v2/project/Ha28R6CL": recFLKProject,
		`/v2/project/Ha28R6CL/version|["paper","spigot","bukkit"]|["1.21.8"]`: `[]`,
		`/v2/project/Ha28R6CL/version|["paper","spigot","bukkit"]|`:           `[]`,
	})
	svc := compatSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), store.Server{ID: "tp", AccountID: "a", Type: "PAPER", Version: "1.21.8", State: "hibernated"})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "tp", Source: "modrinth", ProjectId: "2UeET9aA", Name: "TPS HUD"}); err != nil {
		t.Fatalf("a Paper build whose Fabric side needs Fabric API must still install on Paper: %v", err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "tp"); len(mods) != 1 || mods[0].ProjectID != "2UeET9aA" {
		t.Fatalf("mods = %+v, want TPS HUD alone", mods)
	}
}

// Already there under its slug — a historical row, or the owner's own add —
// is already there. Writing P7dR8mSH next to "fabric-api" would be the
// yew-smp duplicate, and touching the row would drop the owner's pin.
func TestDependencyAlreadyInstalledIsNotAddedAgain(t *testing.T) {
	up, _ := modrinthReplay(t, chunkyRoutes())
	svc := compatSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"))
	pinned := store.ServerMod{ServerID: "fab", Source: "modrinth", ProjectID: "fabric-api", Name: "Fabric API", VersionSpec: "0.116.16+1.21.1", InstallState: store.ModStateOK}
	svc.mods.(*fakeMods).mods["fab"] = []store.ServerMod{pinned}

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
		t.Fatal(err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
	if len(mods) != 2 {
		t.Fatalf("mods = %+v, want the existing fabric-api row plus Chunky", mods)
	}
	if _, dup := modRow(t, svc, "fab", "P7dR8mSH"); dup {
		t.Fatalf("dependency written a second time under its id: %+v", mods)
	}
	if got, _ := modRow(t, svc, "fab", "fabric-api"); got.VersionSpec != pinned.VersionSpec {
		t.Errorf("existing row changed: %+v", got)
	}
}

// A jar already in mods/ — uploaded, dropped in over SFTP, or brought by a
// modpack — is the dependency too, even with no row: a second copy from the
// catalog is two Fabric API jars, and Fabric Loader refuses duplicate mods.
// Recognised by any recorded file name of its builds for this version, or by
// its slug leading the file name.
func TestDependencyAlreadyOnDiskIsNotAddedAgain(t *testing.T) {
	for _, jar := range []string{
		"fabric-api-0.116.16+1.21.1.jar", // a recorded file name, exactly
		"Fabric-API-0.92.2+1.20.1.JAR",   // slug-led, any case
	} {
		t.Run(jar, func(t *testing.T) {
			up, _ := modrinthReplay(t, chunkyRoutes())
			fr := &modsFolderRouter{listing: map[string][]cluster.FileEntry{"mods": {{Name: "lithium-fabric-0.15.1.jar"}, {Name: jar}}}}
			svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"), fr)
			if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
				t.Fatal(err)
			}
			if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 1 {
				t.Fatalf("mods = %+v, want Chunky alone — Fabric API is already in mods/", mods)
			}
			if len(fr.listed) != 1 || fr.listed[0] != "mods" {
				t.Errorf("listed %v, want the mods folder once", fr.listed)
			}
		})
	}
	// A folder and a jar of another project are not Fabric API.
	up, _ := modrinthReplay(t, chunkyRoutes())
	fr := &modsFolderRouter{listing: map[string][]cluster.FileEntry{"mods": {{Name: "fabric-api-0.116.17+1.21.1.jar", IsDir: true}, {Name: "fabric-apiary-2.0.jar"}}}}
	svc := depSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), fabricServer("fab"), fr)
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "fALzjamp", Name: "Chunky"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := modRow(t, svc, "fab", "P7dR8mSH"); !ok {
		t.Error("a directory, or a jar whose name merely starts with the slug's letters, must not count as Fabric API")
	}
}

// depCatalog scripts a small Modrinth-like world for the dependency gate.
// Unscripted refs are installable, server-side, dependency-free projects.
type depCatalog struct {
	fakeCatalog
	builds     map[string]catalog.Build
	buildErr   map[string]error
	infos      map[string]catalog.ProjectInfo
	infoErr    map[string]error
	history    map[string]catalog.BuildHistory
	buildCalls []string
}

func (f *depCatalog) ProjectBuild(_ context.Context, _, ref, _, _, _ string) (catalog.Build, error) {
	f.buildCalls = append(f.buildCalls, ref)
	if err := f.buildErr[ref]; err != nil {
		return catalog.Build{}, err
	}
	return f.builds[ref], nil
}

func (f *depCatalog) ProjectInfo(_ context.Context, _, ref string) (catalog.ProjectInfo, error) {
	if err := f.infoErr[ref]; err != nil {
		return catalog.ProjectInfo{}, err
	}
	if info, ok := f.infos[ref]; ok {
		return info, nil
	}
	return catalog.ProjectInfo{ProjectIdentity: catalog.ProjectIdentity{ID: ref, Slug: strings.ToLower(ref)}, Title: "Title of " + ref}, nil
}

func (f *depCatalog) BuildHistory(_ context.Context, _, ref, _ string) (catalog.BuildHistory, error) {
	if h, ok := f.history[ref]; ok {
		return h, nil
	}
	return catalog.BuildHistory{}, errors.New("depCatalog: no history scripted")
}

func needs(ids ...string) catalog.Build {
	b := catalog.Build{}
	for _, id := range ids {
		b.Requires = append(b.Requires, catalog.Requirement{ProjectID: id})
	}
	return b
}

// Fail-closed, the gate's rule since ADR-0062: a dependency we could not
// check is not permission to add the project without it. Nothing is written.
func TestDependencyGateFailsClosed(t *testing.T) {
	blip := errors.New("modrinth: status 503")
	for _, tc := range []struct {
		name   string
		cat    *depCatalog
		router *modsFolderRouter
	}{
		{"project's build unreadable", &depCatalog{buildErr: map[string]error{"MAIN0001": blip}}, &modsFolderRouter{}},
		{"dependency's info unreadable", &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}, infoErr: map[string]error{"DEP00001": blip}}, &modsFolderRouter{}},
		{"dependency's build unreadable", &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}, buildErr: map[string]error{"DEP00001": blip}}, &modsFolderRouter{}},
		{"mods folder unreadable", &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}, &modsFolderRouter{listErr: status.Error(codes.Unavailable, "node down")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := depSvc(t, tc.cat, fabricServer("fab"), tc.router)
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
			if status.Code(err) != codes.Unavailable {
				t.Fatalf("want Unavailable, got %v (%v)", status.Code(err), err)
			}
			if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 0 {
				t.Fatalf("nothing may be written when a dependency could not be checked, got %+v", mods)
			}
			if got := svc.cache.(*fakeCache).repushed; len(got) != 0 {
				t.Errorf("repushed %v for an add that wrote nothing", got)
			}
		})
	}
	// A folder that does not exist yet (a server that never started) is an
	// empty folder, not a failure.
	svc := depSvc(t, &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}, fabricServer("fab"), &modsFolderRouter{listErr: status.Error(codes.NotFound, "no such directory")})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatalf("missing mods/ folder: %v", err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 2 {
		t.Errorf("mods = %+v, want Main and its dependency", mods)
	}
}

// A dependency the catalog cannot supply refuses the whole add: the project
// alone is exactly the server that fails to start (Fabric) or the plugin that
// never loads (Paper). Each refusal names both projects and writes nothing.
func TestDependencyThatCannotBeInstalledRefusesTheAdd(t *testing.T) {
	main := map[string]catalog.Build{"MAIN0001": needs("DEP00001")}
	for _, tc := range []struct {
		name string
		cat  *depCatalog
		want []string
	}{
		{"no build for this server", &depCatalog{builds: main, buildErr: map[string]error{"DEP00001": catalog.ErrIncompatible}},
			[]string{"Main", "Title of DEP00001", "no build for Fabric 1.21.1"}},
		{"pre-releases only", &depCatalog{builds: main, buildErr: map[string]error{"DEP00001": catalog.ErrPrereleaseOnly}},
			[]string{"Main", "Title of DEP00001", "pre-release"}},
		{"gone from the catalog", &depCatalog{builds: main, infoErr: map[string]error{"DEP00001": catalog.ErrNotFound}},
			[]string{"Main", "DEP00001", "no longer on Modrinth"}},
		{"outside the catalog", &depCatalog{builds: map[string]catalog.Build{"MAIN0001": {Requires: []catalog.Requirement{{External: "somelib-1.0.jar"}}}}},
			[]string{"Main", "somelib-1.0.jar", "isn't on Modrinth"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := depSvc(t, tc.cat, fabricServer("fab"), &modsFolderRouter{})
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
			}
			msg := status.Convert(err).Message()
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Errorf("refusal %q should contain %q", msg, w)
				}
			}
			if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 0 {
				t.Fatalf("refused add wrote %+v", mods)
			}
		})
	}
}

// A build that targets only this server's loaders means its requirement is
// this server's — no build for it here is a refusal. The same requirement on
// a multi-loader build with no build for this core at ANY version is another
// loader's (TestDependencyOfAnotherLoaderIsSkipped); with builds for other
// versions of this core it is this core's after all, and refuses.
func TestForeignLoaderRequirementWithBuildsForThisCoreRefuses(t *testing.T) {
	cat := &depCatalog{
		builds:   map[string]catalog.Build{"MAIN0001": {Requires: []catalog.Requirement{{ProjectID: "DEP00001"}}, ForeignLoaders: true}},
		buildErr: map[string]error{"DEP00001": catalog.ErrIncompatible},
		history:  map[string]catalog.BuildHistory{"DEP00001": {Builds: 3, NewestStable: "1.20.1", NewestAny: "1.20.1"}},
	}
	svc := depSvc(t, cat, fabricServer("fab"), &modsFolderRouter{})
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
}

// Requirements of requirements are requirements: itzg installs each row on its
// own (no dependency resolution of its own is switched on), so every level has
// to be a row. A cycle ends; each project is written once; the timeline names
// who needed whom.
func TestTransitiveDependenciesAreAdded(t *testing.T) {
	cat := &depCatalog{builds: map[string]catalog.Build{
		"MAIN0001": needs("LIBA0001", "LIBB0001"),
		"LIBA0001": needs("LIBC0001", "MAIN0001"), // back to the start: a cycle
		"LIBB0001": needs("LIBC0001"),             // C again, via another path
	}}
	svc := depSvc(t, cat, fabricServer("fab"), &modsFolderRouter{})
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatal(err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "fab")
	if len(mods) != 4 {
		t.Fatalf("mods = %+v, want MAIN0001 and LIBA/LIBB/LIBC once each", mods)
	}
	details := make([]string, 0, len(as.inserted))
	for _, e := range as.inserted {
		details = append(details, e.Detail)
	}
	joined := strings.Join(details, "\n")
	for _, w := range []string{"LIBA0001 (Title of LIBA0001) — added as a dependency of Main", "LIBC0001 (Title of LIBC0001) — added as a dependency of Title of LIBA0001"} {
		if !strings.Contains(joined, w) {
			t.Errorf("audit details %q should contain %q", joined, w)
		}
	}
}

// Past the bound, the add refuses rather than writing a partial tree: a
// project that needs more than we add in one go is one to set up by hand.
func TestTooManyDependenciesRefuses(t *testing.T) {
	var ids []string
	for i := 0; i <= maxDependencyRows; i++ {
		ids = append(ids, fmt.Sprintf("DEP%05d", i))
	}
	svc := depSvc(t, &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs(ids...)}}, fabricServer("fab"), &modsFolderRouter{})
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "fab"); len(mods) != 0 {
		t.Fatalf("refused add wrote %+v", mods)
	}
}

// Requirements this server already meets another way are not written: the
// Bedrock crossplay bundle installs Floodgate itself (a second copy is the
// slatesmp duplicate), and a client-side-only library has nothing to do on a
// server.
func TestRequirementsMetOtherwiseAreSkipped(t *testing.T) {
	cat := &depCatalog{
		builds: map[string]catalog.Build{"MAIN0001": needs("bWrNNfkb", "CLIENT01")},
		infos: map[string]catalog.ProjectInfo{
			"bWrNNfkb": {ProjectIdentity: catalog.ProjectIdentity{ID: "bWrNNfkb", Slug: "floodgate"}, Title: "Floodgate"},
			"CLIENT01": {ProjectIdentity: catalog.ProjectIdentity{ID: "CLIENT01", Slug: "clientlib"}, Title: "Client Lib", ClientOnly: true},
		},
	}
	// Crossplay is a Paper feature; the client-only rule is a mod-loader one,
	// so each is checked on the core it belongs to.
	paper := store.Server{ID: "pc", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated", BedrockCrossplay: true}
	svc := depSvc(t, cat, paper, &modsFolderRouter{})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "pc", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := modRow(t, svc, "pc", "bWrNNfkb"); ok {
		t.Error("Floodgate written although Bedrock crossplay installs it")
	}
	svc = depSvc(t, cat, fabricServer("fab"), &modsFolderRouter{})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := modRow(t, svc, "fab", "CLIENT01"); ok {
		t.Error("a client-side-only library written to a server")
	}
}

// While a modpack is still installing, its jars are not all in mods/ yet, so
// "is the dependency already there?" has no answer — and a wrong "no" is a
// duplicate of the pack's own copy. The add waits for the pack, and says so.
func TestModpackStillInstallingRefusesDependencies(t *testing.T) {
	cat := &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}
	srv := store.Server{ID: "mp", AccountID: "a", Type: "FABRIC", Version: "1.21.1", State: "installing", ModpackPlatform: "MODRINTH"}
	svc := depSvc(t, cat, srv, &modsFolderRouter{})
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "mp", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	if msg := status.Convert(err).Message(); !strings.Contains(msg, "modpack") {
		t.Errorf("refusal should say the modpack is the reason: %q", msg)
	}
	// Once installed, the folder answers, and the add goes through.
	srv.State = "hibernated"
	svc = depSvc(t, cat, srv, &modsFolderRouter{})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "mp", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatalf("installed modpack server: %v", err)
	}
}

// No Minecraft version to ask about (LATEST/SNAPSHOT) means no build to read,
// exactly like the compatibility gate: the project goes in alone, as before.
func TestNoDependenciesReadWhereTheGateCannotModel(t *testing.T) {
	cat := &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}
	srv := store.Server{ID: "lt", AccountID: "a", Type: "FABRIC", Version: "LATEST", State: "hibernated"}
	svc := depSvc(t, cat, srv, &modsFolderRouter{})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "lt", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"}); err != nil {
		t.Fatal(err)
	}
	if mods, _ := svc.mods.ListServerMods(context.Background(), "lt"); len(mods) != 1 {
		t.Fatalf("mods = %+v, want the project alone", mods)
	}
	if len(cat.buildCalls) != 0 {
		t.Errorf("builds read on an unmodellable server: %v", cat.buildCalls)
	}
}

// failingMods fails UpsertServerMod for one project id.
type failingMods struct {
	*fakeMods
	failOn string
}

func (f *failingMods) UpsertServerMod(ctx context.Context, m store.ServerMod) error {
	if m.ProjectID == f.failOn {
		return errors.New("db: connection reset")
	}
	return f.fakeMods.UpsertServerMod(ctx, m)
}

// The dependency is written before the project, so a failure on the project's
// own row leaves a library nothing uses yet — and that row is still a change:
// the node hears about it and the timeline records it, like any other row.
func TestInterruptedAddStillReportsWhatItWrote(t *testing.T) {
	fm := &failingMods{fakeMods: newFakeMods(), failOn: "MAIN0001"}
	fc := &fakeCache{m: map[string]store.Server{"fab": fabricServer("fab")}}
	cat := &depCatalog{builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, cat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &modsFolderRouter{})
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("want Internal, got %v (%v)", status.Code(err), err)
	}
	if mods := fm.mods["fab"]; len(mods) != 1 || mods[0].ProjectID != "DEP00001" {
		t.Fatalf("mods = %+v, want only the dependency written", mods)
	}
	if len(fc.repushed) != 1 {
		t.Errorf("repushed = %v, want the written row pushed once", fc.repushed)
	}
	if len(as.inserted) != 1 || !strings.Contains(as.inserted[0].Detail, "DEP00001") {
		t.Errorf("audit = %+v, want the written dependency on record", as.inserted)
	}
}

// Recorded 2026-09-23 from api.modrinth.com, trimmed like the fixtures above.
const (
	// GET /v2/project/nfn13YXA
	recREIProject = `{"id":"nfn13YXA","slug":"rei","title":"Roughly Enough Items (REI)","project_type":"mod","server_side":"optional","client_side":"optional"}`
	// GET /v2/project/nfn13YXA/version?loaders=["fabric"]&game_versions=["1.20.1"] — 2 of 26
	recREIFabric1201 = `[{"id":"nYcMSS03","name":"[Fabric 1.20(.1)] v12.1.785","version_number":"12.1.785+fabric","version_type":"release","loaders":["fabric"],"game_versions":["1.20","1.20.1"],"dependencies":[{"version_id":null,"project_id":"lhGA9TYQ","file_name":null,"dependency_type":"required"},{"version_id":null,"project_id":"9s6osm5g","file_name":null,"dependency_type":"required"},{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"RoughlyEnoughItems-12.1.785-fabric.jar"}]},{"id":"Lg9Hl5NP","name":"[Fabric 1.20(.1)] v12.1.780","version_number":"12.1.780+fabric","version_type":"release","loaders":["fabric"],"game_versions":["1.20","1.20.1"],"dependencies":[{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"},{"version_id":null,"project_id":"lhGA9TYQ","file_name":null,"dependency_type":"required"},{"version_id":null,"project_id":"9s6osm5g","file_name":null,"dependency_type":"required"}],"files":[{"filename":"RoughlyEnoughItems-12.1.780-fabric.jar"}]}]`
	// GET /v2/project/lhGA9TYQ
	recArchitecturyProject = `{"id":"lhGA9TYQ","slug":"architectury-api","title":"Architectury API","project_type":"mod","server_side":"required","client_side":"required"}`
	// GET /v2/project/lhGA9TYQ/version?loaders=["fabric"]&game_versions=["1.20.1"] — 2 of 5
	recArchitecturyFabric1201 = `[{"id":"WbL7MStR","name":"[Fabric 1.20(.1)] v9.2.14","version_number":"9.2.14+fabric","version_type":"release","loaders":["fabric","quilt"],"game_versions":["1.20","1.20.1"],"dependencies":[{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"architectury-9.2.14-fabric.jar"}]},{"id":"whUFAS71","name":"[Fabric 1.20(.1)] v9.1.13","version_number":"9.1.13+fabric","version_type":"release","loaders":["fabric","quilt"],"game_versions":["1.20","1.20.1"],"dependencies":[{"version_id":null,"project_id":"P7dR8mSH","file_name":null,"dependency_type":"required"}],"files":[{"filename":"architectury-9.1.13-fabric.jar"}]}]`
	// GET /v2/project/9s6osm5g
	recClothConfigProject = `{"id":"9s6osm5g","slug":"cloth-config","title":"Cloth Config API","project_type":"mod","server_side":"optional","client_side":"optional"}`
	// GET /v2/project/9s6osm5g/version?loaders=["fabric"]&game_versions=["1.20.1"] — 2 of 4
	recClothConfigFabric1201 = `[{"id":"2xQdCMyG","name":"[Fabric 1.20(.1)] v11.1.136","version_number":"11.1.136+fabric","version_type":"release","loaders":["fabric"],"game_versions":["1.20","1.20.1"],"dependencies":[],"files":[{"filename":"cloth-config-11.1.136-fabric.jar"}]},{"id":"J3FLptsi","name":"[Fabric 1.20(.1)] v11.1.118","version_number":"11.1.118+fabric","version_type":"release","loaders":["fabric"],"game_versions":["1.20","1.20.1"],"dependencies":[],"files":[{"filename":"cloth-config-11.1.118-fabric.jar"}]}]`
	// GET /v2/project/P7dR8mSH/version?loaders=["fabric"]&game_versions=["1.20.1"] — 2 of 28
	recFabricAPIFabric1201 = `[{"id":"rvI2dfzR","name":"[1.20.1] Fabric API 0.92.12+1.20.1","version_number":"0.92.12+1.20.1","version_type":"release","loaders":["fabric"],"game_versions":["1.20.1"],"dependencies":[],"files":[{"filename":"fabric-api-0.92.12+1.20.1.jar"}]},{"id":"xhLT3C5f","name":"[1.20.1] Fabric API 0.92.11+1.20.1","version_number":"0.92.11+1.20.1","version_type":"release","loaders":["fabric"],"game_versions":["1.20.1"],"dependencies":[],"files":[{"filename":"fabric-api-0.92.11+1.20.1.jar"}]}]`
)

// A tree two levels deep, as Modrinth answered on 2026-09-23 (ADR-0062,
// addendum 2026-09-23 §1 cites this): REI 12.1.785+fabric for Fabric 1.20.1
// requires Architectury API, Cloth Config API and Fabric API; Architectury
// 9.2.14+fabric requires Fabric API again; Cloth Config 11.1.136+fabric
// requires nothing. One add writes all three, Fabric API once, each recorded
// as REI's.
func TestREIBringsItsWholeTree(t *testing.T) {
	up, _ := modrinthReplay(t, map[string]string{
		"/v2/project/nfn13YXA":                               recREIProject,
		`/v2/project/nfn13YXA/version|["fabric"]|["1.20.1"]`: recREIFabric1201,
		"/v2/project/lhGA9TYQ":                               recArchitecturyProject,
		`/v2/project/lhGA9TYQ/version|["fabric"]|["1.20.1"]`: recArchitecturyFabric1201,
		"/v2/project/9s6osm5g":                               recClothConfigProject,
		`/v2/project/9s6osm5g/version|["fabric"]|["1.20.1"]`: recClothConfigFabric1201,
		"/v2/project/P7dR8mSH":                               recFabricAPIProject,
		`/v2/project/P7dR8mSH/version|["fabric"]|["1.20.1"]`: recFabricAPIFabric1201,
	})
	srv := store.Server{ID: "rei", AccountID: "a", Type: "FABRIC", Version: "1.20.1", State: "hibernated"}
	svc := compatSvc(t, catalog.NewWithModrinthBase(up.URL, "", ""), srv)
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "rei", Source: "modrinth", ProjectId: "nfn13YXA", Name: "Roughly Enough Items (REI)"}); err != nil {
		t.Fatalf("add REI: %v", err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "rei")
	if len(mods) != 4 {
		t.Fatalf("mods = %+v, want REI, Architectury API, Cloth Config API and Fabric API", mods)
	}
	for id, name := range map[string]string{"lhGA9TYQ": "Architectury API", "9s6osm5g": "Cloth Config API", "P7dR8mSH": "Fabric API"} {
		m, ok := modRow(t, svc, "rei", id)
		if !ok || m.Name != name {
			t.Errorf("%s: row %+v, want it written as %q", id, m, name)
		}
	}
	var deps int
	for _, e := range as.inserted {
		if strings.Contains(e.Detail, "added as a dependency of Roughly Enough Items (REI)") {
			deps++
		}
	}
	if deps != 3 {
		t.Errorf("audit = %+v, want three rows recorded as REI's dependencies", as.inserted)
	}
}

// Two levels down, "upload both .jar files" undercounts: Main, the library it
// needs, and the pre-release-only library that one needs are three jars. The
// refusal says "the .jar files", whatever the depth — and names Main, the
// project the owner clicked, which "to run them anyway" left out.
func TestPrereleaseRefusalDeepInTheTreeDoesNotCountJars(t *testing.T) {
	cat := &depCatalog{
		builds:   map[string]catalog.Build{"MAIN0001": needs("LIBA0001"), "LIBA0001": needs("LIBB0001")},
		buildErr: map[string]error{"LIBB0001": catalog.ErrPrereleaseOnly},
	}
	svc := depSvc(t, cat, fabricServer("fab"), &modsFolderRouter{})
	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	if !strings.Contains(msg, "upload the .jar files yourself") || strings.Contains(msg, "both") {
		t.Errorf("refusal %q should say \"upload the .jar files yourself\", not count them", msg)
	}
	if !strings.Contains(msg, "To run Main anyway") {
		t.Errorf("refusal %q should name the project being added", msg)
	}
}
