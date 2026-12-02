package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// maxDependencyRows bounds how many dependency rows one add may write. The
// 100 most-downloaded Fabric 1.21.1 mods declare at most a handful of required
// dependencies each (surveyed 2026-09-23); a tree past this bound is refused
// whole rather than written in part.
const maxDependencyRows = 16

// maxDependencyLookups bounds the upstream questions one add's dependency walk
// may ask about requirements — ProjectInfo, ProjectBuild and BuildHistory.
// maxDependencyRows bounds only what is written, and a requirement the walk
// skips (client-side, already installed, another loader's) costs a lookup
// while counting toward nothing: a build declaring hundreds of them drove as
// many sequential calls from the control plane's one IP, stopped only by the
// gate's deadline, spending the upstream rate limit that every customer's
// search, browse and add share (api-05). A tree that reaches the row bound
// has asked at least 2 × (maxDependencyRows+1) = 34 by then.
const maxDependencyLookups = 64

// errUpstreamRef is why a walk refuses an id an upstream named a project by:
// it is outside validModRef's charset, so written as a row it would be
// joined into itzg's MODRINTH_PROJECTS as something other than one entry.
var errUpstreamRef = errors.New("upstream project id outside the mod-ref charset")

// depRow is one dependency AddServerMod writes next to the project asked for.
type depRow struct {
	projectID string // upstream project id: the ref the row is written under
	name      string // upstream title — what the Mods list shows
	of        string // the project that requires it, as a person names it
}

// dependencyRows resolves what the add requires and is not on the server yet
// (cnt-01). Chunky's Fabric builds require Fabric API; the gate used to write
// chunky alone, itzg installed chunky alone, and Fabric Loader refused the
// next start — a wake-on-join with a player waiting included. On Paper the
// same gap leaves Multiverse-Portals disabled while the panel lists it.
//
// Each requirement goes through the checks an explicit add would, and it is
// written as an explicit row of its own rather than left to itzg's
// MODRINTH_DOWNLOAD_DEPENDENCIES: a row is visible in the Mods list, can be
// removed, and — being a row — is what the identity gate compares a later
// explicit add against, so "Fabric API" added again under its slug is refused
// as the duplicate it would be instead of landing in MODRINTH_PROJECTS twice.
// itzg is not told to fetch dependencies itself, so requirements of
// requirements are walked here too.
//
// A requirement is skipped, not written, when the server already has it: a
// row under either of its names, the Bedrock crossplay bundle, a jar in the
// loader's folder that is recognisably it (uploaded, placed over SFTP, or
// brought by a modpack — a catalog copy next to it would be the duplicate
// Fabric and Forge refuse to start with), or — as a row or such a jar — a
// project known to stand in for it (standIns: FastAsyncWorldEdit for
// WorldEdit). It is also skipped when a server has no use for it: a
// client-side-only library, or — for a build shared across loaders, whose
// "required" list is every loader's — a project with no build for this
// server's loaders at any version.
//
// Everything else fails closed, like the rest of the gate: a requirement the
// catalog cannot supply refuses the whole add (the project alone is exactly
// the server that does not start), and one we could not check refuses it with
// a retry. Nothing is written until the whole tree is known.
func (s *Service) dependencyRows(ctx context.Context, srv store.Server, r *pb.AddServerModRequest) ([]depRow, error) {
	parent := modDisplayName(r)
	unavailable := func(what string, err error) error {
		log.Printf("AddServerMod: dependencies %q/%q: %s: %v", r.Id, r.ProjectId, what, err)
		return status.Errorf(codes.Unavailable, "could not check what %s needs right now. Try again in a minute", parent)
	}
	top, err := s.catalog.ProjectBuild(ctx, r.Source, r.ProjectId, r.VersionSpec, srv.Type, srv.Version)
	if err != nil {
		// The project itself just passed the compatibility gate, so whatever
		// this is, it is not an answer about its requirements.
		return nil, unavailable("build", err)
	}
	if len(top.Requires) == 0 {
		return nil, nil
	}
	rows, err := s.mods.ListServerMods(ctx, srv.ID)
	if err != nil {
		log.Printf("AddServerMod: list mods %q: %v", srv.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	type pending struct {
		req     catalog.Requirement
		of      string // who requires it
		foreign bool   // the requiring build also targets other loaders
	}
	queue := make([]pending, 0, len(top.Requires))
	for _, req := range top.Requires {
		queue = append(queue, pending{req: req, of: parent, foreign: top.ForeignLoaders})
	}
	var (
		source  = sourceLabel(r.Source)
		where   = serverTypeLabel(srv.Type) + " " + srv.Version
		kind    = catalog.InstallKind(catalogInstallType(srv))
		seen    = map[string]bool{r.ProjectId: true}
		out     []depRow
		jars    []string
		listed  bool
		fatalIf = "can't run here"
	)
	if kind == "plugin" {
		fatalIf = "won't load"
	}
	// lookup spends one of the walk's maxDependencyLookups upstream questions,
	// and refuses the whole add once they are gone — before the question that
	// would go over.
	lookups := 0
	lookup := func() error {
		lookups++
		if lookups <= maxDependencyLookups {
			return nil
		}
		log.Printf("AddServerMod: dependencies %q/%q: over %d upstream lookups, refused", r.Id, r.ProjectId, maxDependencyLookups)
		return status.Errorf(codes.FailedPrecondition, "%s and the projects it needs declare more requirements than the catalog checks in one go, so nothing was added. To run %s, upload the .jar files yourself", parent, parent)
	}
	// listJars reads the loader's folder once, the first time a requirement
	// needs the answer: of and name say whose requirement, for the refusal.
	listJars := func(of, name string) error {
		if listed {
			return nil
		}
		// A modpack's jars are not all in mods/ until its install has run,
		// so "is it already there?" has no answer yet — and a wrong "no" is
		// a second copy next to the pack's own. A FAILED install will not
		// finish on its own, so that refusal names the way out instead: the
		// server page shows Retry install in exactly that state
		// (web/components/InstallStatus.tsx).
		if srv.ModpackPlatform != "" && srv.State == "installing" {
			return status.Errorf(codes.FailedPrecondition, "this server's modpack isn't installed yet. Add %s once it is: %s needs %s, and until the pack's files are in place there's no telling whether the pack already brings it", parent, of, name)
		}
		if srv.ModpackPlatform != "" && srv.State == "install_failed" {
			return status.Errorf(codes.FailedPrecondition, "this server's modpack install failed. Retry it with Retry install on the server's page, then add %s: %s needs %s, and until the pack's files are in place there's no telling whether the pack already brings it", parent, of, name)
		}
		var err error
		if jars, err = s.loaderJars(ctx, srv); err != nil {
			return unavailable("list jars", err)
		}
		listed = true
		return nil
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		if it.req.ProjectID == "" {
			return nil, status.Errorf(codes.FailedPrecondition, "%s needs %s, which isn't on %s, so the catalog can't install it. Nothing was added. To run %s, upload the .jar files yourself", it.of, it.req.External, source, parent)
		}
		// Every id below is upstream text — the requirement's here, the
		// project's own after ProjectInfo — and the one a row is written
		// under ends up in MODRINTH_PROJECTS, joined with ",". A caller's
		// ref has to pass validModRef (L-19); an upstream's answer is held
		// to the same charset, and one outside it is not an answer the gate
		// can use (api-04).
		if !validModRef(it.req.ProjectID) {
			return nil, unavailable("requirement "+strconv.Quote(it.req.ProjectID), errUpstreamRef)
		}
		if seen[it.req.ProjectID] {
			continue
		}
		seen[it.req.ProjectID] = true
		// Before any lookup: a requirement always names its project by id, and
		// the bundle's list carries Geyser's and Floodgate's Modrinth ids — a
		// requirement the server already meets costs no request to skip.
		if srv.BedrockCrossplay && provision.IsCrossplayBundleProject(it.req.ProjectID) {
			continue
		}
		// The same holds for a row of a project that stands in for this one.
		if standInRow(rows, kind, it.req.ProjectID) {
			continue
		}
		if err := lookup(); err != nil {
			return nil, err
		}
		info, err := s.catalog.ProjectInfo(ctx, r.Source, it.req.ProjectID)
		switch {
		case err == nil:
		case errors.Is(err, catalog.ErrNotFound):
			return nil, status.Errorf(codes.FailedPrecondition, "%s needs a project that is no longer on %s (%s), so the catalog can't install it. Nothing was added", it.of, source, it.req.ProjectID)
		default:
			return nil, unavailable("info "+it.req.ProjectID, err)
		}
		if !validModRef(info.ID) {
			return nil, unavailable("info "+it.req.ProjectID+" answered id "+strconv.Quote(info.ID), errUpstreamRef)
		}
		// The upstream author's title names the row, its audit record and any
		// refusal about it — through shownName, like the caller's own name.
		name := shownName(info.Title, info.ID)
		if strings.EqualFold(info.Slug, r.ProjectId) || info.ID == r.ProjectId {
			continue // the add itself, named the other way
		}
		if installedAs(rows, r.Source, info.ProjectIdentity) {
			continue
		}
		if info.RunsOnServer(srv.Type) != nil {
			continue // a client-side library: required on the players' side, not here
		}
		// A stand-in's jar meets the requirement whether or not the project
		// itself has a build for this server, so it is looked for first.
		if len(standIns[kind][info.ID]) > 0 {
			if err := listJars(it.of, name); err != nil {
				return nil, err
			}
			if standInJar(jars, kind, info.ID) {
				continue
			}
		}
		if err := lookup(); err != nil {
			return nil, err
		}
		b, err := s.catalog.ProjectBuild(ctx, r.Source, info.ID, "", srv.Type, srv.Version)
		switch {
		case err == nil:
		case errors.Is(err, catalog.ErrIncompatible):
			if it.foreign {
				if err := lookup(); err != nil {
					return nil, err
				}
				h, herr := s.catalog.BuildHistory(ctx, r.Source, info.ID, srv.Type)
				if herr != nil {
					return nil, unavailable("history "+info.ID, herr)
				}
				if h.Builds == 0 {
					continue // another loader's requirement, carried by a shared build
				}
			}
			return nil, status.Errorf(codes.FailedPrecondition, "%s needs %s, which has no build for %s. Without it %s %s, so nothing was added", it.of, name, where, it.of, fatalIf)
		case errors.Is(err, catalog.ErrPrereleaseOnly):
			return nil, status.Errorf(codes.FailedPrecondition, "%s needs %s, which has only pre-release builds for %s. The catalog installs stable builds only, so nothing was added. To run %s anyway, upload the .jar files yourself", it.of, name, where, parent)
		case errors.Is(err, catalog.ErrNotFound):
			return nil, status.Errorf(codes.FailedPrecondition, "%s needs a project that is no longer on %s (%s), so the catalog can't install it. Nothing was added", it.of, source, info.ID)
		default:
			return nil, unavailable("build "+info.ID, err)
		}
		if err := listJars(it.of, name); err != nil {
			return nil, err
		}
		if jarLooksLike(jars, info.Slug, b.FileNames) {
			continue
		}
		out = append(out, depRow{projectID: info.ID, name: name, of: it.of})
		if len(out) > maxDependencyRows {
			return nil, status.Errorf(codes.FailedPrecondition, "%s needs more than %d other projects, which is more than the catalog adds in one go, so nothing was added", parent, maxDependencyRows)
		}
		for _, req := range b.Requires {
			queue = append(queue, pending{req: req, of: name, foreign: b.ForeignLoaders})
		}
	}
	return out, nil
}

// standIn is a project that takes another's place on a server: it declares
// the other's name as its own and ships the same classes, so a server runs
// one or the other and never both. A row or a jar of it meets a requirement
// for the other; writing the other next to it is a second plugin claiming the
// same name — the duplicate the dependency gate exists to never write.
type standIn struct {
	id, slug  string // its Modrinth project id and slug: how a row names it
	jarPrefix string // how its jar names start, lower-case
}

// standIns is keyed by install kind (catalog.InstallKind) — a plugin's stand-in
// means nothing to a mod loader, which would not load its jar — and then by
// the Modrinth project id of the project stood in for. Curated: an entry is
// added only from the stand-in's own descriptor, never from a guess.
//
// WorldEdit (1u6JkXh5) ← FastAsyncWorldEdit (z4HZZnLr). FAWE's plugin.yml
// declares `provides: [ WorldEdit ]` and `main:
// com.sk89q.worldedit.bukkit.WorldEditPlugin` — the main class WorldEdit's own
// plugin.yml names — and `loadbefore: [ WorldGuard, PlotSquared ]` so that
// WorldGuard runs on it (IntellectualSites/FastAsyncWorldEdit main and
// EngineHub/WorldEdit master, worldedit-bukkit/src/main/resources/plugin.yml,
// both opened 2026-09-23). On Modrinth (API, 2026-09-23) FAWE ships for
// bukkit/paper/purpur/spigot only, its files are named
// FastAsyncWorldEdit-Paper-2.15.4.jar and FastAsyncWorldEdit-Bukkit-2.15.4.jar
// (hence jarPrefix), and WorldGuard 7.0.13 for Paper 1.21.4 requires 1u6JkXh5.
//
// One direction only: a project that requires FAWE needs FAWE's own API, which
// WorldEdit does not have.
var standIns = map[string]map[string][]standIn{
	"plugin": {
		"1u6JkXh5": {{id: "z4HZZnLr", slug: "fastasyncworldedit", jarPrefix: "fastasyncworldedit"}},
	},
}

// standInRow reports whether a row names a project that stands in for the
// project with Modrinth id required on a server of this install kind. The
// stand-ins are Modrinth projects, so only Modrinth rows can name one.
func standInRow(rows []store.ServerMod, kind, required string) bool {
	for _, si := range standIns[kind][required] {
		if installedAs(rows, "modrinth", catalog.ProjectIdentity{ID: si.id, Slug: si.slug}) {
			return true
		}
	}
	return false
}

// standInJar is standInRow for the jars the next start will find in the
// loader's folder (loaderJars), recognised by name like jarLooksLike does.
func standInJar(jars []string, kind, required string) bool {
	for _, si := range standIns[kind][required] {
		if jarLooksLike(jars, si.jarPrefix, nil) {
			return true
		}
	}
	return false
}

// installedAs reports whether a row of this source already names the project
// under either of its names — installedUnderAnotherName's comparison: ids
// exact (case-sensitive base62), slugs case-insensitive.
func installedAs(rows []store.ServerMod, source string, ident catalog.ProjectIdentity) bool {
	for _, m := range rows {
		if m.Source != source {
			continue
		}
		if (ident.ID != "" && m.ProjectID == ident.ID) || (ident.Slug != "" && strings.EqualFold(m.ProjectID, ident.Slug)) {
			return true
		}
	}
	return false
}

// loaderJars lists the .jar files in the folder this server's loader reads
// (plugins/ or mods/, provision.ModUploadDir) that the next start will still
// find there. A folder that does not exist yet — a server that never started —
// holds no jars. A jar itzg installed for MODRINTH_PROJECTS is left out (see
// itzgModrinthFiles): it is a row's, which installedAs answers by name, or a
// removed row's, which the next start deletes. Any failure is the caller's to
// fail closed on.
func (s *Service) loaderJars(ctx context.Context, srv store.Server) ([]string, error) {
	dir, ok := provision.ModUploadDir(catalogInstallType(srv))
	if !ok {
		return nil, nil
	}
	entries, err := s.router.ListFiles(ctx, srv.ID, dir)
	if err != nil {
		if s.absentOnNode(ctx, srv.ID, dir, err) {
			return nil, nil
		}
		return nil, err
	}
	var jars []string
	for _, e := range entries {
		if !e.IsDir && strings.HasSuffix(strings.ToLower(e.Name), ".jar") {
			jars = append(jars, e.Name)
		}
	}
	if len(jars) == 0 {
		return nil, nil
	}
	managed, err := s.itzgModrinthFiles(ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	kept := jars[:0]
	for _, j := range jars {
		if !managed[dir+"/"+j] {
			kept = append(kept, j)
		}
	}
	return kept, nil
}

// itzgModrinthFiles is the set of files itzg installed for MODRINTH_PROJECTS
// at the server's last start, as its .modrinth-manifest.json lists them —
// paths relative to /data, "mods/fabric-api-0.116.17+1.21.1.jar". The next
// start deletes each one it is no longer asked for: mc-image-helper's modrinth
// run removes every file of the previous manifest that it did not install
// again (Manifests.cleanup), and that run happens on every start whose list
// differs from the manifest's — BuildEnv sets MODRINTH_PROJECTS, empty
// included, and provision drops it only when the list is unchanged
// (provision.ModrinthOnDisk), which a removed row never is; a container booted
// without it is recreated with it, empty included, because envDrift compares
// that key's presence. Nothing else is listed
// here: a modpack's installer keeps its own manifest
// (.modrinth-modpack-manifest.json, .curseforge-manifest.json), CURSEFORGE_FILES
// keeps .curseforge-files-manifest.json, and uploads and the crossplay
// bundle's PLUGINS are no MODRINTH_PROJECTS download. (itzg/mc-image-helper
// main: ModrinthCommand, InstallModrinthModpackCommand, CurseForgeInstaller,
// CurseForgeFilesManifest, Manifests — opened 2026-09-23.)
//
// No manifest — never started, or no catalog row ever installed — is an empty
// set. A manifest that reads but does not parse is treated as absent too, and
// so does itzg: Manifests.load logs the parse failure and cleans nothing up,
// so every jar in the folder is still there at the next start. One that could
// not be read at all is the caller's to fail closed on.
func (s *Service) itzgModrinthFiles(ctx context.Context, serverID string) (map[string]bool, error) {
	raw, truncated, err := s.router.ReadFile(ctx, serverID, modrinthManifestPath)
	if err != nil {
		if s.absentOnNode(ctx, serverID, modrinthManifestPath, err) {
			return nil, nil
		}
		return nil, err
	}
	var mf struct {
		Files []string `json:"files"`
	}
	if truncated || json.Unmarshal(raw, &mf) != nil {
		log.Printf("AddServerMod: %s on %q does not parse; every jar beside it counts as the server's own", modrinthManifestPath, serverID)
		return nil, nil
	}
	set := make(map[string]bool, len(mf.Files))
	for _, f := range mf.Files {
		set[path.Clean(f)] = true
	}
	return set, nil
}

// absentOnNode reports whether err, which a file call about path on serverID's
// node returned, means that path is not there. A server on the control node
// answers with the store's own os.ErrNotExist and an agent with NotFound —
// except that an agent's ListFiles wrapped every error as Internal up to and
// including v2026.09.23, and its ReadFile still does. Control and agents do
// not update in one instant, so an Internal is asked about once more through
// StatPath, which has gone through clustersvc.fileOpStatus on every agent
// since it exists. Anything else — a node that did not answer, a path that is
// there but could not be read — is not absence, and the caller fails closed.
func (s *Service) absentOnNode(ctx context.Context, serverID, path string, err error) bool {
	if errors.Is(err, os.ErrNotExist) || status.Code(err) == codes.NotFound {
		return true
	}
	if status.Code(err) != codes.Internal {
		return false
	}
	_, serr := s.router.StatPath(ctx, serverID, path)
	return errors.Is(serr, os.ErrNotExist) || status.Code(serr) == codes.NotFound
}

// jarLooksLike reports whether one of jars is recognisably the project: the
// exact name of one of its builds' files, the slug alone ("ProtocolLib.jar"),
// or the slug and a separator followed by a version — digits, optionally after
// loader or "mc" tokens ("fabric-api-0.92.2+1.20.1.jar",
// "Chunky-Bukkit-1.4.40.jar", "squaremap-paper-mc1.21.4-1.3.4.jar") — or by
// loader tokens alone ("Geyser-Spigot.jar"), in any case. Anything else after
// the slug is another project whose name the slug leads: "fabric-apiary.jar",
// and "fabric-api-base-0.4.31+….jar", a module of Fabric API that does not
// provide the mod id "fabric-api" a mod requires. Erring towards "present"
// skips a row the server needs; erring towards "absent" writes a second copy
// of a jar the server already loads, which Fabric and Forge refuse to start
// with.
func jarLooksLike(jars []string, slug string, fileNames []string) bool {
	s := strings.ToLower(slug)
	for _, j := range jars {
		for _, f := range fileNames {
			if strings.EqualFold(j, f) {
				return true
			}
		}
		if s == "" {
			continue
		}
		lj := strings.ToLower(j)
		if lj == s+".jar" {
			return true
		}
		if len(lj) > len(s) && strings.HasPrefix(lj, s) && strings.ContainsRune("-_+", rune(lj[len(s)])) && jarVersionTail.MatchString(lj[len(s)+1:]) {
			return true
		}
	}
	return false
}

// jarVersionTail matches what may follow a project's slug and one separator in
// the file name of its own jar (lower-cased): a version, optionally after
// loader or "mc" tokens ("1.4.23", "fabric-1.4.23", "paper-mc1.21.4-1.3.4",
// "v21.1.30-…"), or loader tokens and ".jar" ("spigot.jar").
var jarVersionTail = regexp.MustCompile(`^(?:(?:(?:paper|purpur|spigot|bukkit|folia|fabric|quilt|forge|neoforge|mc)[-_+]?)*v?[0-9]|(?:paper|purpur|spigot|bukkit|folia|fabric|quilt|forge|neoforge)(?:[-_+](?:paper|purpur|spigot|bukkit|folia|fabric|quilt|forge|neoforge))*\.jar$)`)
