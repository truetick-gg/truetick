// Package catalog proxies Modrinth and CurseForge search/version APIs for the
// panel (ADR-0017). Modrinth needs no key (300 rpm/IP, mandatory User-Agent);
// CurseForge is config-gated behind CF_API_KEY. Responses are cached in-memory.
package catalog

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

var (
	// ErrCFNotConfigured: CF rail requested but no API key configured.
	ErrCFNotConfigured = errors.New("curseforge catalog is not configured")
	// ErrNotFound: project or version does not exist / is not a server pack.
	ErrNotFound = errors.New("not found in catalog")
	// ErrUnsupportedLoader: pack needs a loader we don't run (e.g. quilt).
	ErrUnsupportedLoader = errors.New("unsupported mod loader")
	// ErrIncompatible: the project has no file for this server's loader and
	// Minecraft version. This is the exact condition itzg aborts container init
	// on ("No files are available for the project X for loader Y and Minecraft
	// version Z"), so catching it at add time is what keeps that abort from
	// ever happening.
	ErrIncompatible = errors.New("no build for this server")
	// ErrWrongProjectKind: the project exists and may well have builds — it is
	// just not the KIND of thing this server installs (a CurseForge mod, or a
	// modpack, offered to a server that takes plugins, and vice versa).
	// Deliberately distinct from ErrIncompatible: reporting "X has no build for
	// PAPER 1.21.11" here would be a false statement about the project, and the
	// customer's next move is different ("find the plugin build", not "wait for
	// the author to publish for your version").
	ErrWrongProjectKind = errors.New("wrong kind of project for this server")
	// ErrPrereleaseOnly: the project has builds for this loader and Minecraft
	// version, but every one of them is a pre-release (beta/alpha). itzg
	// resolves MODRINTH_PROJECTS with versionType=release and aborts container
	// init on anything else ("No candidate versions of 'X' [...] matched
	// versionType=release"), exit 2, before Java — so this is as fatal as
	// ErrIncompatible and deliberately distinct from it: "X has no build for
	// PAPER 1.21.11" is false about a project that has fifteen, and the
	// customer's next move is to pin a version, not to change MC version.
	// Cost of not having this: slatesmp, 2026-08-23, four such projects passed
	// the gate and a paying customer's server could not start.
	ErrPrereleaseOnly = errors.New("only pre-release builds for this server")
	// ErrClientOnly: the upstream marks the project as not running on a server
	// at all (Modrinth server_side "unsupported" — Sodium, Entity Culling,
	// Polytone). It runs in each player's own game. On a Forge/NeoForge server
	// such a jar can take the start down (polytone's NoClassDefFoundError on a
	// client class, docs/STATUS.md); on Fabric it is a jar nothing loads. Not
	// ErrIncompatible: the project may well have a build for this loader and
	// version — Sodium has Fabric builds for 1.21.1 — so "no build" would be
	// false, and no version change fixes it. Returned by ProjectInfo.RunsOnServer,
	// never by ProjectInstallable, whose verdicts the revalidator
	// (internal/modcheck) stores for rows that already exist.
	ErrClientOnly = errors.New("client-side only")
	// ErrCFNumericIDRequired: a CurseForge mod/plugin was referenced by slug.
	// We resolve CF mods and plugins by numeric project id only — resolveID's
	// slug search covers the MODPACK class alone, so a slug on this rail was
	// never looked up where the project actually lives. Answering "not found"
	// to it was a false statement about CurseForge; this one is a true
	// statement about us.
	ErrCFNumericIDRequired = errors.New("curseforge mods and plugins are referenced by numeric project id")
	// ErrBrowseUnsupported: this upstream has no browse rail wired here. Returned
	// rather than an empty list so a caller can tell "nothing to show" from "this
	// platform cannot answer that question".
	ErrBrowseUnsupported = errors.New("catalog: browse not supported on this platform")
	// ErrInvalidCategory: category on a browse call is not one of
	// validBrowseCategories. Unlike mcVersion, which comes off our own server
	// row, category arrives verbatim from a server action any authenticated
	// owner can call — modrinth.go's BrowseProjects concatenates it straight
	// into the facet JSON it sends upstream, so an unvalidated string here can
	// rewrite that expression (e.g. `x"],["project_type:modpack`). Validating
	// against the same closed set the panel offers as chips
	// (web/components/ModCatalog.tsx CATEGORIES) closes that off before the
	// string ever reaches the facet builder.
	ErrInvalidCategory = errors.New("catalog: unknown category")
	// ErrUncheckable: the question needs a loader and an exact Minecraft version
	// an upstream can index (Checkable), and this server has neither — LATEST,
	// SNAPSHOT, or a type with no loader model. Not ErrIncompatible: nothing was
	// asked, so nothing is known about the project's builds.
	ErrUncheckable = errors.New("catalog: server type or Minecraft version cannot be looked up")
	// ErrPinNotABuild: a version pin names no build published for this
	// server's loader and exact Minecraft version — it does not exist, or it
	// belongs to another project, loader or version. A pin by id skips itzg's
	// own compatibility checks, so such a pin would be installed unchecked.
	ErrPinNotABuild = errors.New("catalog: pinned build is not published for this server")
	// ErrCFFileIDRequired: a CurseForge pin that is not a numeric file id — the
	// only `<project>:<pin>` form itzg's CURSEFORGE_FILES documents.
	ErrCFFileIDRequired = errors.New("catalog: curseforge builds are pinned by numeric file id")
)

// validBrowseCategories is the server-side mirror of ModCatalog.tsx's
// CATEGORIES chip set. Keep the two lists identical: a category the panel
// cannot even select would refuse there for no reason, and a category the
// panel offers but this map rejects would break every chip of that name.
var validBrowseCategories = map[string]bool{
	"management": true, "economy": true, "optimization": true,
	"adventure": true, "social": true, "utility": true,
}

// Modpack describes a modpack entry returned from a catalog search.
type Modpack struct {
	Platform, ID, Slug, Name, IconURL, Description string
	Downloads                                      int64
}

// PackVersion describes one released version of a modpack.
type PackVersion struct {
	ID, Name, McVersion, Loader string // Loader: FORGE|NEOFORGE|FABRIC
}

// ModVersion is one build of a mod or plugin that a server can pin. ID is what
// a pin stores: a Modrinth version id or a CurseForge file id — the two forms
// itzg documents as naming exactly one build (MODRINTH_PROJECTS
// `project:<version id>`, CURSEFORGE_FILES `<project id>:<file id>`). Number is
// the author's version string, for people to read. Type is "release", "beta" or
// "alpha", or "" when the upstream states none.
type ModVersion struct {
	ID, Number, Type string
	Published        time.Time
}

// VersionList is ProjectVersions' answer. Partial is true when the upstream
// holds more builds for this server than were read (CurseForge pages its files;
// see curseforge.ProjectVersions), so a caller must not present the list as
// every build there is.
type VersionList struct {
	Versions []ModVersion
	Partial  bool
}

// Project describes a mod or plugin entry returned from a catalog search.
type Project struct {
	Platform, ID, Slug, Name, IconURL, Description string
}

// ProjectResults carries search hits plus whether the upstream text search was
// unavailable and the hits came from the exact-slug fallback alone. A degraded
// result is a partial answer, not "everything that matches" — callers must say
// so instead of rendering it as a normal result list.
type ProjectResults struct {
	Hits     []Project
	Degraded bool
}

// Checkable reports whether the compatibility gate can model this pair at all:
// the server type must map to known upstream loaders and the target Minecraft
// version must be known. Exported because the caller decides whether to check,
// while the loader knowledge stays here — duplicating loadersFor in the API
// layer is exactly what this design avoids.
func Checkable(serverType, mcVersion string) bool {
	if loadersFor(serverType) == nil || mcVersion == "" {
		return false
	}
	// LATEST and SNAPSHOT are SENTINELS, not versions: itzg resolves them at
	// container start, so neither is a Minecraft version an upstream can index.
	// Both are matched case-insensitively here — but the evidence differs per
	// sentinel, and neither citation covers the other:
	//   - LATEST: internal/provision already matches THIS sentinel with
	//     strings.EqualFold (javaTagForVersion in image.go, isConcreteRelease in
	//     installed.go), so a lowercase "latest" is a value the system really
	//     handles, not a hypothetical.
	//   - SNAPSHOT: internal/provision never compares against this literal at
	//     all — serverVersion passes servers.version straight into itzg's VERSION
	//     env. What lets it reach us is internal/api's validMCVersion, which
	//     names SNAPSHOT as an accepted value and whose charset check is
	//     case-blind, so a public-API caller can create a server carrying it in
	//     any case.
	// Either way, querying an upstream with a sentinel where a Minecraft version
	// belongs returns zero files, and every mod add on that server would then be
	// refused forever with a reason that isn't true.
	return !strings.EqualFold(mcVersion, "LATEST") && !strings.EqualFold(mcVersion, "SNAPSHOT")
}

// InstallKind names what a server TYPE installs from a catalog: "plugin" for the
// Bukkit-API cores, "mod" for the loader cores, "" for a type the gate has no
// model for (Checkable is false for those). Single source for the plugin/mod
// split, so the CurseForge class check and the sentence the API writes about a
// wrong-kind refusal cannot drift apart.
//
// This is OUR vocabulary about OUR server types, not an upstream's — unlike
// loadersFor (Modrinth's loader names) and cfLoaderNames (CurseForge's file
// tags), which stay separate on purpose.
func InstallKind(serverType string) string {
	switch serverType {
	case "PAPER", "PURPUR":
		return "plugin"
	case "FORGE", "NEOFORGE", "FABRIC":
		return "mod"
	}
	return ""
}

// ProjectIdentity is every name one upstream project answers to. Modrinth
// accepts a project by canonical id OR by slug and treats the two as the same
// thing; the mods manifest does not, so knowing both is what lets a caller tell
// "a second plugin" apart from "the same plugin under its other name".
type ProjectIdentity struct {
	ID   string
	Slug string // "" on an upstream that has no second name for a project
}

// ProjectInfo is what an upstream says about one project whichever server
// asks: every name it answers to, the title a person knows it by, and whether
// it runs server-side at all.
type ProjectInfo struct {
	ProjectIdentity
	Title string // "" on an upstream this does not ask (CurseForge, see ProjectInfo there)
	// ClientOnly: the upstream marks the project as not running on a server
	// (Modrinth server_side "unsupported"). "unknown" does not count.
	ClientOnly bool
}

// RunsOnServer returns ErrClientOnly when a server of this type has no use for
// the project because it is client-side only, nil otherwise. Mod loaders only,
// the same scope as the search facet (projectFacets): a plugin server never
// gets a client-side mod past the loader check in the first place.
func (p ProjectInfo) RunsOnServer(serverType string) error {
	if p.ClientOnly && InstallKind(serverType) == "mod" {
		return ErrClientOnly
	}
	return nil
}

// BuildHistory is what an upstream has for one project on one server type
// across every Minecraft version. Asked only after the exact-version question
// came back ErrIncompatible, so a refusal can say what the project DOES have
// instead of leaving "no build for Paper 1.21.11" as the whole story (cnt-06).
type BuildHistory struct {
	// Builds counts the project's builds for this server type at any Minecraft
	// version; 0 means it has none at all.
	Builds int
	// NewestStable is the newest full-release Minecraft version listed by any
	// of its stable builds — the only kind itzg installs unpinned — or "".
	NewestStable string
	// NewestAny is the same over every build, pre-releases included.
	NewestAny string
}

// Requirement is one project a build declares it cannot run without — Modrinth
// dependency_type "required"; "optional", "embedded" and "incompatible" are
// not requirements.
type Requirement struct {
	// ProjectID is the upstream project id: the ref a row for it is written
	// under. "" when the upstream names the dependency by something outside its
	// catalog; External then says what, for a person to read.
	ProjectID string
	External  string
}

// Build is the build itzg installs for one project on one server — the newest
// stable build for the server's loaders and Minecraft version, or the pinned
// one — as far as installing it alongside its requirements needs to know.
type Build struct {
	// Requires lists the build's required dependencies, first mention first,
	// each project once.
	Requires []Requirement
	// ForeignLoaders: the build also targets loaders outside this server's
	// family (one jar for Paper AND Fabric). Its dependency list is then the
	// union of every loader's, and a requirement with no build for this
	// server's loaders at all belongs to another loader, not to this server.
	ForeignLoaders bool
	// FileNames of every build of the project for this server's loaders and
	// Minecraft version: how a copy already sitting in the server's folder is
	// recognised whichever of those builds it is.
	FileNames []string
}

// provider is one upstream (modrinth / curseforge).
type provider interface {
	SearchModpacks(ctx context.Context, query string) ([]Modpack, error)
	ModpackVersions(ctx context.Context, project string) ([]PackVersion, error)
	SearchProjects(ctx context.Context, query, serverType, mcVersion string) (ProjectResults, error)
	BrowseProjects(ctx context.Context, category, serverType, mcVersion string) (ProjectResults, error)
	ProjectInstallable(ctx context.Context, ref, serverType, mcVersion string) error
	ProjectAliases(ctx context.Context, ref string) (ProjectIdentity, error)
	ProjectInfo(ctx context.Context, ref string) (ProjectInfo, error)
	BuildHistory(ctx context.Context, ref, serverType string) (BuildHistory, error)
	ProjectBuild(ctx context.Context, ref, versionSpec, serverType, mcVersion string) (Build, error)
	ProjectVersions(ctx context.Context, ref, serverType, mcVersion string) (VersionList, error)
	PinFits(ctx context.Context, ref, versionSpec, serverType, mcVersion string) (ModVersion, error)
}

// Service multiplexes providers with a small TTL cache.
type Service struct {
	modrinth   provider
	curseforge provider // nil when CF_API_KEY is absent
	mu         sync.Mutex
	cache      map[string]cacheEntry
	ttl        time.Duration
	now        func() time.Time
}

type cacheEntry struct {
	at  time.Time
	val any
}

// New builds a Service. cfKey == "" disables the CurseForge provider.
// cfBase overrides the CurseForge API base URL (ADR-0021: a Cloudflare Worker
// proxy that bypasses CF's datacenter-IP block); "" → direct api.curseforge.com.
// When proxied, cfKey is the proxy token (the Worker injects the real CF key).
func New(cfKey, cfBase string) *Service {
	s := &Service{
		modrinth: newModrinth("https://api.modrinth.com"),
		cache:    map[string]cacheEntry{}, ttl: 10 * time.Minute, now: time.Now,
	}
	if cfBase == "" {
		cfBase = "https://api.curseforge.com"
	}
	if cfKey != "" {
		s.curseforge = newCurseForge(strings.TrimRight(cfBase, "/"), cfKey)
	}
	return s
}

// NewWithModrinthBase is New with the Modrinth API base URL replaced, so a test
// outside this package can replay recorded Modrinth answers through the real
// client — decoding, caching and all — instead of a hand-written fake.
func NewWithModrinthBase(modrinthBase, cfKey, cfBase string) *Service {
	s := New(cfKey, cfBase)
	s.modrinth = newModrinth(strings.TrimRight(modrinthBase, "/"))
	return s
}

// CFEnabled reports whether the CurseForge rail is configured.
func (s *Service) CFEnabled() bool { return s.curseforge != nil }

func (s *Service) pick(platform string) (provider, error) {
	// Accept either case: the catalog emits "MODRINTH"/"CURSEFORGE" but the mods
	// rail passes the platform lowercase (F6).
	switch strings.ToUpper(platform) {
	case "MODRINTH":
		return s.modrinth, nil
	case "CURSEFORGE":
		if s.curseforge == nil {
			return nil, ErrCFNotConfigured
		}
		return s.curseforge, nil
	default:
		return nil, ErrNotFound
	}
}

func (s *Service) cacheGet(key string) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.cache[key]
	if !ok || s.now().Sub(e.at) >= s.ttl {
		return nil, false
	}
	return e.val, true
}

func (s *Service) cacheSet(key string, v any) {
	s.mu.Lock()
	s.cache[key] = cacheEntry{at: s.now(), val: v}
	s.mu.Unlock()
}

func (s *Service) cached(key string, fill func() (any, error)) (any, error) {
	if v, ok := s.cacheGet(key); ok {
		return v, nil
	}
	v, err := fill()
	if err != nil {
		return nil, err
	}
	s.cacheSet(key, v)
	return v, nil
}

// SearchModpacks searches for modpacks on the given platform.
func (s *Service) SearchModpacks(ctx context.Context, query, platform string) ([]Modpack, error) {
	p, err := s.pick(platform)
	if err != nil {
		return nil, err
	}
	v, err := s.cached("packs|"+platform+"|"+query, func() (any, error) { return p.SearchModpacks(ctx, query) })
	if err != nil {
		return nil, err
	}
	return v.([]Modpack), nil
}

// ModpackVersions returns all released versions for a modpack on the given platform.
func (s *Service) ModpackVersions(ctx context.Context, platform, project string) ([]PackVersion, error) {
	p, err := s.pick(platform)
	if err != nil {
		return nil, err
	}
	v, err := s.cached("vers|"+platform+"|"+project, func() (any, error) { return p.ModpackVersions(ctx, project) })
	if err != nil {
		return nil, err
	}
	return v.([]PackVersion), nil
}

// SearchProjects searches for mods/plugins on the given platform filtered by server type and MC version.
func (s *Service) SearchProjects(ctx context.Context, query, platform, serverType, mcVersion string) (ProjectResults, error) {
	p, err := s.pick(platform)
	if err != nil {
		return ProjectResults{}, err
	}
	key := strings.Join([]string{"proj", platform, query, serverType, mcVersion}, "|")
	if v, ok := s.cacheGet(key); ok {
		return v.(ProjectResults), nil
	}
	res, err := p.SearchProjects(ctx, query, serverType, mcVersion)
	if err != nil {
		return ProjectResults{}, err
	}
	// A degraded answer is never cached: it would outlive the upstream outage
	// that caused it and keep serving one fallback hit for the whole TTL after
	// search recovers.
	if !res.Degraded {
		s.cacheSet(key, res)
	}
	return res, nil
}

// BrowseProjects lists projects for a server without a text query.
func (s *Service) BrowseProjects(ctx context.Context, category, platform, serverType, mcVersion string) (ProjectResults, error) {
	if category != "" && !validBrowseCategories[category] {
		return ProjectResults{}, ErrInvalidCategory
	}
	p, err := s.pick(platform)
	if err != nil {
		return ProjectResults{}, err
	}
	// category is part of the key: without it one category's list would be
	// served for another's for the whole TTL.
	key := strings.Join([]string{"browse", platform, category, serverType, mcVersion}, "|")
	v, err := s.cached(key, func() (any, error) {
		return p.BrowseProjects(ctx, category, serverType, mcVersion)
	})
	if err != nil {
		return ProjectResults{}, err
	}
	return v.(ProjectResults), nil
}

// ProjectInstallable reports whether a mod/plugin can actually be installed on
// this server. nil = installable, ErrIncompatible = no matching build,
// ErrNotFound = no such project/platform, anything else = upstream trouble
// (callers refuse rather than guess — ADR-0062).
func (s *Service) ProjectInstallable(ctx context.Context, platform, ref, serverType, mcVersion string) error {
	p, err := s.pick(platform)
	if err != nil {
		return err
	}
	key := strings.Join([]string{"inst", platform, ref, serverType, mcVersion}, "|")
	if v, ok := s.cacheGet(key); ok {
		if v == nil {
			return nil
		}
		return v.(error)
	}
	callErr := p.ProjectInstallable(ctx, ref, serverType, mcVersion)
	// Only a verdict is cacheable. Transport/5xx failures are transient by
	// definition and must be re-asked — including the case where an upstream
	// answers 200 with a body we cannot read a verdict out of (a CF project
	// envelope with no classId, say): that is a non-answer, and a non-answer
	// that got cached would repeat a fabricated refusal for the whole TTL
	// without touching the network again.
	//
	// ErrCFNumericIDRequired is deliberately NOT here: it is decided locally,
	// before any request, so caching it would buy nothing.
	if callErr == nil || errors.Is(callErr, ErrIncompatible) || errors.Is(callErr, ErrWrongProjectKind) || errors.Is(callErr, ErrPrereleaseOnly) || errors.Is(callErr, ErrNotFound) {
		s.cacheSet(key, callErr)
	}
	return callErr
}

// ProjectAliases returns every identifier the upstream accepts for one project.
// Cached like any other verdict: an identity is a property of the project, not
// of the server asking, so one lookup serves every caller for the TTL.
//
// Unlike ProjectInstallable, a failure here is never cached — cached() stores
// successes only — so an upstream blip cannot pin a wrong identity for a whole
// TTL and turn a legitimate add into a false "already installed".
//
// Read off ProjectInfo, which asks the same question (GET /v2/project/<ref> on
// Modrinth; nothing on CurseForge, where the identity is the ref): an add asks
// both about the project it adds — the identity gate, then the client-side
// check — and one cache entry now answers both instead of two requests.
func (s *Service) ProjectAliases(ctx context.Context, platform, ref string) (ProjectIdentity, error) {
	info, err := s.ProjectInfo(ctx, platform, ref)
	if err != nil {
		return ProjectIdentity{}, err
	}
	return info.ProjectIdentity, nil
}

// ProjectInfo returns the upstream's description of one project. Cached like
// ProjectAliases, for the same reason: it is a property of the project, not
// of the server asking. Only successes are cached (cached() stores nothing
// else), so an upstream blip is re-asked rather than pinned for a TTL.
func (s *Service) ProjectInfo(ctx context.Context, platform, ref string) (ProjectInfo, error) {
	p, err := s.pick(platform)
	if err != nil {
		return ProjectInfo{}, err
	}
	v, err := s.cached(strings.Join([]string{"info", platform, ref}, "|"), func() (any, error) {
		return p.ProjectInfo(ctx, ref)
	})
	if err != nil {
		return ProjectInfo{}, err
	}
	return v.(ProjectInfo), nil
}

// buildVerdict is one cached ProjectBuild answer: a build, or the verdict that
// there is none to install.
type buildVerdict struct {
	build Build
	err   error
}

// ProjectBuild returns the build itzg would install for ref on this server —
// its required dependencies above all. Verdicts are cached like
// ProjectInstallable's (the same oracle answers both); transport failures are
// not.
func (s *Service) ProjectBuild(ctx context.Context, platform, ref, versionSpec, serverType, mcVersion string) (Build, error) {
	p, err := s.pick(platform)
	if err != nil {
		return Build{}, err
	}
	key := strings.Join([]string{"build", platform, ref, versionSpec, serverType, mcVersion}, "|")
	if v, ok := s.cacheGet(key); ok {
		bv := v.(buildVerdict)
		return bv.build, bv.err
	}
	b, callErr := p.ProjectBuild(ctx, ref, versionSpec, serverType, mcVersion)
	if callErr == nil || errors.Is(callErr, ErrIncompatible) || errors.Is(callErr, ErrPrereleaseOnly) || errors.Is(callErr, ErrNotFound) {
		s.cacheSet(key, buildVerdict{build: b, err: callErr})
	}
	return b, callErr
}

// ProjectVersions lists every build of ref for this server's loaders and exact
// Minecraft version, newest first, pre-releases included — the builds an owner
// may pin. Only these: a pin by id overrides itzg's own loader and Minecraft
// compatibility checks, so offering a build for another version would be
// offering a server that cannot start. Successes are cached for the TTL,
// failures are not.
func (s *Service) ProjectVersions(ctx context.Context, platform, ref, serverType, mcVersion string) (VersionList, error) {
	if !Checkable(serverType, mcVersion) {
		return VersionList{}, ErrUncheckable
	}
	p, err := s.pick(platform)
	if err != nil {
		return VersionList{}, err
	}
	v, err := s.cached(strings.Join([]string{"versions", platform, ref, serverType, mcVersion}, "|"), func() (any, error) {
		return p.ProjectVersions(ctx, ref, serverType, mcVersion)
	})
	if err != nil {
		return VersionList{}, err
	}
	return v.(VersionList), nil
}

// PinFits answers whether a pin names a build published for this server's
// loader and exact Minecraft version, and returns that build: nil,
// ErrPinNotABuild, ErrCFFileIDRequired, ErrCFNumericIDRequired, ErrNotFound, or
// a transport error. Exact on both rails — not a lookup in a possibly partial
// list — because a pin refused here is a sentence to the customer about their
// build. The build's Number is what the panel shows for the pin; a Modrinth
// channel pin (release/beta/alpha) names no build and comes back as itself.
// Uncached: a pin is checked when it is set, and by the revalidator.
func (s *Service) PinFits(ctx context.Context, platform, ref, versionSpec, serverType, mcVersion string) (ModVersion, error) {
	if !Checkable(serverType, mcVersion) {
		return ModVersion{}, ErrUncheckable
	}
	p, err := s.pick(platform)
	if err != nil {
		return ModVersion{}, err
	}
	return p.PinFits(ctx, ref, versionSpec, serverType, mcVersion)
}

// BuildHistory returns what the project has for this server type across every
// Minecraft version. Successes are cached for the TTL — builds are published
// rarely against that — and failures are not.
func (s *Service) BuildHistory(ctx context.Context, platform, ref, serverType string) (BuildHistory, error) {
	p, err := s.pick(platform)
	if err != nil {
		return BuildHistory{}, err
	}
	v, err := s.cached(strings.Join([]string{"hist", platform, ref, serverType}, "|"), func() (any, error) {
		return p.BuildHistory(ctx, ref, serverType)
	})
	if err != nil {
		return BuildHistory{}, err
	}
	return v.(BuildHistory), nil
}

// newestRelease returns the newest full-release Minecraft version in vs, or ""
// when there is none. Only all-numeric "X.Y" / "X.Y.Z" count — the only form a
// person can pick for a server: snapshots ("24w14a"), pre-releases and
// release candidates ("1.21.5-pre1", "26.3-rc-1") are skipped. Compared
// numerically, so 1.21.10 is newer than 1.21.9 and 26.1 newer than any 1.x.
func newestRelease(vs []string) string {
	best, bestKey := "", [3]int{-1, -1, -1}
	for _, v := range vs {
		key, ok := releaseKey(v)
		if !ok {
			continue
		}
		for i := range key {
			if key[i] != bestKey[i] {
				if key[i] > bestKey[i] {
					best, bestKey = v, key
				}
				break
			}
		}
	}
	return best
}

func releaseKey(v string) ([3]int, bool) {
	var key [3]int
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return key, false
	}
	for i, p := range parts {
		if p == "" {
			return key, false
		}
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' {
				return key, false
			}
			n = n*10 + int(c-'0')
			if n > 1<<20 {
				return key, false
			}
		}
		key[i] = n
	}
	return key, true
}

// ResolveModpack validates ref+version and returns the server TYPE (loader)
// and the pack's Minecraft version. Used by CreateServer validation.
func (s *Service) ResolveModpack(ctx context.Context, platform, ref, versionID string) (loader, mcVersion string, err error) {
	vers, err := s.ModpackVersions(ctx, platform, ref)
	if err != nil {
		return "", "", err
	}
	for _, v := range vers {
		if v.ID == versionID {
			if v.Loader == "" {
				return "", "", ErrUnsupportedLoader
			}
			return v.Loader, v.McVersion, nil
		}
	}
	return "", "", ErrNotFound
}

// slugCandidate normalizes a search query into a slug probe candidate: trimmed,
// lowercased, inner whitespace to hyphens. Returns "" when the result carries
// anything outside the slug charset both upstreams share (a-z 0-9 - _) — no
// probe for those.
func slugCandidate(q string) string {
	s := strings.Join(strings.Fields(strings.ToLower(q)), "-")
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return ""
		}
	}
	return s
}

// mapLoader normalizes upstream loader names to our server TYPE values.
// Unsupported loaders map to "" (callers translate to ErrUnsupportedLoader).
func mapLoader(name string) string {
	switch strings.ToLower(name) {
	case "forge":
		return "FORGE"
	case "neoforge":
		return "NEOFORGE"
	case "fabric":
		return "FABRIC"
	default:
		return ""
	}
}
