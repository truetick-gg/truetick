package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// userAgent is required by Modrinth's API terms — identify the project.
const userAgent = "truetick.gg control-plane (contact: admin@truetick.gg)"

type modrinth struct {
	base string
	http *http.Client
	// searchLeg caps the search-index call specifically, so a hung index hands
	// over to the slug fallback instead of burning the whole client timeout.
	// Healthy faceted searches answer in 0.1–0.35s (live probe 2026-08-01);
	// when the index is stuck, Modrinth itself gives up only at 30s — longer
	// than any wait an interactive search box can spend — so 5s is generous
	// for the good case and cheap for the bad one.
	searchLeg time.Duration

	// builds keeps buildsFor's successful answers for buildsTTL (see there).
	buildsMu sync.Mutex
	builds   map[string]buildsAnswer
	now      func() time.Time
}

// buildsTTL is how long one buildsFor answer is reused: long enough to cover
// the compatibility gate and the dependency read of one add, which ask it
// back to back; short against the verdicts Service caches for its own TTL.
const buildsTTL = time.Minute

type buildsAnswer struct {
	at   time.Time
	vers []mrVersion
}

func newModrinth(base string) *modrinth {
	return &modrinth{base: base, http: &http.Client{Timeout: 10 * time.Second}, searchLeg: 5 * time.Second, now: time.Now}
}

func (m *modrinth) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	res, err := m.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("modrinth %s: status %d", path, res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

type mrSearchResp struct {
	Hits []struct {
		ProjectID   string `json:"project_id"`
		Slug        string `json:"slug"`
		Title       string `json:"title"`
		Description string `json:"description"`
		IconURL     string `json:"icon_url"`
		Downloads   int64  `json:"downloads"`
	} `json:"hits"`
}

func (m *modrinth) SearchModpacks(ctx context.Context, query string) ([]Modpack, error) {
	q := url.Values{}
	q.Set("query", query)
	q.Set("limit", "20")
	q.Set("facets", `[["project_type:modpack"],["server_side:required","server_side:optional"]]`)
	var resp mrSearchResp
	if err := m.get(ctx, "/v2/search?"+q.Encode(), &resp); err != nil {
		return nil, err
	}
	out := make([]Modpack, 0, len(resp.Hits))
	for _, h := range resp.Hits {
		out = append(out, Modpack{
			Platform: "MODRINTH", ID: h.ProjectID, Slug: h.Slug, Name: h.Title,
			IconURL: h.IconURL, Description: h.Description, Downloads: h.Downloads,
		})
	}
	return out, nil
}

type mrVersion struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	GameVersions []string `json:"game_versions"`
	Loaders      []string `json:"loaders"`
	// VersionType is "release" | "beta" | "alpha" on every real Modrinth
	// version object. itzg resolves MODRINTH_PROJECTS with versionType=release
	// and aborts container init on a project that has nothing else — see
	// ProjectInstallable.
	VersionType string `json:"version_type"`
	// VersionNumber is the author's version string ("1.4.23"). A pinned
	// `project:version` names a build by this or by ID.
	VersionNumber string         `json:"version_number"`
	DatePublished time.Time      `json:"date_published"`
	Dependencies  []mrDependency `json:"dependencies"`
	Files         []mrFile       `json:"files"`
}

// mrDependency is one entry of a version's "dependencies". Modrinth sends null
// for the fields that do not apply, which decodes to "".
type mrDependency struct {
	VersionID      string `json:"version_id"`
	ProjectID      string `json:"project_id"`
	FileName       string `json:"file_name"`
	DependencyType string `json:"dependency_type"` // required | optional | incompatible | embedded
}

type mrFile struct {
	Filename string `json:"filename"`
}

func (m *modrinth) ModpackVersions(ctx context.Context, project string) ([]PackVersion, error) {
	var vers []mrVersion
	if err := m.get(ctx, "/v2/project/"+url.PathEscape(project)+"/version", &vers); err != nil {
		return nil, err
	}
	out := make([]PackVersion, 0, len(vers))
	for _, v := range vers {
		loader := ""
		for _, l := range v.Loaders {
			if mapped := mapLoader(l); mapped != "" {
				loader = mapped
				break
			}
		}
		mc := ""
		if len(v.GameVersions) > 0 {
			// game_versions ordering (oldest->newest) is a Modrinth convention, not a contract — display-only; verify in go-live smoke.
			mc = v.GameVersions[len(v.GameVersions)-1]
		}
		out = append(out, PackVersion{ID: v.ID, Name: v.Name, McVersion: mc, Loader: loader})
	}
	return out, nil
}

// mrProject is the /v2/project/<slug> shape. project_type reads "mod" even for
// projects that only run as plugins, so compatibility is decided from "loaders"
// alone — the type field is the same trap the facet fix hit.
type mrProject struct {
	ID           string   `json:"id"`
	Slug         string   `json:"slug"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	IconURL      string   `json:"icon_url"`
	Loaders      []string `json:"loaders"`
	GameVersions []string `json:"game_versions"`
	// ServerSide is Modrinth's own "required" | "optional" | "unsupported" |
	// "unknown". Only "unsupported" means anything here: the project says it
	// does not run on a server (see clientOnly).
	ServerSide string `json:"server_side"`
}

// clientOnly reports whether Modrinth marks the project as not running on a
// server at all. The same field backs the search facet (projectFacets), so the
// two cannot disagree about which projects are client-side. "unknown" is NOT
// client-only: that is a project that never said, and refusing it would be a
// claim nobody made.
func (p mrProject) clientOnly() bool { return p.ServerSide == "unsupported" }

// loadersFor lists the upstream loader names a server TYPE runs. It mirrors the
// loader facets of the search query: the slug fallback replaces those facets,
// so it must filter the same way or it offers projects that break the server on
// its next start.
func loadersFor(serverType string) []string {
	switch serverType {
	case "PAPER":
		return []string{"paper", "spigot", "bukkit"}
	case "PURPUR":
		return []string{"purpur", "paper", "spigot", "bukkit"}
	case "FORGE":
		return []string{"forge"}
	case "NEOFORGE":
		return []string{"neoforge"}
	case "FABRIC":
		return []string{"fabric"}
	default:
		return nil
	}
}

// runsOn reports whether the project is installable on this server: a shared
// loader and, when the server's MC version is known, a build for that version.
// On a mod loader it must also run server-side at all — the search facets
// drop client-side-only mods there (projectFacets), and this stands in for
// those facets whenever the slug fallback answers instead of search.
func (p mrProject) runsOn(serverType, mcVersion string) bool {
	if InstallKind(serverType) == "mod" && p.clientOnly() {
		return false
	}
	if want := loadersFor(serverType); want != nil {
		ok := false
		for _, l := range p.Loaders {
			for _, w := range want {
				if strings.EqualFold(l, w) {
					ok = true
				}
			}
		}
		if !ok {
			return false
		}
	}
	if mcVersion == "" || mcVersion == "LATEST" {
		return true
	}
	for _, v := range p.GameVersions {
		if v == mcVersion {
			return true
		}
	}
	return false
}

// slugFallback looks the query up as an exact project slug. /v2/project/<slug>
// is served by Labrinth, not the search index, so it keeps answering while
// search is down (live probe 2026-08-01, status.modrinth.com incident 991923
// "Search is down": /v2/search returned 500 "Typesense search failed: Request
// Timeout" for ~60% of queries — after 30s — while /v2/project/worldedit
// answered 200 in 0.11s). nil when there is no compatible exact match.
func (m *modrinth) slugFallback(ctx context.Context, query, serverType, mcVersion string) *Project {
	slug := slugCandidate(query)
	if slug == "" {
		return nil
	}
	var p mrProject
	if err := m.get(ctx, "/v2/project/"+url.PathEscape(slug), &p); err != nil || p.ID == "" {
		return nil
	}
	if !p.runsOn(serverType, mcVersion) {
		return nil
	}
	return &Project{
		Platform: "MODRINTH", ID: p.ID, Slug: p.Slug, Name: p.Title,
		IconURL: p.IconURL, Description: p.Description,
	}
}

// ProjectInstallable reports whether the upstream carries at least one FILE for
// this server's loader and Minecraft version — the predicate itzg applies when
// it resolves MODRINTH_PROJECTS. mrProject.runsOn is deliberately NOT reused:
// its loaders and game_versions are unions across every version, so a project
// whose paper build exists only for an older MC version passes it and the
// container still dies at init.
//
// Existence is not the whole predicate. itzg asks for versionType=release, so a
// project whose matching builds are all beta/alpha aborts init just as hard —
// that is ErrPrereleaseOnly, and it is what the file-level existence check
// alone missed on slatesmp (2026-08-23).
func (m *modrinth) ProjectInstallable(ctx context.Context, ref, serverType, mcVersion string) error {
	if !Checkable(serverType, mcVersion) {
		return nil
	}
	vers, err := m.buildsFor(ctx, ref, serverType, mcVersion)
	if err != nil {
		return err
	}
	if len(vers) == 0 {
		return ErrIncompatible
	}
	// Fail OPEN when no build states a version_type at all: if Modrinth ever
	// renames or drops the field, reading "" as "not release" would refuse
	// every add on the platform in one go. The blast radii are not symmetric —
	// a wrong refusal breaks every customer's Plugins tab, a wrong pass costs
	// one server a failed start that internal/diag already names by plugin.
	// Transport failures are a different question and stay fail-closed above.
	typed, stable := false, false
	for _, v := range vers {
		if v.VersionType == "" {
			continue
		}
		typed = true
		if v.VersionType == "release" {
			stable = true
			break
		}
	}
	if typed && !stable {
		return ErrPrereleaseOnly
	}
	return nil
}

// buildsFor is the file-level question itzg itself asks when it resolves
// MODRINTH_PROJECTS: every build of ref for this server's loaders and exact
// Minecraft version, newest first (Modrinth's order). Shared by
// ProjectInstallable and ProjectBuild so the two can never ask different
// questions of the same project.
//
// An add asks it twice about the project being added — the compatibility gate,
// then the dependency read — so a successful answer is kept for buildsTTL and
// the second costs no request: on a cold cache each is otherwise one more call
// inside the gate's budget, against Modrinth's per-IP rate limit. Callers only
// read the slice. Failures are not kept.
func (m *modrinth) buildsFor(ctx context.Context, ref, serverType, mcVersion string) ([]mrVersion, error) {
	key := ref + "|" + serverType + "|" + mcVersion
	if vers, ok := m.keptBuilds(key); ok {
		return vers, nil
	}
	loaders, err := json.Marshal(loadersFor(serverType))
	if err != nil {
		return nil, err
	}
	games, err := json.Marshal([]string{mcVersion})
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("loaders", string(loaders))
	q.Set("game_versions", string(games))
	var vers []mrVersion
	if err := m.get(ctx, "/v2/project/"+url.PathEscape(ref)+"/version?"+q.Encode(), &vers); err != nil {
		return nil, err
	}
	m.keepBuilds(key, vers)
	return vers, nil
}

func (m *modrinth) keptBuilds(key string) ([]mrVersion, bool) {
	m.buildsMu.Lock()
	defer m.buildsMu.Unlock()
	a, ok := m.builds[key]
	if !ok || m.clock().Sub(a.at) >= buildsTTL {
		return nil, false
	}
	return a.vers, true
}

// keepBuilds stores one answer and drops every expired one, so the map holds
// no more than the last buildsTTL's worth of adds.
func (m *modrinth) keepBuilds(key string, vers []mrVersion) {
	m.buildsMu.Lock()
	defer m.buildsMu.Unlock()
	now := m.clock()
	if m.builds == nil {
		m.builds = map[string]buildsAnswer{}
	}
	for k, a := range m.builds {
		if now.Sub(a.at) >= buildsTTL {
			delete(m.builds, k)
		}
	}
	m.builds[key] = buildsAnswer{at: now, vers: vers}
}

func (m *modrinth) clock() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// ProjectBuild reads the build itzg installs for ref on this server and what
// it requires (cnt-01). Chunky's Fabric builds require Fabric API; nothing read
// that, so an add wrote chunky alone and Fabric Loader refused the next start.
//
// Which build: a pin names one by id or version number; otherwise the newest
// release, which is what itzg's versionType=release resolution lands on (and
// with no version_type on any build, the newest build — ProjectInstallable's
// fail-open). A pin that is not one of this server's builds is a build we
// cannot read: no requirements are claimed for it.
func (m *modrinth) ProjectBuild(ctx context.Context, ref, versionSpec, serverType, mcVersion string) (Build, error) {
	if !Checkable(serverType, mcVersion) {
		return Build{}, nil
	}
	vers, err := m.buildsFor(ctx, ref, serverType, mcVersion)
	if err != nil {
		return Build{}, err
	}
	if len(vers) == 0 {
		return Build{}, ErrIncompatible
	}
	var b Build
	seenFile := map[string]bool{}
	for _, v := range vers {
		for _, f := range v.Files {
			if f.Filename != "" && !seenFile[f.Filename] {
				seenFile[f.Filename] = true
				b.FileNames = append(b.FileNames, f.Filename)
			}
		}
	}
	chosen, err := pickBuild(vers, versionSpec)
	if err != nil || chosen == nil {
		return b, err
	}
	family := loadersFor(serverType)
	for _, l := range chosen.Loaders {
		if !containsFold(family, l) {
			b.ForeignLoaders = true
			break
		}
	}
	seenProject := map[string]bool{}
	for _, d := range chosen.Dependencies {
		if d.DependencyType != "required" {
			continue
		}
		req := Requirement{ProjectID: d.ProjectID}
		switch {
		case d.ProjectID != "":
		case d.VersionID != "":
			id, err := m.versionProject(ctx, d.VersionID)
			switch {
			case err == nil:
				req.ProjectID = id
			case errors.Is(err, ErrNotFound):
				req.External = "version " + d.VersionID
			default:
				return Build{}, err
			}
		case d.FileName != "":
			req.External = d.FileName
		default:
			continue // a "required" entry naming nothing names nothing to install
		}
		if req.ProjectID != "" {
			if seenProject[req.ProjectID] {
				continue
			}
			seenProject[req.ProjectID] = true
		}
		b.Requires = append(b.Requires, req)
	}
	return b, nil
}

// ProjectVersions is buildsFor as a pin list: the same builds itzg chooses among
// for this server, in Modrinth's newest-first order, pre-releases included.
// Never partial: /v2/project/<id>/version is not paginated (live 2026-09-24:
// fabric-api lists 1203 versions on the project and the endpoint returned 1203).
func (m *modrinth) ProjectVersions(ctx context.Context, ref, serverType, mcVersion string) (VersionList, error) {
	vers, err := m.buildsFor(ctx, ref, serverType, mcVersion)
	if err != nil {
		return VersionList{}, err
	}
	out := make([]ModVersion, 0, len(vers))
	for _, v := range vers {
		out = append(out, ModVersion{ID: v.ID, Number: v.VersionNumber, Type: v.VersionType, Published: v.DatePublished})
	}
	return VersionList{Versions: out}, nil
}

// mrVersionTypeSpecs are the `project:<type>` forms itzg documents for
// MODRINTH_PROJECTS ("Select latest beta version | fabric-api:beta",
// docs/mods-and-plugins/modrinth.md): not a build but a channel, resolved with
// the loader and Minecraft checks itzg applies to an unpinned entry.
var mrVersionTypeSpecs = map[string]bool{"release": true, "beta": true, "alpha": true}

// PinFits: an id or a version number of one of buildsFor's builds — the full
// list for this loader and version — or a version-type channel that has at
// least one build of that type here. A channel is not a build, so it comes
// back as itself; an empty channel ("release" where every build is a beta)
// is ErrPinNotABuild — itzg would have nothing to install for it.
func (m *modrinth) PinFits(ctx context.Context, ref, versionSpec, serverType, mcVersion string) (ModVersion, error) {
	vers, err := m.buildsFor(ctx, ref, serverType, mcVersion)
	if err != nil {
		return ModVersion{}, err
	}
	if mrVersionTypeSpecs[versionSpec] {
		for _, v := range vers {
			if v.VersionType == versionSpec {
				return ModVersion{ID: versionSpec, Number: versionSpec}, nil
			}
		}
		return ModVersion{}, ErrPinNotABuild
	}
	for _, v := range vers {
		if v.ID == versionSpec || v.VersionNumber == versionSpec {
			return ModVersion{ID: v.ID, Number: v.VersionNumber, Type: v.VersionType, Published: v.DatePublished}, nil
		}
	}
	return ModVersion{}, ErrPinNotABuild
}

// pickBuild chooses the build ProjectBuild describes; see there. nil with a
// nil error is a pin that matches none of vers.
func pickBuild(vers []mrVersion, versionSpec string) (*mrVersion, error) {
	if versionSpec != "" {
		for i := range vers {
			if vers[i].ID == versionSpec || vers[i].VersionNumber == versionSpec {
				return &vers[i], nil
			}
		}
		return nil, nil
	}
	typed := false
	for _, v := range vers {
		if v.VersionType != "" {
			typed = true
			break
		}
	}
	if !typed {
		return &vers[0], nil
	}
	for i := range vers {
		if vers[i].VersionType == "release" {
			return &vers[i], nil
		}
	}
	return nil, ErrPrereleaseOnly
}

// versionProject resolves a version id to the project it belongs to.
func (m *modrinth) versionProject(ctx context.Context, versionID string) (string, error) {
	var v struct {
		ProjectID string `json:"project_id"`
	}
	if err := m.get(ctx, "/v2/version/"+url.PathEscape(versionID), &v); err != nil {
		return "", err
	}
	if v.ProjectID == "" {
		return "", ErrNotFound
	}
	return v.ProjectID, nil
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// BuildHistory asks the question ProjectInstallable asks without its
// game_versions filter: every build of the project for this server's loaders.
// The version_type rule mirrors ProjectInstallable's fail-open: when no build
// states a type at all, none is called a pre-release; otherwise only
// "release" builds are stable.
func (m *modrinth) BuildHistory(ctx context.Context, ref, serverType string) (BuildHistory, error) {
	want := loadersFor(serverType)
	if want == nil {
		return BuildHistory{}, fmt.Errorf("catalog: no loader model for server type %q", serverType)
	}
	loaders, err := json.Marshal(want)
	if err != nil {
		return BuildHistory{}, err
	}
	q := url.Values{}
	q.Set("loaders", string(loaders))
	var vers []mrVersion
	if err := m.get(ctx, "/v2/project/"+url.PathEscape(ref)+"/version?"+q.Encode(), &vers); err != nil {
		return BuildHistory{}, err
	}
	typed := false
	for _, v := range vers {
		if v.VersionType != "" {
			typed = true
			break
		}
	}
	var all, stable []string
	for _, v := range vers {
		all = append(all, v.GameVersions...)
		if !typed || v.VersionType == "release" {
			stable = append(stable, v.GameVersions...)
		}
	}
	return BuildHistory{Builds: len(vers), NewestStable: newestRelease(stable), NewestAny: newestRelease(all)}, nil
}

// projectFacets builds the facet expression shared by search and browse.
// Paper/Purpur take plugins; loaders take mods ("categories" carries loaders).
// The search index derives project_type "plugin" from plugin loaders, and the
// project_type:mod facet EXCLUDES those projects even though the hit body still
// reports "mod" (live probe 2026-07-19). The loader facet stays alongside it:
// plugin alone also matches velocity/bungee/sponge-only projects that won't run
// here. extra is appended verbatim when non-empty (browse's category facet).
//
// Mod loaders also get ["server_side!=unsupported"]: without it browse on a
// FORGE 1.20.1 server listed 7 client-side-only mods in its top 20 (Entity
// Culling, ImmediatelyFast, Continuity, …), each marked server_side
// "unsupported" by its own project page; with it the same query returned 20
// hits and 0 such (live /v2/search, 2026-09-23). The modpack search above
// filters on the same field.
func projectFacets(serverType, mcVersion, extra string) string {
	loaderFacet := ""
	projectType := "mod"
	switch serverType {
	case "PAPER":
		projectType = "plugin"
		loaderFacet = `["categories:paper","categories:spigot","categories:bukkit"]`
	case "PURPUR":
		projectType = "plugin"
		loaderFacet = `["categories:purpur","categories:paper","categories:spigot","categories:bukkit"]`
	case "FORGE":
		loaderFacet = `["categories:forge"]`
	case "NEOFORGE":
		loaderFacet = `["categories:neoforge"]`
	case "FABRIC":
		loaderFacet = `["categories:fabric"]`
	}
	facets := `[["project_type:` + projectType + `"]`
	if loaderFacet != "" {
		facets += `,` + loaderFacet
	}
	if mcVersion != "" && mcVersion != "LATEST" {
		facets += `,["versions:` + mcVersion + `"]`
	}
	if InstallKind(serverType) == "mod" {
		facets += `,["server_side!=unsupported"]`
	}
	if extra != "" {
		facets += `,` + extra
	}
	return facets + `]`
}

// BrowseProjects lists projects for this server without a text query, most
// downloaded first. This is the answer to "what is there?", which the search box
// alone cannot give: it requires already knowing the name. Measured 2026-08-10
// (method, queries and its known false-negative caveat in
// docs/superpowers/specs/2026-08-10-plugin-browse-and-provenance-design.md):
// 82% of the 427 catalog-managed install rows on this fleet arrived as
// hand-uploaded jars (350 of 427, counting all three sources), while 63 of
// 73 distinct uploaded plugins were in this catalog all along.
//
// No slug fallback here, unlike search: there is no name to probe. When the
// index is down browse simply has nothing to show, and the caller says so.
func (m *modrinth) BrowseProjects(ctx context.Context, category, serverType, mcVersion string) (ProjectResults, error) {
	extra := ""
	if category != "" {
		extra = `["categories:` + category + `"]`
	}
	q := url.Values{}
	q.Set("query", "")
	q.Set("limit", "20")
	q.Set("index", "downloads")
	q.Set("facets", projectFacets(serverType, mcVersion, extra))

	browseCtx, cancel := context.WithTimeout(ctx, m.searchLeg)
	defer cancel()
	var resp mrSearchResp
	if err := m.get(browseCtx, "/v2/search?"+q.Encode(), &resp); err != nil {
		return ProjectResults{}, err
	}
	out := make([]Project, 0, len(resp.Hits))
	for _, h := range resp.Hits {
		out = append(out, Project{
			Platform: "MODRINTH", ID: h.ProjectID, Slug: h.Slug, Name: h.Title,
			IconURL: h.IconURL, Description: h.Description,
		})
	}
	return ProjectResults{Hits: out}, nil
}

func (m *modrinth) SearchProjects(ctx context.Context, query, serverType, mcVersion string) (ProjectResults, error) {
	facets := projectFacets(serverType, mcVersion, "")
	q := url.Values{}
	q.Set("query", query)
	q.Set("limit", "20")
	q.Set("facets", facets)
	var resp mrSearchResp
	searchCtx, cancel := context.WithTimeout(ctx, m.searchLeg)
	searchErr := m.get(searchCtx, "/v2/search?"+q.Encode(), &resp)
	cancel()
	out := make([]Project, 0, len(resp.Hits))
	if searchErr == nil {
		for _, h := range resp.Hits {
			out = append(out, Project{
				Platform: "MODRINTH", ID: h.ProjectID, Slug: h.Slug, Name: h.Title,
				IconURL: h.IconURL, Description: h.Description,
			})
		}
		if len(out) > 0 {
			// Modrinth allows 300 req/min per IP and the panel searches on every
			// debounced keystroke — the probe stays off the happy path.
			return ProjectResults{Hits: out}, nil
		}
	}
	// Nothing to show: either the search index is down or it scored the exact
	// name at zero. Both are answerable from the project endpoint.
	if hit := m.slugFallback(ctx, query, serverType, mcVersion); hit != nil {
		return ProjectResults{Hits: []Project{*hit}, Degraded: searchErr != nil}, nil
	}
	if searchErr != nil {
		return ProjectResults{}, searchErr
	}
	return ProjectResults{Hits: out}, nil
}

// ProjectAliases returns the two names Modrinth answers to for one project: its
// canonical id and its slug. /v2/project/<ref> accepts either form and reports
// both, so one call settles the identity whichever name the caller holds.
//
// Why this exists: MODRINTH_PROJECTS carrying BOTH names of one project kills
// the container. itzg's bulk lookup asks /v2/projects for N refs, Modrinth
// answers with N-1 projects (it returns a project once, however many of its
// names were asked for), and the leftover key comes back as
// "Project(s) could not be located: [<id>]" — mc-image-helper aborts, exit 2,
// before Java. yew-smp, 2026-08-28: Multiverse-Core added as 3wmN97b8 and
// again as multiverse-core, and a 35-minute-old server never started again.
//
// This deliberately does NOT reuse slugFallback: that one filters by loader and
// MC version, which is the right question for a search hit and the wrong one
// here — a project's identity does not depend on which server is asking, and
// dropping it for incompatibility would report "no such project" where the
// truthful answer is "the same project you already have".
func (m *modrinth) ProjectAliases(ctx context.Context, ref string) (ProjectIdentity, error) {
	var p mrProject
	if err := m.get(ctx, "/v2/project/"+url.PathEscape(ref), &p); err != nil {
		return ProjectIdentity{}, err
	}
	if p.ID == "" {
		// 200 with no id is a non-answer, not a project that has no identity.
		return ProjectIdentity{}, ErrNotFound
	}
	return ProjectIdentity{ID: p.ID, Slug: p.Slug}, nil
}

// ProjectInfo reads the same /v2/project/<ref> object ProjectAliases does, plus
// the title and server_side. Deliberately not loader- or version-filtered, for
// ProjectAliases' reason: none of these depend on which server asks.
func (m *modrinth) ProjectInfo(ctx context.Context, ref string) (ProjectInfo, error) {
	var p mrProject
	if err := m.get(ctx, "/v2/project/"+url.PathEscape(ref), &p); err != nil {
		return ProjectInfo{}, err
	}
	if p.ID == "" {
		return ProjectInfo{}, ErrNotFound
	}
	return ProjectInfo{
		ProjectIdentity: ProjectIdentity{ID: p.ID, Slug: p.Slug},
		Title:           p.Title,
		ClientOnly:      p.clientOnly(),
	}, nil
}
