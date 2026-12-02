package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

type fakeMods struct {
	mods    map[string][]store.ServerMod
	popular []string
	// errByServer makes ListServerMods fail for specific server ids only
	// (regioncapability_test.go's fail-closed test), the same per-id-map
	// convention as fakeRouter's hibernateErrByID/capacityUnknownByNode —
	// zero-value nil, so every pre-existing fakeMods caller is unaffected.
	errByServer map[string]error
}

func newFakeMods() *fakeMods { return &fakeMods{mods: map[string][]store.ServerMod{}} }

func (f *fakeMods) PopularModProjects(_ context.Context, _ int64) ([]string, error) {
	return f.popular, nil
}
func (f *fakeMods) ListServerMods(_ context.Context, id string) ([]store.ServerMod, error) {
	if err, ok := f.errByServer[id]; ok {
		return nil, err
	}
	return f.mods[id], nil
}

// UpsertServerMod mirrors the real query's ON CONFLICT (server_id, source,
// project_id): a second add of the same project replaces name and version and
// clears the verdict — which is how a pin is changed.
func (f *fakeMods) UpsertServerMod(_ context.Context, m store.ServerMod) error {
	for i, old := range f.mods[m.ServerID] {
		if old.Source == m.Source && old.ProjectID == m.ProjectID {
			f.mods[m.ServerID][i] = store.ServerMod{ServerID: m.ServerID, Source: m.Source, ProjectID: m.ProjectID, Name: m.Name, VersionSpec: m.VersionSpec, VersionLabel: m.VersionLabel}
			return nil
		}
	}
	f.mods[m.ServerID] = append(f.mods[m.ServerID], m)
	return nil
}

// SetServerModInstallState mirrors the real query (review round 3): it
// ALWAYS stamps CheckedAt, and returns the row's true pre-image InstallState
// plus found=true — matching the atomic-write contract callers
// (internal/modcheck) now depend on for their "changed" decision (review
// round 1, I1) and for checked_at always advancing on a re-confirm.
func (f *fakeMods) SetServerModInstallState(_ context.Context, serverID, source, projectID, state string) (string, bool, error) {
	for i, m := range f.mods[serverID] {
		if m.Source == source && m.ProjectID == projectID {
			prev := m.InstallState
			f.mods[serverID][i].InstallState = state
			now := time.Now()
			f.mods[serverID][i].CheckedAt = &now
			return prev, true, nil
		}
	}
	return "", false, nil
}
func (f *fakeMods) DeleteServerMod(_ context.Context, id, source, projectID string) (int64, error) {
	out := f.mods[id][:0]
	var n int64
	for _, m := range f.mods[id] {
		if m.Source == source && m.ProjectID == projectID {
			n++
			continue
		}
		out = append(out, m)
	}
	f.mods[id] = out
	return n, nil
}
func (f *fakeMods) InvalidateServerModVerdicts(_ context.Context, serverID string) (int64, error) {
	var n int64
	for i := range f.mods[serverID] {
		f.mods[serverID][i].InstallState = ""
		f.mods[serverID][i].CheckedAt = nil
		n++
	}
	return n, nil
}

type fakeCatalog struct {
	cfEnabled      bool
	searchHits     []catalog.Project
	searchDegraded bool
	browseHits     []catalog.Project
	// browseCalls records each BrowseProjects call as "<category>|<platform>|
	// <serverType>|<mcVersion>", so a test can assert the request's fields
	// reached the catalog in the right positions — a same-type param swap at
	// the call site (e.g. category/platform) would otherwise compile, pass
	// every other assertion, and poison a cache key for a full TTL.
	browseCalls []string
	// versions is what ProjectVersions answers for every project: nil = no
	// builds, so a pin in a test that has not scripted one is refused.
	versions    []catalog.ModVersion
	versionsErr error
}

func (f *fakeCatalog) SearchModpacks(context.Context, string, string) ([]catalog.Modpack, error) {
	return []catalog.Modpack{{Platform: "MODRINTH", ID: "abc", Slug: "adrenaline", Name: "Adrenaline"}}, nil
}
func (f *fakeCatalog) ModpackVersions(context.Context, string, string) ([]catalog.PackVersion, error) {
	return []catalog.PackVersion{{ID: "v1", Name: "1.0", McVersion: "1.20.6", Loader: "FABRIC"}}, nil
}
func (f *fakeCatalog) SearchProjects(context.Context, string, string, string, string) (catalog.ProjectResults, error) {
	return catalog.ProjectResults{Hits: f.searchHits, Degraded: f.searchDegraded}, nil
}
func (f *fakeCatalog) BrowseProjects(_ context.Context, category, platform, serverType, mcVersion string) (catalog.ProjectResults, error) {
	f.browseCalls = append(f.browseCalls, category+"|"+platform+"|"+serverType+"|"+mcVersion)
	return catalog.ProjectResults{Hits: f.browseHits}, nil
}
func (f *fakeCatalog) ResolveModpack(_ context.Context, platform, ref, versionID string) (string, string, error) {
	if platform == "CURSEFORGE" && !f.cfEnabled {
		return "", "", catalog.ErrCFNotConfigured
	}
	if ref == "adrenaline" && versionID == "v1" {
		return "FABRIC", "1.20.6", nil
	}
	return "", "", catalog.ErrNotFound
}
func (f *fakeCatalog) CFEnabled() bool { return f.cfEnabled }
func (f *fakeCatalog) ProjectInstallable(context.Context, string, string, string, string) error {
	return nil
}

// ProjectAliases: identity = the ref itself, so no test that has not opted into
// aliasCatalog can trip the duplicate gate on an unrelated project.
func (f *fakeCatalog) ProjectAliases(_ context.Context, _, ref string) (catalog.ProjectIdentity, error) {
	return catalog.ProjectIdentity{ID: ref, Slug: ref}, nil
}

// ProjectInfo: the same identity, not client-only — so no test that has not
// opted into infoCatalog trips the client-side refusal.
func (f *fakeCatalog) ProjectInfo(_ context.Context, _, ref string) (catalog.ProjectInfo, error) {
	return catalog.ProjectInfo{ProjectIdentity: catalog.ProjectIdentity{ID: ref, Slug: ref}}, nil
}

// BuildHistory: no history in this fake, so a no-build refusal falls back to
// its plain sentence rather than quoting versions nobody scripted.
func (f *fakeCatalog) BuildHistory(context.Context, string, string, string) (catalog.BuildHistory, error) {
	return catalog.BuildHistory{}, errors.New("fakeCatalog: no build history scripted")
}

// ProjectBuild: a build that requires nothing, so no test that has not opted
// into depCatalog grows dependency rows.
func (f *fakeCatalog) ProjectBuild(context.Context, string, string, string, string, string) (catalog.Build, error) {
	return catalog.Build{}, nil
}

func (f *fakeCatalog) ProjectVersions(context.Context, string, string, string, string) (catalog.VersionList, error) {
	return catalog.VersionList{Versions: f.versions}, f.versionsErr
}

// PinFits answers from the same scripted list: a pin is a build when it is one
// of versions by id or number.
func (f *fakeCatalog) PinFits(_ context.Context, _, _, spec, _, _ string) (catalog.ModVersion, error) {
	if f.versionsErr != nil {
		return catalog.ModVersion{}, f.versionsErr
	}
	for _, v := range f.versions {
		if v.ID == spec || v.Number == spec {
			return v, nil
		}
	}
	return catalog.ModVersion{}, catalog.ErrPinNotABuild
}

// installRouter wraps fakeRouter and records BeginInstall calls.
type installRouter struct {
	fakeRouter
	began []string
	busy  bool
}

func (f *installRouter) BeginInstall(_ context.Context, serverID string) (bool, error) {
	if f.busy {
		return false, nil
	}
	f.began = append(f.began, serverID)
	return true, nil
}

// deleteFileRouter wraps fakeRouter and records DeleteFile calls.
type deleteFileRouter struct {
	fakeRouter
	deleted []string
}

func (f *deleteFileRouter) DeleteFile(_ context.Context, serverID, path string) error {
	f.deleted = append(f.deleted, path)
	return nil
}

// Ensure deleteFileRouter satisfies RouterPort (all methods promoted from fakeRouter except DeleteFile).
var _ RouterPort = (*deleteFileRouter)(nil)

// TestAddServerModRejectsBadRef verifies L-19: project_id/version_spec are joined
// into the itzg MODRINTH_PROJECTS/CURSEFORGE_FILES env with "," and ":", so a ref
// carrying those (or whitespace/@/URL) could inject extra manifest entries. They
// must be charset-validated.
func TestAddServerModRejectsBadRef(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Type: "FABRIC", State: "hibernated"},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	for _, bad := range []string{"sodium,fabric-api", "sodium:1.0,evil", "sodium api", "@http://x/y"} {
		if _, err := svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "s1", Source: "modrinth", ProjectId: bad}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("project_id %q: want InvalidArgument, got %v", bad, status.Code(err))
		}
	}
	// a clean slug + version is accepted
	if _, err := svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "s1", Source: "modrinth", ProjectId: "sodium", VersionSpec: "mc1.20.1-0.5.3"}); err != nil {
		t.Fatalf("clean ref rejected: %v", err)
	}
	// a version_spec carrying a comma is rejected
	if _, err := svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "s1", Source: "modrinth", ProjectId: "sodium", VersionSpec: "1.0,evil"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad version_spec: want InvalidArgument, got %v", status.Code(err))
	}
}

// TestCreateServerRejectsBadVersion verifies L-22: a non-modpack version flows to
// the itzg VERSION env, so a value outside a version charset is rejected.
func TestCreateServerRejectsBadVersion(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h", RamMb: 4096, AccountId: "a", Type: "PAPER", Version: "1.20.1; rm -rf",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad version: want InvalidArgument, got %v", status.Code(err))
	}
}

func TestCreateServerModpackValidation(t *testing.T) {
	ctx := ownerCtx("a")

	// (a) modpack platform set but version missing -> InvalidArgument
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 4096, AccountId: "a",
		ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline",
		// ModpackVersion intentionally missing
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("(a) missing version: want InvalidArgument, got %v", err)
	}

	// (b) modpack + RamMb 2048 -> InvalidArgument (min 4096 for modded)
	_, err = svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s2", Hostname: "h", Container: "mc_s2", RamMb: 2048, AccountId: "a",
		ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "v1",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("(b) low RAM: want InvalidArgument, got %v", err)
	}

	// (c) unknown pack version (ResolveModpack->ErrNotFound) -> InvalidArgument
	_, err = svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s3", Hostname: "h", Container: "mc_s3", RamMb: 4096, AccountId: "a",
		ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "unknown-version",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("(c) unknown version: want InvalidArgument, got %v", err)
	}

	// (e) CURSEFORGE modpack with cfEnabled=false -> FailedPrecondition
	_, err = svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s5", Hostname: "h", Container: "mc_s5", RamMb: 6144, AccountId: "a",
		ModpackPlatform: "CURSEFORGE", ModpackRef: "any-pack", ModpackVersion: "v1",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("(e) CF disabled create: want FailedPrecondition, got %v", err)
	}

	// (d) happy path: Type in response == "FABRIC", router.BeginInstall called once
	fc2 := &fakeCache{m: map[string]store.Server{}}
	ir := &installRouter{}
	svc2 := NewService(fc2, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, ir)
	srv, err := svc2.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s4", Hostname: "h", Container: "mc_s4", RamMb: 4096, AccountId: "a",
		ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "v1",
	})
	if err != nil {
		t.Fatalf("(d) happy path: %v", err)
	}
	if srv.Type != "FABRIC" {
		t.Fatalf("(d) type: want FABRIC, got %q", srv.Type)
	}
	if srv.State != "installing" {
		t.Fatalf("state = %q, want installing (modpack servers are born installing)", srv.State)
	}
	if len(ir.began) != 1 || ir.began[0] != "s4" {
		t.Fatalf("(d) router.BeginInstall: began=%v", ir.began)
	}
}

func TestCreateServerLoaderTypeNeedsRam(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	// Type FABRIC + 2048 RAM -> InvalidArgument
	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 2048, Type: "FABRIC", AccountId: "a",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("FABRIC+2048: want InvalidArgument, got %v", err)
	}
}

// TestSearchProjectsCarriesDegradedFlag: when the catalog answered from the
// exact-slug fallback alone (upstream search index down), the RPC must say so.
// Without the flag the panel renders one hit as if it were the full result set
// for that query — a quiet lie about what we know.
func TestSearchProjectsCarriesDegradedFlag(t *testing.T) {
	ctx := ownerCtx("a")
	cat := &fakeCatalog{
		searchHits:     []catalog.Project{{Platform: "MODRINTH", ID: "1u6JkXh5", Slug: "worldedit", Name: "WorldEdit"}},
		searchDegraded: true,
	}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, cat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	res, err := svc.SearchProjects(ctx, &pb.SearchProjectsRequest{Query: "worldedit", Platform: "MODRINTH", ServerType: "PAPER"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Id != "1u6JkXh5" {
		t.Fatalf("hits = %+v, want the fallback hit", res.Hits)
	}
	if !res.SearchDegraded {
		t.Error("SearchDegraded = false, want true — the hit came from the fallback, not from search")
	}

	cat.searchDegraded = false
	res, err = svc.SearchProjects(ctx, &pb.SearchProjectsRequest{Query: "worldedit", Platform: "MODRINTH", ServerType: "PAPER"})
	if err != nil {
		t.Fatal(err)
	}
	if res.SearchDegraded {
		t.Error("SearchDegraded = true on a healthy search result")
	}
}

func TestServerModsCRUDAndVanillaRejected(t *testing.T) {
	ctx := ownerCtx("a")

	fm := newFakeMods()
	fc := &fakeCache{m: map[string]store.Server{
		"fabric-srv": {ID: "fabric-srv", Type: "FABRIC", State: "hibernated", AccountID: "a"},
		"van-srv":    {ID: "van-srv", Type: "VANILLA", State: "hibernated", AccountID: "a"},
	}}
	cat := &fakeCatalog{cfEnabled: false}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, cat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	// AddServerMod modrinth/sodium on FABRIC ok -> persisted
	_, err := svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "fabric-srv", Source: "modrinth", ProjectId: "sodium", Name: "Sodium"})
	if err != nil {
		t.Fatalf("add mod: %v", err)
	}
	if len(fm.mods["fabric-srv"]) != 1 {
		t.Fatalf("mod not persisted: %v", fm.mods["fabric-srv"])
	}

	// ListServerMods returns it
	lr, err := svc.ListServerMods(ctx, &pb.ListServerModsRequest{Id: "fabric-srv"})
	if err != nil || len(lr.Mods) != 1 || lr.Mods[0].ProjectId != "sodium" {
		t.Fatalf("list: %+v %v", lr, err)
	}

	// RemoveServerMod removes it
	_, err = svc.RemoveServerMod(ctx, &pb.RemoveServerModRequest{Id: "fabric-srv", Source: "modrinth", ProjectId: "sodium"})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(fm.mods["fabric-srv"]) != 0 {
		t.Fatalf("mod not removed: %v", fm.mods["fabric-srv"])
	}

	// AddServerMod on VANILLA -> InvalidArgument
	_, err = svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "van-srv", Source: "modrinth", ProjectId: "sodium"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("vanilla add: want InvalidArgument, got %v", err)
	}

	// AddServerMod source curseforge with CFEnabled=false -> FailedPrecondition
	_, err = svc.AddServerMod(ctx, &pb.AddServerModRequest{Id: "fabric-srv", Source: "curseforge", ProjectId: "jei"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("cf disabled: want FailedPrecondition, got %v", err)
	}
}

func TestRetryInstall(t *testing.T) {
	ctx := ownerCtx("a")

	// seed install_failed modpack server -> RetryInstall ok + BeginInstall called
	fc := &fakeCache{m: map[string]store.Server{
		"mp-srv":  {ID: "mp-srv", Type: "FABRIC", State: "install_failed", ModpackPlatform: "MODRINTH", AccountID: "a"},
		"hib-srv": {ID: "hib-srv", Type: "PAPER", State: "hibernated", AccountID: "a"},
	}}
	ir := &installRouter{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, ir)

	_, err := svc.RetryInstall(ctx, &pb.RetryInstallRequest{Id: "mp-srv"})
	if err != nil {
		t.Fatalf("retry install: %v", err)
	}
	if len(ir.began) != 1 || ir.began[0] != "mp-srv" {
		t.Fatalf("BeginInstall not called: began=%v", ir.began)
	}

	// seed hibernated non-modpack server -> FailedPrecondition
	_, err = svc.RetryInstall(ctx, &pb.RetryInstallRequest{Id: "hib-srv"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("non-modpack retry: want FailedPrecondition, got %v", err)
	}

	// concurrent retry: router already busy -> Aborted
	busyRouter := &installRouter{busy: true}
	svcBusy := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, busyRouter)
	_, err = svcBusy.RetryInstall(ctx, &pb.RetryInstallRequest{Id: "mp-srv"})
	if status.Code(err) != codes.Aborted {
		t.Fatalf("concurrent retry: want Aborted, got %v", err)
	}
	if len(busyRouter.began) != 0 {
		t.Fatalf("concurrent retry: BeginInstall should not have recorded a call, got %v", busyRouter.began)
	}
}

func TestRemoveUploadModDeletesFile(t *testing.T) {
	ctx := ownerCtx("a")

	dfr := &deleteFileRouter{}
	fm := newFakeMods()
	fc := &fakeCache{m: map[string]store.Server{
		"p1": {ID: "p1", Type: "PAPER", State: "hibernated", AccountID: "a"},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, dfr)

	// Seed an upload mod row directly (AddServerMod rejects "upload" source).
	if err := fm.UpsertServerMod(ctx, store.ServerMod{ServerID: "p1", Source: "upload", ProjectID: "plugins/Foo.jar", Name: "Foo.jar"}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.RemoveServerMod(ctx, &pb.RemoveServerModRequest{Id: "p1", Source: "upload", ProjectId: "plugins/Foo.jar"}); err != nil {
		t.Fatalf("RemoveServerMod: %v", err)
	}
	if len(dfr.deleted) != 1 || dfr.deleted[0] != "plugins/Foo.jar" {
		t.Fatalf("deleted = %v, want [plugins/Foo.jar]", dfr.deleted)
	}
	if len(fm.mods["p1"]) != 0 {
		t.Fatalf("row not removed: %v", fm.mods["p1"])
	}
}

func TestCreateServerModpackStoresMCVersion(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 4096, AccountId: "a",
		ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "v1",
		Version: "client-sent-ignored",
	})
	if err != nil {
		t.Fatalf("create modpack: %v", err)
	}
	if got := fc.m["s1"].Version; got != "1.20.6" {
		t.Fatalf("stored Version = %q, want 1.20.6 (pack MC version from ResolveModpack)", got)
	}
}

func TestCreateServerPersistsProperties(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "h", Container: "mc_s1", RamMb: 4096, AccountId: "a", Type: "PAPER",
		Properties: map[string]string{"level-type": "DEFAULT", "generator-settings": `{"Topography-Preset":"Sky Factory 4"}`},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	got := fc.m["s1"].Properties
	if got["level-type"] != "DEFAULT" || got["generator-settings"] != `{"Topography-Preset":"Sky Factory 4"}` {
		t.Fatalf("properties not persisted: %#v", got)
	}
	_, err = svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s2", Hostname: "h2", Container: "mc_s2", RamMb: 4096, AccountId: "a", Type: "PAPER",
		Properties: map[string]string{"level-type": "a\nb"},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid property: want InvalidArgument, got %v", err)
	}
}

// Ensure installRouter and deleteFileRouter satisfy RouterPort.
var _ RouterPort = (*installRouter)(nil)

// compatCatalog is a fakeCatalog whose installability answer is scripted.
type compatCatalog struct {
	fakeCatalog
	err   error
	calls []string // "<platform>|<ref>|<type>|<mc>"
	// deadline is whatever the caller's context carried when the check ran, so a
	// test can assert the gate is time-bounded rather than trusting the caller.
	deadline time.Time
	hadDDL   bool
}

func (f *compatCatalog) ProjectInstallable(ctx context.Context, platform, ref, serverType, mcVersion string) error {
	f.calls = append(f.calls, platform+"|"+ref+"|"+serverType+"|"+mcVersion)
	f.deadline, f.hadDDL = ctx.Deadline()
	return f.err
}

func compatSvc(t *testing.T, cat Catalog, srv store.Server) *Service {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{srv.ID: srv}}
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, newFakeMods(), &fakeBackupStore{}, cat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

// The sprucesmp incident: a Modrinth project with no Paper build reached
// MODRINTH_PROJECTS and itzg aborted container init (exit 2, before Java). The
// add must be refused instead, and the row must NOT be written.
func TestAddServerModRefusesIncompatibleProject(t *testing.T) {
	cat := &compatCatalog{err: catalog.ErrIncompatible}
	svc := compatSvc(t, cat, store.Server{ID: "p1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p1", Source: "modrinth", ProjectId: "spark", Name: "Spark"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "p1")
	if len(mods) != 0 {
		t.Fatalf("refused mod must not be persisted, got %+v", mods)
	}
	if len(cat.calls) != 1 || cat.calls[0] != "modrinth|spark|PAPER|1.21.11" {
		t.Fatalf("catalog calls = %v", cat.calls)
	}
}

// The slatesmp incident (2026-08-23). Emotecraft, Typewriter, ClearLag++ and
// Geyser all HAVE 1.21.11 paper builds, so the existence check passed them; all
// four are beta-only, so itzg aborted init with "matched versionType=release" —
// the same exit 2 the gate above exists to prevent, on a paying customer's
// server. The refusal must not reuse the ErrIncompatible sentence: "has no
// build for PAPER 1.21.11" is a false statement about a project with fifteen
// of them, and it sends the customer looking for a build that is already there.
func TestAddServerModRefusesPrereleaseOnlyProject(t *testing.T) {
	cat := &compatCatalog{err: catalog.ErrPrereleaseOnly}
	svc := compatSvc(t, cat, store.Server{ID: "p9", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p9", Source: "modrinth", ProjectId: "emotecraft", Name: "Emotecraft"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	if strings.Contains(msg, "no build for") {
		t.Errorf("pre-release refusal must not claim there is no build: %q", msg)
	}
	if !strings.Contains(msg, "stable") {
		t.Errorf("refusal should say what is missing — a stable build: %q", msg)
	}
	// The way out is choosing a version, which the panel offers when it sees
	// prereleaseOnlyMarker (ModsManager.tsx PRERELEASE_ONLY_MARKER) — so the
	// marker is a contract with the panel, not wording.
	if !strings.Contains(msg, prereleaseOnlyMarker) {
		t.Errorf("refusal lost the marker the panel keys its version picker on: %q", msg)
	}
	if !strings.Contains(msg, "choose a specific version") {
		t.Errorf("refusal should name the way out: %q", msg)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "p9")
	if len(mods) != 0 {
		t.Fatalf("refused mod must not be persisted, got %+v", mods)
	}
}

// Pinning a version is the documented way out of the refusal above, and itzg
// honours an explicit `project:version` regardless of its type. Refusing a
// pinned pre-release would make the suggestion we hand the customer a lie.
func TestAddServerModAllowsPrereleaseOnlyProjectWhenVersionPinned(t *testing.T) {
	cat := &compatCatalog{err: catalog.ErrPrereleaseOnly}
	cat.versions = []catalog.ModVersion{{ID: "b1", Number: "2.0-beta", Type: "beta"}}
	svc := compatSvc(t, cat, store.Server{ID: "p10", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
		Id: "p10", Source: "modrinth", ProjectId: "emotecraft", Name: "Emotecraft", VersionSpec: "b1",
	}); err != nil {
		t.Fatalf("pinned pre-release rejected: %v", err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "p10")
	if len(mods) != 1 || mods[0].VersionSpec != "b1" {
		t.Fatalf("mods = %+v", mods)
	}
}

// Regression: the very same project IS installable on FABRIC, and a live paying
// server (ashsmp) runs it. A gate that blocks this is worse than no gate.
func TestAddServerModAllowsProjectCompatibleWithThisLoader(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "f1", AccountID: "a", Type: "FABRIC", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "f1", Source: "modrinth", ProjectId: "spark", Name: "Spark"}); err != nil {
		t.Fatalf("compatible mod rejected: %v", err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "f1")
	if len(mods) != 1 || mods[0].ProjectID != "spark" {
		t.Fatalf("mods = %+v", mods)
	}
}

// The add-time gate already asked the catalog; throwing that answer away and
// making the revalidator re-earn it would waste the one call we definitely
// made. A row that reached the store passed the gate, so its verdict is "ok" —
// including a pinned pre-release, which itzg installs by exact version.
func TestAddServerModStampsOkVerdict(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "v1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
		Id: "v1", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "v1")
	if len(mods) != 1 {
		t.Fatalf("mods = %+v", mods)
	}
	if mods[0].InstallState != store.ModStateOK {
		t.Fatalf("install_state = %q, want %q", mods[0].InstallState, store.ModStateOK)
	}
}

// LATEST is a sentinel the compatibility gate cannot model (catalog.Checkable
// returns false for it), so the catalog is never asked — and a server can
// carry this version in production, since validMCVersion accepts it from a
// public-API caller. Stamping "ok" here would record a verdict nobody earned:
// the panel would show a bogus "checked <timestamp>", and the revalidator
// (which orders checked_at ASC NULLS FIRST) would push this row BEHIND rows
// that are honestly still unchecked — exactly backwards.
func TestAddServerModDoesNotStampWhenTheCatalogWasNotAsked(t *testing.T) {
	cat := &compatCatalog{err: catalog.ErrIncompatible} // would refuse if consulted
	svc := compatSvc(t, cat, store.Server{ID: "v2", AccountID: "a", Type: "PAPER", Version: "LATEST", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
		Id: "v2", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "v2")
	if len(mods) != 1 {
		t.Fatalf("mods = %+v", mods)
	}
	if mods[0].InstallState != "" {
		t.Fatalf("install_state = %q, want empty (never checked)", mods[0].InstallState)
	}
	if mods[0].CheckedAt != nil {
		t.Fatalf("checked_at = %v, want nil (never checked)", mods[0].CheckedAt)
	}
}

// Fail-closed: an unreachable upstream is not permission to add. It is also not
// FailedPrecondition — the client should retry, so it must be Unavailable.
func TestAddServerModRefusesWhenUpstreamCannotAnswer(t *testing.T) {
	cat := &compatCatalog{err: errors.New("modrinth /v2/project/x/version: status 500")}
	svc := compatSvc(t, cat, store.Server{ID: "p2", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p2", Source: "modrinth", ProjectId: "worldedit"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v (%v)", status.Code(err), err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "p2")
	if len(mods) != 0 {
		t.Fatalf("unverified mod must not be persisted, got %+v", mods)
	}
}

// A wrong-KIND refusal is a different sentence from a wrong-VERSION refusal.
// "spark has no build for PAPER 1.21.11" is false when the project is simply a
// mod (or a modpack, CF class 4471) offered to a server that takes plugins: it
// may have that very build. Both are FailedPrecondition — an actionable
// refusal, not something a retry fixes — but the customer's next move differs.
func TestAddServerModNamesWrongProjectKind(t *testing.T) {
	cat := &compatCatalog{fakeCatalog: fakeCatalog{cfEnabled: true}, err: catalog.ErrWrongProjectKind}
	svc := compatSvc(t, cat, store.Server{ID: "p3", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p3", Source: "curseforge", ProjectId: "238222"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	if strings.Contains(msg, "no build for") {
		t.Errorf("wrong-kind refusal must not claim there is no build: %q", msg)
	}
	if !strings.Contains(msg, "plugin") {
		t.Errorf("wrong-kind refusal on a PAPER server should name what this server installs: %q", msg)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "p3")
	if len(mods) != 0 {
		t.Fatalf("refused mod must not be persisted, got %+v", mods)
	}
}

// slatesmp, 2026-08-23: a paying customer's server filled up with 77 plugins he
// says he never installed, and we could not tell him who added them or when —
// mods.remove was audited, mods.add was not. A destructive action being on the
// record while the action that broke the server is invisible is the wrong half
// to have. Detail carries source AND project id for the same reason
// RemoveServerMod's does: the id alone does not say which rail it came from.
func TestAddServerModIsAudited(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "p11", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p11", Source: "modrinth", ProjectId: "chunky", Name: "Chunky"}); err != nil {
		t.Fatal(err)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(as.inserted))
	}
	e := as.inserted[0]
	if e.Action != "mods.add" {
		t.Errorf("action = %q, want mods.add", e.Action)
	}
	if e.ServerID != "p11" {
		t.Errorf("server = %q, want p11", e.ServerID)
	}
	if !strings.Contains(e.Detail, "chunky") || !strings.Contains(e.Detail, "modrinth") {
		t.Errorf("detail = %q, want it to name the source and the project", e.Detail)
	}
}

// A refused add must leave no audit row either: the row is the record of a
// change, and nothing changed. Auditing the attempt would make the timeline
// claim a plugin was installed when the customer's list never grew.
func TestAddServerModRefusalIsNotAudited(t *testing.T) {
	cat := &compatCatalog{err: catalog.ErrPrereleaseOnly}
	svc := compatSvc(t, cat, store.Server{ID: "p12", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p12", Source: "modrinth", ProjectId: "emotecraft"}); err == nil {
		t.Fatal("want refusal")
	}
	if len(as.inserted) != 0 {
		t.Fatalf("refused add must not be audited, got %+v", as.inserted)
	}
}

// slatesmp again: bedrock_crossplay=t already installs Geyser and Floodgate from
// GeyserMC's own downloads (provision.BuildEnv PLUGINS), and the customer added
// Modrinth's Geyser on top. That row is both a duplicate jar AND fatal — every
// Geyser build on Modrinth is beta, so it aborts init. Migration 0055 deleted
// the slug forms ('geyser','floodgate') and never saw the project-id form the
// panel actually writes, so the id must be refused by name here.
func TestAddServerModRefusesCrossplayPluginsWhenCrossplayIsOn(t *testing.T) {
	for _, ref := range []string{"geyser", "floodgate", "wKkoqHrH", "bWrNNfkb"} {
		t.Run(ref, func(t *testing.T) {
			cat := &compatCatalog{err: nil}
			svc := compatSvc(t, cat, store.Server{
				ID: "x1", AccountID: "a", Type: "PAPER", Version: "1.21.11",
				State: "hibernated", BedrockCrossplay: true,
			})
			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "x1", Source: "modrinth", ProjectId: ref})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
			}
			if msg := status.Convert(err).Message(); !strings.Contains(msg, "crossplay") {
				t.Errorf("refusal should name the feature that already installs it: %q", msg)
			}
			mods, _ := svc.mods.ListServerMods(context.Background(), "x1")
			if len(mods) != 0 {
				t.Fatalf("refused mod must not be persisted, got %+v", mods)
			}
		})
	}
}

// The guard is scoped to servers that actually get the bundle. With crossplay
// off there is no duplicate to prevent, and refusing would block a legitimate
// add — the same asymmetry that made the wrong-KIND refusal its own sentence.
func TestAddServerModAllowsCrossplayPluginsWhenCrossplayIsOff(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "x2", AccountID: "a", Type: "FABRIC", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "x2", Source: "modrinth", ProjectId: "floodgate"}); err != nil {
		t.Fatalf("crossplay off: want installable, got %v", err)
	}
}

// A CurseForge slug is refused because WE only resolve numeric CF ids — not
// because CurseForge lacks the project. The message must say the true one.
func TestAddServerModAsksForNumericCurseForgeID(t *testing.T) {
	cat := &compatCatalog{fakeCatalog: fakeCatalog{cfEnabled: true}, err: catalog.ErrCFNumericIDRequired}
	svc := compatSvc(t, cat, store.Server{ID: "p4", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p4", Source: "curseforge", ProjectId: "luckperms"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	if strings.Contains(msg, "not found") {
		t.Errorf("must not claim the project was not found — we never searched its class: %q", msg)
	}
	if !strings.Contains(msg, "numeric") {
		t.Errorf("refusal should name what we require (the numeric id): %q", msg)
	}
}

// ErrNotFound is a missing project, and NotFound is the code for that — the
// same one catalogErr uses a few lines below for the identical condition.
func TestAddServerModMapsNotFoundToNotFound(t *testing.T) {
	cat := &compatCatalog{err: catalog.ErrNotFound}
	svc := compatSvc(t, cat, store.Server{ID: "p5", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p5", Source: "modrinth", ProjectId: "nosuchthing"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound, got %v (%v)", status.Code(err), err)
	}
}

// The CF rail makes two sequential upstream calls — GET /v1/mods/<id> for the
// class, then GET /v1/mods/<id>/files — each capped at 10s by the catalog's own
// HTTP client. That is 20s worst case: exactly the whole budget the panel gives
// this action (web/lib/api.ts DEFAULT_TIMEOUT_MS), leaving nothing for an
// honest refusal to travel back in. Unbounded, a slow upstream gives the
// customer a bare panel timeout instead of the gate's "couldn't check right
// now". The gate carries its own, shorter deadline.
//
// The bound is measured against a timestamp taken AFTER the call, never before
// it: `deadline - before` is `modCompatCheckTimeout + δ`, where δ is whatever
// elapsed between the two, so `> modCompatCheckTimeout` had zero margin by
// construction — it survived here only because Windows' coarse monotonic clock
// measures δ as 0, and would fail on every Linux CI run. `deadline - after` is
// strictly less than the constant at any clock resolution, because the deadline
// was set before `after` was read.
func TestAddServerModBoundsTheCompatCheck(t *testing.T) {
	cat := &compatCatalog{fakeCatalog: fakeCatalog{cfEnabled: true}}
	svc := compatSvc(t, cat, store.Server{ID: "p6", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "p6", Source: "curseforge", ProjectId: "31043"}); err != nil {
		t.Fatalf("installable mod rejected: %v", err)
	}
	after := time.Now()
	if !cat.hadDDL {
		t.Fatal("compat check ran on a context with no deadline — a slow upstream would outlive the panel's own timeout")
	}
	if budget := cat.deadline.Sub(after); budget > modCompatCheckTimeout {
		t.Fatalf("compat check budget = %v, want <= %v", budget, modCompatCheckTimeout)
	}
	// The assertion above moves with the constant, so on its own it cannot catch
	// the constant being raised — it would only catch a wrapper that used some
	// larger literal. This one does not move: the panel's own budget for the
	// whole action is 20s (web/lib/api.ts DEFAULT_TIMEOUT_MS), and a gate
	// deadline at or past it leaves nothing for the refusal to travel back in,
	// which is the entire reason the wrapper exists.
	const panelActionBudget = 20 * time.Second
	if modCompatCheckTimeout >= panelActionBudget {
		t.Fatalf("modCompatCheckTimeout = %v, want strictly inside the panel's %v budget for the whole action", modCompatCheckTimeout, panelActionBudget)
	}
}

// What the gate cannot model, it does not touch: no target version. (Cores
// with no loader mapping — PUMPKIN, VELOCITY — no longer reach the gate at
// all: nothing installs a catalog row there, so the add is refused up front.
// TestCatalogAddRefusedOnProxy.)
func TestAddServerModSkipsCheckWhenNotModellable(t *testing.T) {
	for _, srv := range []store.Server{
		{ID: "x1", AccountID: "a", Type: "PAPER", Version: "", State: "hibernated"},
		{ID: "x2", AccountID: "a", Type: "PAPER", Version: "LATEST", State: "hibernated"},
	} {
		cat := &compatCatalog{err: catalog.ErrIncompatible} // would refuse if consulted
		svc := compatSvc(t, cat, srv)
		if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: srv.ID, Source: "modrinth", ProjectId: "sodium"}); err != nil {
			t.Fatalf("%s: unmodellable server must skip the gate, got %v", srv.ID, err)
		}
		if len(cat.calls) != 0 {
			t.Fatalf("%s: catalog must not be consulted, calls = %v", srv.ID, cat.calls)
		}
	}
}

// cnt-12. provision.BuildEnv hands a profiled type (VELOCITY, PUMPKIN) to
// proxyEnv, whose env is TYPE, MEMORY and the profile's pins — no
// MODRINTH_PROJECTS, no CURSEFORGE_FILES. A catalog row on such a server was
// written, shown as waiting for the next start, and never installed by any
// start. The add has to say so before writing anything, and the catalog is not
// worth asking: its answer could not change the outcome.
func TestCatalogAddRefusedOnProxy(t *testing.T) {
	for _, tc := range []struct {
		typ, label string
		// Velocity loads plugins/ and takes an uploaded jar
		// (provision.ModUploadDir); Pumpkin takes neither, so pointing its
		// owner at Upload would send them into a second refusal.
		upload bool
	}{
		{"VELOCITY", "Velocity", true},
		{"PUMPKIN", "Pumpkin", false},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			cat := &compatCatalog{}
			svc := compatSvc(t, cat, store.Server{ID: "px", AccountID: "a", Type: tc.typ, Version: "1.21.11", State: "hibernated"})

			_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "px", Source: "modrinth", ProjectId: "hXiIvTyT", Name: "EssentialsX"})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
			}
			msg := status.Convert(err).Message()
			if !strings.Contains(msg, tc.label) {
				t.Errorf("refusal should name the server type (%s): %q", tc.label, msg)
			}
			if got := strings.Contains(strings.ToLower(msg), "upload"); got != tc.upload {
				t.Errorf("mentions upload = %v, want %v: %q", got, tc.upload, msg)
			}
			if mods, _ := svc.mods.ListServerMods(context.Background(), "px"); len(mods) != 0 {
				t.Fatalf("a row nothing will ever install must not be written, got %+v", mods)
			}
			if len(cat.calls) != 0 {
				t.Errorf("catalog consulted for an add that cannot land: %v", cat.calls)
			}
		})
	}
}

// tri-02. An agent node starts a server — wake-on-join included — from the
// spec it holds in memory, and that spec carries the mods list
// (cmd/controlplane agentModsLister). A mods change written only to the
// database stayed invisible to the agent until something else pushed that
// server's spec, so a sleeping server woke with the list it had before the
// change. Both writes push; a refused add wrote nothing and pushes nothing.
func TestModsChangeRepushesSpec(t *testing.T) {
	cat := &compatCatalog{}
	svc := compatSvc(t, cat, store.Server{ID: "rp", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	fc := svc.cache.(*fakeCache)

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "rp", Source: "modrinth", ProjectId: "chunky", Name: "Chunky"}); err != nil {
		t.Fatal(err)
	}
	if len(fc.repushed) != 1 || fc.repushed[0] != "rp" {
		t.Fatalf("after add: repushed = %v, want [rp]", fc.repushed)
	}

	if _, err := svc.RemoveServerMod(ownerCtx("a"), &pb.RemoveServerModRequest{Id: "rp", Source: "modrinth", ProjectId: "chunky"}); err != nil {
		t.Fatal(err)
	}
	if len(fc.repushed) != 2 || fc.repushed[1] != "rp" {
		t.Fatalf("after remove: repushed = %v, want [rp rp]", fc.repushed)
	}

	cat.err = catalog.ErrIncompatible
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "rp", Source: "modrinth", ProjectId: "spark", Name: "spark"}); err == nil {
		t.Fatal("want the incompatible add refused")
	}
	if len(fc.repushed) != 2 {
		t.Fatalf("a refused add pushed a spec: repushed = %v", fc.repushed)
	}
}

// A server row that predates the Paper default carries Type "" — BuildEnv
// installs it as PAPER, MODRINTH_PROJECTS included, so the proxy refusal must
// not catch it.
func TestCatalogAddAllowedOnUntypedServer(t *testing.T) {
	cat := &compatCatalog{}
	svc := compatSvc(t, cat, store.Server{ID: "legacy", AccountID: "a", Type: "", Version: "1.21.11", State: "hibernated"})
	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "legacy", Source: "modrinth", ProjectId: "chunky", Name: "Chunky"}); err != nil {
		t.Fatalf("untyped (Paper-default) server: %v", err)
	}
}

// used_here rides on browse only, and only for ids the store actually reported.
// The negative half matters as much as the positive: a badge on everything is
// the same lie as a badge on nothing.
func TestBrowseProjectsStampsUsedHere(t *testing.T) {
	ctx := context.Background()
	fcat := &fakeCatalog{browseHits: []catalog.Project{
		{Platform: "MODRINTH", ID: "chunky", Name: "Chunky"},
		{Platform: "MODRINTH", ID: "obscure", Name: "Obscure"},
	}}
	fm := newFakeMods()
	fm.popular = []string{"chunky"}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, fcat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	res, err := svc.BrowseProjects(ctx, &pb.BrowseProjectsRequest{
		Category: "worldgen", Platform: "MODRINTH", ServerType: "PAPER", McVersion: "1.21.11",
	})
	if err != nil {
		t.Fatal(err)
	}
	// The four fields are distinct strings on purpose: a swap at the call site
	// (e.g. category/platform) would compile and pass every assertion below,
	// but land in the wrong position here.
	if want := []string{"worldgen|MODRINTH|PAPER|1.21.11"}; len(fcat.browseCalls) != 1 || fcat.browseCalls[0] != want[0] {
		t.Fatalf("catalog.BrowseProjects call = %v, want %v", fcat.browseCalls, want)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("hits = %d, want 2", len(res.Hits))
	}
	if !res.Hits[0].UsedHere {
		t.Fatal("chunky: want used_here true")
	}
	if res.Hits[1].UsedHere {
		t.Fatal("obscure: want used_here false")
	}
}

// The common state on a small fleet: nobody clears the threshold. Every badge
// must be off, and browse must still answer.
func TestBrowseProjectsWithEmptyPopularSet(t *testing.T) {
	ctx := context.Background()
	fcat := &fakeCatalog{browseHits: []catalog.Project{{Platform: "MODRINTH", ID: "chunky", Name: "Chunky"}}}
	fm := newFakeMods() // popular stays nil
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, fcat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	res, err := svc.BrowseProjects(ctx, &pb.BrowseProjectsRequest{
		Platform: "MODRINTH", ServerType: "PAPER", McVersion: "1.21.11",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].UsedHere {
		t.Fatalf("want one hit with used_here false, got %+v", res.Hits)
	}
}

// SearchProjects must be untouched by this change — it is the path that already
// survived an upstream incident.
func TestSearchProjectsLeavesUsedHereFalse(t *testing.T) {
	ctx := context.Background()
	fcat := &fakeCatalog{searchHits: []catalog.Project{{Platform: "MODRINTH", ID: "chunky", Name: "Chunky"}}}
	fm := newFakeMods()
	fm.popular = []string{"chunky"}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, fcat, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	res, err := svc.SearchProjects(ctx, &pb.SearchProjectsRequest{
		Query: "chunky", Platform: "MODRINTH", ServerType: "PAPER", McVersion: "1.21.11",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].UsedHere {
		t.Fatalf("search must not stamp used_here, got %+v", res.Hits)
	}
}

// The verdict is version-specific: a plugin with a stable build for 1.21.11 may
// publish only pre-releases for the next version. The version change had
// no catalog reference at all, so a version change carried every stale verdict
// forward — the exact hole this task closes. Re-checking synchronously would
// put N upstream calls inside the RPC and let a slow Modrinth fail a version
// change, so the verdicts are dropped and the revalidator re-earns them.
func TestUpdateServerVersionInvalidatesModVerdicts(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "vv1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	other := store.Server{ID: "vv2", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"}
	svc.cache.(*fakeCache).m["vv2"] = other

	for _, id := range []string{"vv1", "vv2"} {
		if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
			Id: id, Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{
		Id: "vv1", Type: "PAPER", Version: "1.21.12",
	}); err != nil {
		t.Fatal(err)
	}

	mine, _ := svc.mods.ListServerMods(context.Background(), "vv1")
	if len(mine) != 1 || mine[0].InstallState != "" || mine[0].CheckedAt != nil {
		t.Fatalf("verdict survived a version change: %+v", mine)
	}
	theirs, _ := svc.mods.ListServerMods(context.Background(), "vv2")
	if len(theirs) != 1 || theirs[0].InstallState != store.ModStateOK {
		t.Fatalf("another server's verdicts must not be touched: %+v", theirs)
	}
}

// The guard is an OR of two conditions (type changed, version changed). A
// test suite that only varies the version would let a future edit narrow the
// guard to version-only pass every existing test while silently breaking the
// type-only branch — a PAPER->FABRIC retype would then leave verdicts on the
// row that were earned against a loader the server no longer runs. This
// proves that branch independently of the version branch.
func TestUpdateServerVersionInvalidatesModVerdictsOnTypeChange(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "tt1", AccountID: "a", Type: "PAPER", Version: "1.21.11", RamMB: 4096, State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
		Id: "tt1", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{
		Id: "tt1", Type: "FABRIC", Version: "1.21.11",
	}); err != nil {
		t.Fatal(err)
	}

	mods, _ := svc.mods.ListServerMods(context.Background(), "tt1")
	if len(mods) != 1 || mods[0].InstallState != "" || mods[0].CheckedAt != nil {
		t.Fatalf("verdict survived a type-only change (PAPER->FABRIC): %+v", mods)
	}
}

// A true no-op — the same type AND version resubmitted — must NOT throw away
// a verdict the revalidator would then have to re-earn for nothing. Seeds a
// verdict first so the assertion can actually fail (an unseeded fake would
// pass this vacuously).
func TestUpdateServerVersionNoOpDoesNotInvalidateModVerdicts(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "nn1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
		Id: "nn1", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{
		Id: "nn1", Type: "PAPER", Version: "1.21.11",
	}); err != nil {
		t.Fatal(err)
	}

	mods, _ := svc.mods.ListServerMods(context.Background(), "nn1")
	if len(mods) != 1 || mods[0].InstallState != store.ModStateOK || mods[0].CheckedAt == nil {
		t.Fatalf("no-op resubmit cleared a verdict it should not have touched: %+v", mods)
	}
}

// The spec requires the one server whose verdicts a version change just
// invalidated to be revalidated at once, not left for up to an hour until the
// periodic sweep gets to it. applyServerVersion can't import
// internal/modcheck directly (it would need to import internal/api to reach
// Service, an import cycle) — it fires an optional callback instead, wired
// from main.go to an async modcheck.SweepServer. This test only proves the
// hook fires with the right id when invalidation actually removed something;
// main.go's wiring of the callback itself is out of this package's reach.
func TestUpdateServerVersionTriggersImmediateRevalidationHook(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "hv1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
		Id: "hv1", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}

	var gotID string
	var calls int
	svc.SetOnModVerdictsInvalidated(func(id string) { gotID = id; calls++ })

	if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{
		Id: "hv1", Type: "PAPER", Version: "1.21.12",
	}); err != nil {
		t.Fatal(err)
	}

	if calls != 1 || gotID != "hv1" {
		t.Fatalf("onModVerdictsInvalidated called %d time(s) with id %q, want exactly 1 call with hv1", calls, gotID)
	}
}

// A no-op resubmit invalidates nothing (TestUpdateServerVersionNoOpDoesNotInvalidateModVerdicts),
// so there is nothing for SweepServer to re-earn — the hook must not fire and
// spend an unpaced catalog round-trip for no reason.
func TestUpdateServerVersionNoOpDoesNotTriggerRevalidationHook(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "hv2", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{
		Id: "hv2", Source: "modrinth", ProjectId: "chunky", Name: "Chunky",
	}); err != nil {
		t.Fatal(err)
	}

	calls := 0
	svc.SetOnModVerdictsInvalidated(func(string) { calls++ })

	if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{
		Id: "hv2", Type: "PAPER", Version: "1.21.11",
	}); err != nil {
		t.Fatal(err)
	}

	if calls != 0 {
		t.Fatalf("onModVerdictsInvalidated called %d time(s), want 0 on a no-op version resubmit", calls)
	}
}

// The hook must not fire when s.mods is nil (never wired in tests that
// construct a Service for unrelated RPCs) — the whole invalidation block is
// skipped in that case, so the callback must not be reached either.
func TestUpdateServerVersionNoModsPortDoesNotTriggerRevalidationHook(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"hv3": {ID: "hv3", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	calls := 0
	svc.SetOnModVerdictsInvalidated(func(string) { calls++ })

	if _, err := svc.UpdateServerVersion(ownerCtx("a"), &pb.UpdateServerVersionRequest{
		Id: "hv3", Type: "PAPER", Version: "1.21.12",
	}); err != nil {
		t.Fatal(err)
	}

	if calls != 0 {
		t.Fatalf("onModVerdictsInvalidated called %d time(s), want 0 when s.mods is nil", calls)
	}
}

// ListServerMods must return an install-fatal entry, not just an OK one: the
// slatesmp incident (2026-08-23) happened because the plugin killing the
// server was the one absent from plugins/, so the owner concluded it was not
// installed — hiding it from this list too would make that trap permanent.
func TestListServerModsReturnsFatalEntriesSoTheOwnerCanRemoveThem(t *testing.T) {
	fm := newFakeMods()
	fm.mods["fatal-srv"] = []store.ServerMod{
		{ServerID: "fatal-srv", Source: "modrinth", ProjectID: "chunky", Name: "Chunky", InstallState: store.ModStateOK},
		{ServerID: "fatal-srv", Source: "modrinth", ProjectID: "emotecraft", Name: "Emotecraft", InstallState: store.ModStatePrereleaseOnly},
	}
	fc := &fakeCache{m: map[string]store.Server{
		"fatal-srv": {ID: "fatal-srv", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{}, &fakeCatalog{}, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	res, err := svc.ListServerMods(ownerCtx("a"), &pb.ListServerModsRequest{Id: "fatal-srv"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Mods) != 2 {
		t.Fatalf("Mods = %+v, want both the ok and the fatal entry", res.Mods)
	}
	var sawFatal bool
	for _, m := range res.Mods {
		if m.ProjectId == "emotecraft" {
			sawFatal = true
		}
	}
	if !sawFatal {
		t.Fatalf("Mods = %+v, must include the fatal entry (emotecraft) by project id — an owner cannot remove what they cannot see", res.Mods)
	}
}

// A skipped entry must stay visible with its reason: the owner cannot remove
// what the panel does not show, and "it isn't in the plugins folder" is exactly
// how this incident stayed alive for a day.
func TestListServerModsExposesVerdict(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "p1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	when := time.Unix(1756000000, 0)
	svc.mods.(*fakeMods).mods["p1"] = []store.ServerMod{{
		ServerID: "p1", Source: "modrinth", ProjectID: "emotecraft", Name: "Emotecraft",
		InstallState: store.ModStatePrereleaseOnly, CheckedAt: &when,
	}}

	res, err := svc.ListServerMods(ownerCtx("a"), &pb.ListServerModsRequest{Id: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Mods) != 1 {
		t.Fatalf("mods = %+v", res.Mods)
	}
	if res.Mods[0].InstallState != store.ModStatePrereleaseOnly {
		t.Errorf("install_state = %q", res.Mods[0].InstallState)
	}
	if res.Mods[0].CheckedAtUnix != when.Unix() {
		t.Errorf("checked_at_unix = %d, want %d", res.Mods[0].CheckedAtUnix, when.Unix())
	}
}

// A never-checked entry must round-trip as 0, not as some other sentinel,
// since the panel's mapper treats 0 as "never" and anything else as a real
// unix timestamp — see web/lib/api.ts's listServerMods.
func TestListServerModsNeverCheckedIsZero(t *testing.T) {
	cat := &compatCatalog{err: nil}
	svc := compatSvc(t, cat, store.Server{ID: "p2", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	svc.mods.(*fakeMods).mods["p2"] = []store.ServerMod{{
		ServerID: "p2", Source: "modrinth", ProjectID: "sodium", Name: "Sodium",
	}}

	res, err := svc.ListServerMods(ownerCtx("a"), &pb.ListServerModsRequest{Id: "p2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Mods) != 1 {
		t.Fatalf("mods = %+v", res.Mods)
	}
	if res.Mods[0].InstallState != "" {
		t.Errorf("install_state = %q, want empty", res.Mods[0].InstallState)
	}
	if res.Mods[0].CheckedAtUnix != 0 {
		t.Errorf("checked_at_unix = %d, want 0", res.Mods[0].CheckedAtUnix)
	}
}

// aliasCatalog scripts the project-identity lookup that catches one project
// added twice under two names.
type aliasCatalog struct {
	compatCatalog
	ident      catalog.ProjectIdentity
	identErr   error
	identCalls []string // "<platform>|<ref>"
}

func (f *aliasCatalog) ProjectAliases(_ context.Context, platform, ref string) (catalog.ProjectIdentity, error) {
	f.identCalls = append(f.identCalls, platform+"|"+ref)
	return f.ident, f.identErr
}

// multiverse is the identity Modrinth returns for Multiverse-Core under either
// of its two names.
var multiverse = catalog.ProjectIdentity{ID: "3wmN97b8", Slug: "multiverse-core"}

func aliasSvc(t *testing.T, cat *aliasCatalog, installed ...store.ServerMod) *Service {
	t.Helper()
	svc := compatSvc(t, cat, store.Server{ID: "ph", AccountID: "a", Type: "PAPER", Version: "26.2", State: "hibernated"})
	svc.mods.(*fakeMods).mods["ph"] = installed
	return svc
}

// yew-smp, 2026-08-28 — the incident this gate exists for. Multiverse-Core
// was added by project id (3wmN97b8) at 16:29:33 and again by slug
// (multiverse-core) at 16:35:23. Both refs are real, both resolve, and both
// passed the compatibility gate, so both rows rode into MODRINTH_PROJECTS.
// itzg's bulk lookup then asked Modrinth for 13 refs and got 12 projects back —
// Modrinth answers for the same project once — and its not-found bookkeeping
// (ModrinthApiClient.bulkGetProjects: strike the slug off first, the id only
// if the slug missed) never struck 3wmN97b8 off. Result:
// "Project(s) could not be located: [3wmN97b8]", exit 2, before Java. A server
// 35 minutes old could not start again until a row was deleted by hand.
//
// Note WHICH id itzg names: the one that is fine. The entry that broke the boot
// is the other one, so the error does not point at the culprit — which is why
// the duplicate must never reach the manifest in the first place.
func TestAddServerModRefusesSameProjectUnderItsOtherName(t *testing.T) {
	cat := &aliasCatalog{ident: multiverse}
	svc := aliasSvc(t, cat, store.ServerMod{ServerID: "ph", Source: "modrinth", ProjectID: "3wmN97b8", Name: "Multiverse-Core"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "multiverse-core", Name: "Multiverse-Core"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	msg := status.Convert(err).Message()
	for _, want := range []string{"multiverse-core", "3wmN97b8", "already installed"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q must name %q — the customer has to know which row is already there", msg, want)
		}
	}
	// The refusal is about identity, not about builds: Multiverse-Core has a
	// perfectly good 26.2 build, and saying otherwise sends the customer
	// hunting for one that is on the page in front of them.
	if strings.Contains(msg, "no build") {
		t.Errorf("duplicate refusal must not claim there is no build: %q", msg)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "ph")
	if len(mods) != 1 {
		t.Fatalf("duplicate must not be persisted, got %+v", mods)
	}
}

// The same collision in the other order — slug installed, id added. itzg breaks
// on it identically, and a gate that only looked one way would leave half the
// bug in place.
func TestAddServerModRefusesSameProjectWhenTheSlugCameFirst(t *testing.T) {
	cat := &aliasCatalog{ident: multiverse}
	svc := aliasSvc(t, cat, store.ServerMod{ServerID: "ph", Source: "modrinth", ProjectID: "multiverse-core", Name: "Multiverse-Core"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "3wmN97b8", Name: "Multiverse-Core"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "ph")
	if len(mods) != 1 {
		t.Fatalf("duplicate must not be persisted, got %+v", mods)
	}
}

// Modrinth resolves a slug regardless of case, so a row can carry a spelling
// the canonical identity does not match byte-for-byte. Slugs are compared
// case-insensitively for that reason. Project IDs are NOT: they are
// case-sensitive base62, so two ids differing only in case are two different
// projects, and folding them would refuse a legitimate add with a false claim
// that it is already installed.
func TestAddServerModDuplicateSlugComparisonIgnoresCase(t *testing.T) {
	cat := &aliasCatalog{ident: multiverse}
	svc := aliasSvc(t, cat, store.ServerMod{ServerID: "ph", Source: "modrinth", ProjectID: "Multiverse-Core", Name: "Multiverse-Core"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "3wmN97b8", Name: "Multiverse-Core"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v (%v)", status.Code(err), err)
	}
}

// Re-adding the very same ref is an upsert, not a duplicate: one row, one
// manifest entry, nothing for itzg to trip over. It must stay allowed AND must
// not spend an upstream call proving what a string comparison already settled.
func TestAddServerModReAddingTheSameRefNeedsNoIdentityLookup(t *testing.T) {
	cat := &aliasCatalog{ident: multiverse}
	svc := aliasSvc(t, cat, store.ServerMod{ServerID: "ph", Source: "modrinth", ProjectID: "3wmN97b8", Name: "Multiverse-Core"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "3wmN97b8", Name: "Multiverse-Core"}); err != nil {
		t.Fatalf("re-adding the same ref must succeed: %v", err)
	}
	if len(cat.identCalls) != 0 {
		t.Errorf("identity lookup ran for an exact re-add: %v", cat.identCalls)
	}
}

// A row already on the server under a DIFFERENT source is a different rail with
// its own identifiers: a CurseForge id and a Modrinth slug never collide in
// MODRINTH_PROJECTS, and refusing across rails would block a legitimate add.
func TestAddServerModDuplicateCheckIsPerSource(t *testing.T) {
	cat := &aliasCatalog{ident: multiverse}
	svc := aliasSvc(t, cat, store.ServerMod{ServerID: "ph", Source: "curseforge", ProjectID: "3wmN97b8", Name: "Something Else"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "multiverse-core", Name: "Multiverse-Core"}); err != nil {
		t.Fatalf("cross-source add must succeed: %v", err)
	}
}

// A different project resolves to a different identity and must still install.
func TestAddServerModAllowsADifferentProject(t *testing.T) {
	cat := &aliasCatalog{ident: catalog.ProjectIdentity{ID: "l6YH9Als", Slug: "spark"}}
	svc := aliasSvc(t, cat, store.ServerMod{ServerID: "ph", Source: "modrinth", ProjectID: "3wmN97b8", Name: "Multiverse-Core"})

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "spark", Name: "spark"}); err != nil {
		t.Fatalf("unrelated project must install: %v", err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "ph")
	if len(mods) != 2 {
		t.Fatalf("mods = %+v, want both rows", mods)
	}
}

// Fail-closed, exactly like the compatibility gate above it: an identity we
// could not establish is not evidence of absence, and adding blind is what put
// yew-smp in a crash loop. Refusing costs a retry.
func TestAddServerModFailsClosedWhenIdentityCannotBeResolved(t *testing.T) {
	cat := &aliasCatalog{identErr: errors.New("modrinth 503")}
	svc := aliasSvc(t, cat, store.ServerMod{ServerID: "ph", Source: "modrinth", ProjectID: "3wmN97b8", Name: "Multiverse-Core"})

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "multiverse-core", Name: "Multiverse-Core"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v (%v)", status.Code(err), err)
	}
	mods, _ := svc.mods.ListServerMods(context.Background(), "ph")
	if len(mods) != 1 {
		t.Fatalf("unverified add must not be persisted, got %+v", mods)
	}
}

// The version sentinels switch the COMPATIBILITY gate off (catalog.Checkable is
// false for LATEST/SNAPSHOT: no upstream indexes them), but a duplicate kills
// the boot whatever version the server runs. The identity gate must not ride
// along on Checkable.
func TestAddServerModDuplicateGateRunsOnVersionSentinels(t *testing.T) {
	cat := &aliasCatalog{ident: multiverse}
	svc := compatSvc(t, cat, store.Server{ID: "ph", AccountID: "a", Type: "PAPER", Version: "LATEST", State: "hibernated"})
	svc.mods.(*fakeMods).mods["ph"] = []store.ServerMod{{ServerID: "ph", Source: "modrinth", ProjectID: "3wmN97b8", Name: "Multiverse-Core"}}

	_, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "ph", Source: "modrinth", ProjectId: "multiverse-core", Name: "Multiverse-Core"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition on a LATEST server, got %v (%v)", status.Code(err), err)
	}
}

// CheckServerMod (the AI assistant's pre-check) runs the same gate and writes
// nothing: a refusal is AddServerMod's refusal, a pass leaves no row.
func TestCheckServerModGatesLikeAddAndWritesNothing(t *testing.T) {
	bad := compatSvc(t, &compatCatalog{err: catalog.ErrIncompatible}, store.Server{ID: "c1", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	if _, err := bad.CheckServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "c1", Source: "modrinth", ProjectId: "spark", Name: "Spark"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("incompatible project passed the check: %v", err)
	}
	ok := compatSvc(t, &compatCatalog{err: nil}, store.Server{ID: "c2", AccountID: "a", Type: "PAPER", Version: "1.21.11", State: "hibernated"})
	if _, err := ok.CheckServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "c2", Source: "modrinth", ProjectId: "chunky", Name: "Chunky"}); err != nil {
		t.Fatalf("compatible project refused: %v", err)
	}
	if mods, _ := ok.mods.ListServerMods(context.Background(), "c2"); len(mods) != 0 {
		t.Fatalf("a check wrote rows: %+v", mods)
	}
	if _, err := ok.CheckServerMod(ownerCtx("other"), &pb.AddServerModRequest{Id: "c2", Source: "modrinth", ProjectId: "chunky"}); err == nil {
		t.Fatal("another account's check passed ownership")
	}
}
