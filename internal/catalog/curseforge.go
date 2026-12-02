package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CurseForge API: gameId 432 = Minecraft; classIds: 4471 modpacks, 6 mods,
// 5 bukkit plugins. Auth via x-api-key header.
const (
	cfGameMinecraft = "432"
	cfClassModpacks = "4471"
	cfClassMods     = "6"
	cfClassPlugins  = "5"
)

// cfClassModsID / cfClassPluginsID are cfClassMods / cfClassPlugins as
// integers. The string constants above are query-string VALUES (CF's search
// endpoint wants classId passed as text); /v1/mods/<id> answers back with
// `"classId": <int>` (see cfProjectResp) — a JSON number, not a string. Two
// constants instead of a strconv.Itoa(cfClassMods)-style call at each compare
// site keeps the comparison a plain int==int rather than a stringly-typed one.
const (
	cfClassModsID    = 6
	cfClassPluginsID = 5
)

type curseforge struct {
	base, key string
	http      *http.Client
}

func newCurseForge(base, key string) *curseforge {
	return &curseforge{base: base, key: key, http: &http.Client{Timeout: 10 * time.Second}}
}

func (c *curseforge) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", c.key)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("curseforge %s: status %d", path, res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

type cfSearchResp struct {
	Data []struct {
		ID            int64  `json:"id"`
		Slug          string `json:"slug"`
		Name          string `json:"name"`
		Summary       string `json:"summary"`
		DownloadCount int64  `json:"downloadCount"`
		Logo          struct {
			ThumbnailURL string `json:"thumbnailUrl"`
		} `json:"logo"`
	} `json:"data"`
}

func (c *curseforge) search(ctx context.Context, classID, query string) (cfSearchResp, error) {
	q := url.Values{}
	q.Set("gameId", cfGameMinecraft)
	q.Set("classId", classID)
	q.Set("searchFilter", query)
	q.Set("pageSize", "20")
	q.Set("sortField", "2") // popularity
	q.Set("sortOrder", "desc")
	var resp cfSearchResp
	err := c.get(ctx, "/v1/mods/search?"+q.Encode(), &resp)
	return resp, err
}

func (c *curseforge) SearchModpacks(ctx context.Context, query string) ([]Modpack, error) {
	resp, err := c.search(ctx, cfClassModpacks, query)
	if err != nil {
		return nil, err
	}
	out := make([]Modpack, 0, len(resp.Data))
	for _, d := range resp.Data {
		out = append(out, Modpack{
			Platform: "CURSEFORGE", ID: strconv.FormatInt(d.ID, 10), Slug: d.Slug, Name: d.Name,
			IconURL: d.Logo.ThumbnailURL, Description: d.Summary, Downloads: d.DownloadCount,
		})
	}
	return out, nil
}

type cfFilesResp struct {
	Data       []cfFile `json:"data"`
	Pagination struct {
		TotalCount int `json:"totalCount"`
	} `json:"pagination"`
}

// cfFileResp mirrors GET /v1/mods/<id>/files/<fileId> — one file.
type cfFileResp struct {
	Data cfFile `json:"data"`
}

type cfFile struct {
	ID           int64    `json:"id"`
	ModID        int64    `json:"modId"`
	DisplayName  string   `json:"displayName"`
	GameVersions []string `json:"gameVersions"` // mixes MC versions and loader names
	// ReleaseType is CF's FileReleaseType: 1=Release, 2=Beta, 3=Alpha
	// (docs.curseforge.com/rest-api, read 2026-09-24).
	ReleaseType int       `json:"releaseType"`
	FileDate    time.Time `json:"fileDate"`
}

// cfReleaseType maps FileReleaseType onto Modrinth's words, "" for a value the
// docs do not define.
func cfReleaseType(t int) string {
	switch t {
	case 1:
		return "release"
	case 2:
		return "beta"
	case 3:
		return "alpha"
	}
	return ""
}

// cfProjectResp mirrors GET /v1/mods/<id> — the project itself, not its files.
// Only the field ProjectInstallable needs is decoded; live probe 2026-08-04
// confirms classId is the only top-level key that identifies what kind of
// thing a project IS (worldedit id 31043 -> classId 5; jei id 238222 ->
// classId 6).
type cfProjectResp struct {
	Data struct {
		ClassID int `json:"classId"`
	} `json:"data"`
}

// classID fetches the CF classId for a project — 5 for bukkit plugins, 6 for
// mods (cfClassPluginsID / cfClassModsID). See ProjectInstallable for why this
// is required before trusting a files match.
//
// A 200 whose body carries no classId is a NON-ANSWER, not a class: an empty
// envelope, an error page from the Worker proxy, a CF response-shape change.
// Decoding any of those yields the zero int, which equals neither 5 nor 6 — so
// returning (0, nil) handed the caller a class mismatch, i.e. a VERDICT about a
// project we never evaluated, which Service.ProjectInstallable then cached for
// 10 minutes. It is returned as a transport-class error instead: the caller
// fails closed (Unavailable, "try again"), and nothing is cached.
func (c *curseforge) classID(ctx context.Context, id string) (int, error) {
	var resp cfProjectResp
	if err := c.get(ctx, "/v1/mods/"+url.PathEscape(id), &resp); err != nil {
		return 0, err
	}
	if resp.Data.ClassID == 0 {
		return 0, fmt.Errorf("curseforge /v1/mods/%s: response carries no classId", id)
	}
	return resp.Data.ClassID, nil
}

// resolveID maps a slug to the numeric mod id (we store slugs — CF_SLUG in the
// env-builder — but the files endpoint needs the id). Numeric input passes through.
func (c *curseforge) resolveID(ctx context.Context, project string) (string, error) {
	if _, err := strconv.ParseInt(project, 10, 64); err == nil {
		return project, nil
	}
	q := url.Values{}
	q.Set("gameId", cfGameMinecraft)
	q.Set("classId", cfClassModpacks)
	q.Set("slug", project)
	var resp cfSearchResp
	if err := c.get(ctx, "/v1/mods/search?"+q.Encode(), &resp); err != nil {
		return "", err
	}
	if len(resp.Data) == 0 {
		return "", ErrNotFound
	}
	return strconv.FormatInt(resp.Data[0].ID, 10), nil
}

func (c *curseforge) ModpackVersions(ctx context.Context, project string) ([]PackVersion, error) {
	id, err := c.resolveID(ctx, project)
	if err != nil {
		return nil, err
	}
	var resp cfFilesResp
	// 50 newest files only — older pack versions resolve as ErrNotFound (known horizon, panel only offers listed versions).
	if err := c.get(ctx, "/v1/mods/"+url.PathEscape(id)+"/files?pageSize=50", &resp); err != nil {
		return nil, err
	}
	out := make([]PackVersion, 0, len(resp.Data))
	for _, f := range resp.Data {
		loader, mc := "", ""
		for _, gv := range f.GameVersions {
			if mapped := mapLoader(gv); mapped != "" {
				loader = mapped
			} else if mc == "" {
				mc = gv
			}
		}
		// CF tags the loader inconsistently: old packs (SkyFactory 4 @1.12.2) and
		// even some newer files (SkyFactory One @1.16.5) list only the MC version.
		// CF is Forge-centric and itzg infers the real loader from the pack
		// manifest at install, so default untagged modpacks to FORGE rather than
		// leave them loaderless (the panel drops loaderless versions).
		if loader == "" {
			loader = "FORGE"
		}
		out = append(out, PackVersion{ID: strconv.FormatInt(f.ID, 10), Name: f.DisplayName, McVersion: mc, Loader: loader})
	}
	return out, nil
}

func (c *curseforge) SearchProjects(ctx context.Context, query, serverType, _ string) (ProjectResults, error) {
	classID := cfClassMods
	if serverType == "PAPER" || serverType == "PURPUR" {
		classID = cfClassPlugins
	}
	// CF's core search API tokenizes CamelCase names ("WorldEdit for Bukkit" →
	// world/edit), so the single-word form users type ("worldedit") returns
	// zero from searchFilter while the CF website — a different fuzzy backend
	// the core API doesn't expose — finds the project (live probe 2026-07-19).
	// Compensate: probe the exact slug too and put that hit first. The probe
	// is best-effort — its failure must not take down the text search.
	out := make([]Project, 0, 21)
	seen := map[string]bool{}
	if slug := slugCandidate(query); slug != "" {
		q := url.Values{}
		q.Set("gameId", cfGameMinecraft)
		q.Set("classId", classID)
		q.Set("slug", slug)
		var probe cfSearchResp
		if err := c.get(ctx, "/v1/mods/search?"+q.Encode(), &probe); err == nil {
			for _, d := range probe.Data {
				id := strconv.FormatInt(d.ID, 10)
				seen[id] = true
				out = append(out, Project{
					Platform: "CURSEFORGE", ID: id, Slug: d.Slug, Name: d.Name,
					IconURL: d.Logo.ThumbnailURL, Description: d.Summary,
				})
			}
		}
	}
	resp, err := c.search(ctx, classID, query)
	if err != nil {
		// a slug-probe hit is still a useful answer when the text search is down
		// — but it is only the exact name, so it travels flagged as degraded
		if len(out) > 0 {
			return ProjectResults{Hits: out, Degraded: true}, nil
		}
		return ProjectResults{}, err
	}
	for _, d := range resp.Data {
		id := strconv.FormatInt(d.ID, 10)
		if seen[id] {
			continue
		}
		out = append(out, Project{
			Platform: "CURSEFORGE", ID: id, Slug: d.Slug, Name: d.Name,
			IconURL: d.Logo.ThumbnailURL, Description: d.Summary,
		})
	}
	return ProjectResults{Hits: out}, nil
}

// BrowseProjects is not wired for CurseForge: its category ids are a different
// namespace from Modrinth's category slugs, and the panel only offers browse on
// the Modrinth rail. Refusing beats answering with a differently-shaped list.
func (c *curseforge) BrowseProjects(_ context.Context, _, _, _ string) (ProjectResults, error) {
	return ProjectResults{}, ErrBrowseUnsupported
}

// cfLoaderNames maps our server TYPE to the loader tags CurseForge writes into a
// mod file's gameVersions array. Used only for the FORGE/NEOFORGE/FABRIC rail —
// see ProjectInstallable for why the plugin rail (PAPER/PURPUR) never calls
// this: classId=5 files carry no loader tag to look up.
//
// Deliberately NOT shared with modrinth.go's loadersFor, despite today's values
// matching: those are Modrinth's `loaders` field, these are free-text tags CF
// mixes into gameVersions. Two upstreams, two vocabularies — folding them into
// one table would make a CF tag rename silently change Modrinth's behaviour.
func cfLoaderNames(serverType string) []string {
	switch serverType {
	case "FORGE":
		return []string{"forge"}
	case "NEOFORGE":
		return []string{"neoforge"}
	case "FABRIC":
		return []string{"fabric"}
	}
	return nil
}

// ProjectInstallable reports whether CF has a file for this server's MC version
// (and, on the mod rail, loader) it can run — AND whether the project is even
// the right kind of thing (plugin vs. mod) for the rail asking.
//
// The files predicate is ASYMMETRIC between the two rails, because CF's own
// vocabulary is asymmetric — confirmed by a live probe against the CF API
// through our Worker proxy, 2026-08-04:
//
//   - classId=5, bukkit plugins (PAPER/PURPUR rail): gameVersions carries ONLY
//     MC version strings; the loader ("Bukkit") appears solely in displayName,
//     never as a gameVersions element. Measured: worldedit (id 31043) file
//     "WorldEdit 7.4.4 (Bukkit for 1.21.4-26.2)" -> gameVersions
//     ["1.21.8","1.21.4","1.21.5","1.21.7","1.21.6","1.21.9","1.21.10",
//     "1.21.11","26.1.1","26.1","26.1.2","26.2"] — no loader token anywhere in
//     that array. The symmetric predicate this replaced (mcOK && loaderOK for
//     every server type) made loaderOK unreachable for CF plugins, which
//     silently refused EVERY CurseForge plugin, including this exact WorldEdit
//     file that genuinely has 14 files for 1.21.11. An MC-version match alone
//     is therefore a sound "installable" — PROVIDED the project has already
//     been confirmed classId=5 (see below; a bare MC-version match on an
//     unchecked project is not sound, and was a Critical review finding).
//   - classId=6, mods (FORGE/NEOFORGE/FABRIC rail): gameVersions DOES carry a
//     loader tag, alongside "Client"/"Server" environment tags that are
//     neither a version nor a loader and must not be matched as either.
//     Measured: jei file "15.48.0.179 for Forge 1.20.1" -> gameVersions
//     ["Client","1.20.1","Forge","Server"]; its sibling file "15.48.0.179 for
//     Fabric 1.20.1" -> ["Client","Fabric","1.20.1","Server"]. Both match MC
//     version 1.20.1 — only the loader tag tells them apart. Dropping the
//     loader check on this rail would let the Forge file satisfy a Fabric
//     server (or a Sodium NeoForge build satisfy Forge/Fabric).
//
// Do not "simplify" these back into one mcOK&&loaderOK check: the plugin rail
// has no loader vocabulary to check against, and requiring one there is the
// exact bug this comment documents.
//
// CLASS CHECK (review round 2, 2026-08-04): the plugin-rail shortcut above —
// "MC-version match alone is sufficient" — is only sound if the project is
// actually classId=5. Nothing about the files endpoint enforces that; the
// project id is caller-supplied. Concretely: cfCompatServer's fixture 333 is
// a classId=6 mod whose Forge-tagged file's gameVersions contains "1.20.1" —
// before this check, ProjectInstallable(ctx, "333", "PAPER", "1.20.1") walked
// straight into `if pluginRail { return nil }` and reported a Forge-only mod
// installable on a Paper server. The panel is safe in practice (its CF ids
// come from a classId-scoped SearchProjects call), so the exposure was the
// public API/CLI/MCP surface, where a caller can pass any numeric id. Fixed
// by fetching GET /v1/mods/<id> (classID, above) and requiring it match the
// rail's expected class (cfClassPluginsID for PAPER/PURPUR, cfClassModsID for
// FORGE/NEOFORGE/FABRIC) BEFORE trusting any files match — checked first both
// because it saves the files call on a mismatch and because it is the order a
// human would reason in ("is this even a plugin?" before "does it fit?").
// Live probe, 2026-08-04: GET /v1/mods/31043 -> classId 5 (WorldEdit for
// Bukkit); GET /v1/mods/238222 -> classId 6 (Just Enough Items (JEI)). A class
// mismatch is ErrWrongProjectKind — a verdict, not a transport error: it is an
// honest statement about the project ("this is not a plugin, your server takes
// plugins"), and reporting it as a transient failure would tell the customer
// "try again in a minute" about something retrying can never fix. It is
// equally NOT ErrIncompatible, whose sentence ("no build for PAPER 1.21.11")
// would be false here: the project may have that exact build; it is the wrong
// kind of thing. A failure to FETCH the class — network, 5xx, or a 200 whose
// body carries no classId (see classID above) — stays a transport error, and
// the caller still fails closed, same as for a files-request failure.
//
// The request carries gameVersion=<mcVersion> (ADR-0062 §2) alongside the
// pageSize=50 cap: without a server-side version filter, only the 50 most
// recently added files are scanned, so a project that has shipped many builds
// since the customer's MC version would be falsely reported as incompatible.
// The same 2026-08-04 probe confirmed gameVersion IS honoured server-side on
// this endpoint: worldedit's file count dropped 50 -> 14 and placeholderapi's
// dropped 1 -> 0 when gameVersion=1.21.11 was applied. Not a no-op.
//
// Note on refs: this rail takes the NUMERIC project id only. resolveID's slug
// search is scoped to the MODPACK class, so a slug for a mod or plugin never
// looked where the project lives and came back ErrNotFound — telling the
// customer "X was not found on curseforge" about a project we never searched
// for. (The branch measured the weakness directly: luckperms is not found by
// slug under classId=5 at all.) A slug is therefore refused with
// ErrCFNumericIDRequired, which is a true statement about what we require.
// Panel-added CF mods always carry the numeric id, so that path is unaffected.
func (c *curseforge) ProjectInstallable(ctx context.Context, ref, serverType, mcVersion string) error {
	if !Checkable(serverType, mcVersion) {
		return nil
	}
	if _, err := strconv.ParseInt(ref, 10, 64); err != nil {
		return ErrCFNumericIDRequired
	}
	id := ref
	pluginRail := InstallKind(serverType) == "plugin"
	wantClass := cfClassModsID
	if pluginRail {
		wantClass = cfClassPluginsID
	}
	gotClass, err := c.classID(ctx, id)
	if err != nil {
		return err
	}
	if gotClass != wantClass {
		// Not ErrIncompatible: this project may have plenty of builds for this
		// Minecraft version — it is simply a mod (or a modpack, class 4471)
		// offered to a server that takes plugins, or the reverse.
		return ErrWrongProjectKind
	}
	files, err := c.filesFor(ctx, id, mcVersion)
	if err != nil {
		return err
	}
	for _, f := range files {
		if cfFileFits(f, serverType, mcVersion) {
			return nil
		}
	}
	return ErrIncompatible
}

// filesFor is the files question ProjectInstallable asks — the 50 newest files
// of a project filtered server-side to one Minecraft version — shared with
// ProjectVersions so the pin list is drawn from the same files the gate saw.
func (c *curseforge) filesFor(ctx context.Context, id, mcVersion string) ([]cfFile, error) {
	q := url.Values{}
	q.Set("pageSize", "50")
	q.Set("gameVersion", mcVersion)
	var resp cfFilesResp
	if err := c.get(ctx, "/v1/mods/"+url.PathEscape(id)+"/files?"+q.Encode(), &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// cfFileFits is the per-file predicate documented on ProjectInstallable: the MC
// version must be listed, and on the mod rail a loader tag must match too.
func cfFileFits(f cfFile, serverType, mcVersion string) bool {
	mcOK := false
	for _, gv := range f.GameVersions {
		if gv == mcVersion {
			mcOK = true
			break
		}
	}
	if !mcOK {
		return false
	}
	if InstallKind(serverType) == "plugin" {
		return true
	}
	for _, gv := range f.GameVersions {
		for _, w := range cfLoaderNames(serverType) {
			if strings.EqualFold(gv, w) {
				return true
			}
		}
	}
	return false
}

// cfModLoaderType is CF's ModLoaderType for the files filter (1=Forge,
// 4=Fabric, 6=NeoForge; docs.curseforge.com/rest-api, read 2026-09-24). 0 for
// the plugin rail, whose files carry no loader tag to filter on.
func cfModLoaderType(serverType string) int {
	switch serverType {
	case "FORGE":
		return 1
	case "FABRIC":
		return 4
	case "NEOFORGE":
		return 6
	}
	return 0
}

// cfVersionPages bounds how many 50-file pages ProjectVersions reads. The list
// is for a person choosing a build; past 200 files it says it is partial
// rather than spending more of the add's time budget.
const cfVersionPages = 4

// ProjectVersions lists the files ProjectInstallable would accept, newest
// first. The files endpoint pages at 50, so it is read page by page, filtered
// server-side by version and loader (cfFileFits still decides), and Partial
// reports files left unread. Same numeric-id rule; no class check — listing
// builds is not a question about what kind of project it is.
func (c *curseforge) ProjectVersions(ctx context.Context, ref, serverType, mcVersion string) (VersionList, error) {
	if _, err := strconv.ParseInt(ref, 10, 64); err != nil {
		return VersionList{}, ErrCFNumericIDRequired
	}
	var out []ModVersion
	read, total := 0, 0
	for page := 0; page < cfVersionPages; page++ {
		q := url.Values{}
		q.Set("pageSize", "50")
		q.Set("index", strconv.Itoa(page*50))
		q.Set("gameVersion", mcVersion)
		if lt := cfModLoaderType(serverType); lt != 0 {
			q.Set("modLoaderType", strconv.Itoa(lt))
		}
		var resp cfFilesResp
		if err := c.get(ctx, "/v1/mods/"+url.PathEscape(ref)+"/files?"+q.Encode(), &resp); err != nil {
			return VersionList{}, err
		}
		total = resp.Pagination.TotalCount
		read += len(resp.Data)
		for _, f := range resp.Data {
			if cfFileFits(f, serverType, mcVersion) {
				out = append(out, ModVersion{
					ID: strconv.FormatInt(f.ID, 10), Number: f.DisplayName,
					Type: cfReleaseType(f.ReleaseType), Published: f.FileDate,
				})
			}
		}
		if len(resp.Data) < 50 || read >= total {
			break
		}
	}
	// CF's response order is not documented; the list promises newest first.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Published.After(out[j].Published) })
	return VersionList{Versions: out, Partial: read < total}, nil
}

// PinFits reads the one file the pin names — exact, however many files the
// project has — and applies ProjectInstallable's predicate to it.
func (c *curseforge) PinFits(ctx context.Context, ref, versionSpec, serverType, mcVersion string) (ModVersion, error) {
	if _, err := strconv.ParseInt(ref, 10, 64); err != nil {
		return ModVersion{}, ErrCFNumericIDRequired
	}
	if _, err := strconv.ParseInt(versionSpec, 10, 64); err != nil {
		return ModVersion{}, ErrCFFileIDRequired
	}
	var resp cfFileResp
	err := c.get(ctx, "/v1/mods/"+url.PathEscape(ref)+"/files/"+url.PathEscape(versionSpec), &resp)
	switch {
	case errors.Is(err, ErrNotFound):
		return ModVersion{}, ErrPinNotABuild // no such file: not a build of anything
	case err != nil:
		return ModVersion{}, err
	}
	f := resp.Data
	if strconv.FormatInt(f.ModID, 10) != ref || !cfFileFits(f, serverType, mcVersion) {
		return ModVersion{}, ErrPinNotABuild
	}
	return ModVersion{ID: versionSpec, Number: f.DisplayName, Type: cfReleaseType(f.ReleaseType), Published: f.FileDate}, nil
}

// ProjectAliases: on this rail a mod or plugin is referenced by its numeric
// project id and nothing else — resolveID's slug search covers the MODPACK
// class alone, and ProjectInstallable refuses a non-numeric ref outright with
// ErrCFNumericIDRequired. A CurseForge ref therefore has no second name it
// could collide with itself under, so the ref IS the identity and this needs no
// network call. Returning the ref rather than an error keeps the duplicate
// check platform-agnostic at the call site.
func (c *curseforge) ProjectAliases(_ context.Context, ref string) (ProjectIdentity, error) {
	return ProjectIdentity{ID: ref}, nil
}

// ProjectInfo: the identity is the ref (see ProjectAliases), and there is no
// project-level server-side answer to fetch — CurseForge tags client/server per
// FILE ("Client"/"Server" among a file's gameVersions, see ProjectInstallable),
// and not every file carries them. So this rail claims nothing: not client-only,
// no title. A file-level check would belong with the files scan, not here.
func (c *curseforge) ProjectInfo(_ context.Context, ref string) (ProjectInfo, error) {
	return ProjectInfo{ProjectIdentity: ProjectIdentity{ID: ref}}, nil
}

// BuildHistory is not modelled on this rail: without a gameVersion filter the
// files endpoint pages only the newest 50 files (see ModpackVersions), so any
// "newest supported" read off it would be a guess about the files it did not
// return. An error makes no claim; the caller keeps its plain sentence.
func (c *curseforge) BuildHistory(context.Context, string, string) (BuildHistory, error) {
	return BuildHistory{}, errors.New("catalog: curseforge build history is not modelled")
}

// ProjectBuild: dependencies are not modelled on this rail yet. A CF file
// carries a dependencies list with relationType (3 = required), but which file
// itzg picks for CURSEFORGE_FILES is its own resolution, and nothing here reads
// either — so no requirement is claimed, and the add goes in alone, exactly as
// it did before dependencies were read anywhere.
func (c *curseforge) ProjectBuild(context.Context, string, string, string, string) (Build, error) {
	return Build{}, nil
}
