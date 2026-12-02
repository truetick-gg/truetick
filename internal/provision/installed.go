package provision

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"mchost/internal/store"
)

// Installed describes a server jar that is ALREADY on this node's disk for a
// server — the thing that makes a network-free boot possible.
//
// Why this type exists: itzg re-resolves the jar from its vendor's API on every
// single container start (install-paper -> fill.papermc.io) and fails the boot
// when that API is down, even though the jar is sitting right there. On
// 2026-07-16 a stranger's 502 blocked a paying customer's wake twice. Knowing
// what is installed lets the wake path skip the network entirely.
type Installed struct {
	// Jar is the CONTAINER-side path of the server jar, e.g.
	// "/data/paper-1.21.11-132.jar" (the data dir is bind-mounted at /data).
	Jar string
	// Build is the vendor build id, e.g. "132". "" when the type has no build
	// concept. Informational — the boot decision never depends on it.
	Build string
}

// paperManifest is the subset of itzg's .papermc-manifest.json that we read.
// mc-image-helper's install-paper writes it after every successful install.
// Shape verified against the real file on prod (eu-1, jackworld, 2026-07-16).
type paperManifest struct {
	Files             []string `json:"files"`
	MinecraftVersion  string   `json:"minecraftVersion"`
	Build             int      `json:"build"`
	CustomDownloadURL *string  `json:"customDownloadUrl"`
}

// purpurManifest mirrors paperManifest; Purpur's build id is a string.
type purpurManifest struct {
	Files             []string `json:"files"`
	MinecraftVersion  string   `json:"minecraftVersion"`
	Build             string   `json:"build"`
	CustomDownloadURL *string  `json:"customDownloadUrl"`
}

// ReadInstalled reports the jar already installed in dataDir for srv, or nil
// when there is nothing we can prove safe to boot from — in which case the
// caller must let itzg run its normal, networked install path.
//
// version is the RESOLVED Minecraft version (see serverVersion), not srv.Version.
//
// Every uncertainty returns nil: no manifest (never baked), a version change
// since the install, a custom download URL, a missing jar file, unparseable
// JSON. Being wrong in this direction costs one networked install; being wrong
// in the other direction boots the customer's server on the wrong jar.
func ReadInstalled(dataDir string, srv store.Server, version string) *Installed {
	if srv.ModpackPlatform != "" {
		// Modpack installs are itzg's own manifest world (Modrinth/CF), with a
		// different failure profile and their own 48h API cache. Out of scope.
		return nil
	}
	if version == "" {
		return nil
	}
	typ := srv.Type
	if typ == "" {
		typ = "PAPER" // mirrors BuildEnv's default
	}
	// Read manifests and stat the jar through the jail (os.OpenRoot): a tenant
	// who symlinks a manifest or the jar out of their data dir must not be able
	// to make our boot-from-disk decision read a foreign file (finding sec-01).
	// A missing data dir returns nil, same as the pre-jail os.ReadFile error.
	j, err := openJail(dataDir)
	if err != nil {
		return nil
	}
	defer j.close()
	switch typ {
	case "PAPER":
		return readPaperInstalled(j, version)
	case "PURPUR":
		return readPurpurInstalled(j, version)
	case "VANILLA":
		return readVanillaInstalled(j, version)
	}
	return nil
}

// JarUpdatable reports whether the owner's update window reinstalls srv's
// server jar: the types whose newest build the API can probe first
// (mcbuilds.LatestFresh — Paper and Purpur, by an explicit version). Every
// other disk-booting jar (VANILLA; Paper/Purpur on the configured default
// version) keeps booting from disk inside the window too, because nothing
// could have checked its vendor was up; a server whose jar never boots from
// disk is unaffected either way.
func JarUpdatable(srv store.Server) bool {
	// LATEST and snapshots never boot from disk (ReadInstalled), so the window
	// has nothing to change for their jar, and Fill has no build list for them.
	if srv.ModpackPlatform != "" || !isConcreteRelease(srv.Version) {
		return false
	}
	switch srv.Type {
	case "", "PAPER", "PURPUR":
		return true
	}
	return false
}

func readPaperInstalled(j *jail, version string) *Installed {
	raw, err := j.readFile(".papermc-manifest.json")
	if err != nil {
		return nil
	}
	var m paperManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if m.CustomDownloadURL != nil || m.Build == 0 || len(m.Files) != 1 {
		return nil
	}
	if !strings.EqualFold(m.MinecraftVersion, version) {
		return nil // version changed under us; the jar on disk is the old one
	}
	jar := m.Files[0]
	if !isSafeJarName(jar) {
		return nil // manifest jar name isn't a plain file name — see isSafeJarName
	}
	if ok, err := j.exists(jar); err != nil || !ok {
		return nil // manifest lies (jar deleted by the user, restore, …)
	}
	return &Installed{Jar: "/data/" + jar, Build: strconv.Itoa(m.Build)}
}

func readPurpurInstalled(j *jail, version string) *Installed {
	raw, err := j.readFile(".purpur-manifest.json")
	if err != nil {
		return nil
	}
	var m purpurManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if m.CustomDownloadURL != nil || m.Build == "" || len(m.Files) != 1 {
		return nil
	}
	if !strings.EqualFold(m.MinecraftVersion, version) {
		return nil // version changed under us; the jar on disk is the old one
	}
	jar := m.Files[0]
	if !isSafeJarName(jar) {
		return nil // manifest jar name isn't a plain file name — see isSafeJarName
	}
	if ok, err := j.exists(jar); err != nil || !ok {
		return nil // manifest lies (jar deleted by the user, restore, …)
	}
	return &Installed{Jar: "/data/" + jar, Build: m.Build}
}

// modrinthManifest is the subset of itzg's .modrinth-manifest.json that we read.
// mc-image-helper's modrinth command writes it only after every project of the
// run resolved and downloaded (ModrinthCommand.call: processProjects, then
// Manifests.cleanup/apply), so a manifest on disk is the last run that fully
// succeeded. files[] and projects[] are not positionally aligned (see
// internal/api/modpresence_test.go) — each is only ever read as a set.
type modrinthManifest struct {
	Files    []string `json:"files"`
	Projects []string `json:"projects"`
}

// ModrinthOnDisk reports whether dataDir already holds exactly what itzg would
// install for projects — the MODRINTH_PROJECTS value BuildEnv produced — so
// the boot can skip mc-image-helper's modrinth run and with it every call to
// api.modrinth.com.
//
// Why this exists: that run re-resolves EVERY listed project against the API
// on every container start, and one request that hangs fails the whole boot.
// On 2026-09-26 (seen 15:40–15:55 UTC from na-1, na-3, eu-3 and off-fleet)
// Modrinth's API left about a third of uncached requests hanging past 25 s
// (24 of 68 probed); every server with Modrinth plugins, on any node, failed to
// start or wake with all of its jars sitting on disk (mahoganysmp: 29
// projects, 14 with a hung request and one answered 408).
//
// Skipping is only safe when nothing would change: a failed run deletes
// nothing, but a run with a CHANGED list is the only thing that removes a
// dropped project's jar (Manifests.cleanup) — which is why an empty list is
// never skipped either, and why every uncertainty returns false. Being wrong in
// this direction costs one networked install; being wrong in the other boots
// the server without a plugin the owner asked for.
//
// The list is not the whole input. itzg resolves each project for a loader
// and a game version, and installs datapacks into the world, none of which
// its manifest records — so the jars on disk may be the build for a version
// or loader the server has since left. That is what rc (modrinthContext)
// answers: when the context changes, it is recorded beside the manifest
// together with a hash of the manifest as it was then (recordModrinthContext),
// and the disk only counts once the manifest's CONTENT has changed since — a
// run in this context succeeded. Every successful run rewrites the manifest
// with a fresh timestamp (mc-image-helper BaseManifest, Manifests.save), and a
// failed run never touches it. Content, not mtime: a backup restore or a node
// move re-extracts the data dir and re-dates every file, which would make a
// manifest from the previous context look newer than the record.
//
// A non-concrete version (LATEST, a snapshot) never skips: the jar re-resolves
// to whatever is newest on every boot (ReadInstalled refuses it for the same
// reason), so the mods must follow it every time.
func ModrinthOnDisk(dataDir, projects string, rc modrinthContext) bool {
	want := refSet(projects)
	if len(want) == 0 {
		return false
	}
	if rc.Modpack == "" && !isConcreteRelease(rc.Version) {
		return false
	}
	j, err := openJail(dataDir)
	if err != nil {
		return false
	}
	defer j.close()
	var recorded modrinthContext
	raw, err := j.readFile(modrinthContextFile)
	if err != nil || json.Unmarshal(raw, &recorded) != nil || !recorded.same(rc) {
		return false
	}
	raw, err = j.readFile(".modrinth-manifest.json")
	if err != nil {
		return false
	}
	if manifestHash(raw) == recorded.ManifestBefore {
		return false // no run has succeeded since the context last changed
	}
	var m modrinthManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	have := refSet(strings.Join(m.Projects, ","))
	if len(have) != len(want) {
		return false
	}
	for ref := range want {
		if !have[ref] {
			return false
		}
	}
	// Every requested project yields at least one file, so a manifest that
	// lists projects but no files is not one itzg wrote after a good run.
	if len(m.Files) == 0 {
		return false
	}
	for _, f := range m.Files {
		rel := path.Clean(f)
		if rel == "." || path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") || strings.Contains(rel, `\`) {
			return false
		}
		if ok, err := j.exists(rel); err != nil || !ok {
			return false // a jar the owner deleted, a restore without it, …
		}
	}
	return true
}

// modrinthContextFile sits beside itzg's manifest in the data dir. It is ours,
// not itzg's; a tenant can edit it, which only lets them forge a skip for
// their own server — the same thing they can already do by editing jars.
const modrinthContextFile = ".mchost-modrinth-context.json"

// modrinthContext is what a modrinth run resolves projects against besides
// the list: the loader (from the server type, or the modpack's), the game
// version, and — for datapacks only — the world they land in.
//
// ManifestBefore is the manifest's hash (manifestHash) when this context was
// first recorded: a manifest still hashing to it was written in an earlier
// context. At is informational only; no decision reads it.
type modrinthContext struct {
	Type           string    `json:"type"`
	Version        string    `json:"version"`
	Level          string    `json:"level,omitempty"`
	Modpack        string    `json:"modpack,omitempty"`
	ManifestBefore string    `json:"manifestBefore"`
	At             time.Time `json:"at"`
}

func (c modrinthContext) same(o modrinthContext) bool {
	return c.Type == o.Type && c.Version == o.Version && c.Level == o.Level && c.Modpack == o.Modpack
}

// manifestHash identifies one manifest write; "none" stands for no manifest.
func manifestHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// recordModrinthContext stores rc as the context of the next modrinth run,
// with the manifest as it is right now, unless the same context is already
// recorded — ManifestBefore must stay the manifest from before the context
// changed, or re-recording after a good run would pin the new manifest as
// "not yet run".
func recordModrinthContext(dataDir string, rc modrinthContext, now time.Time) error {
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()
	var recorded modrinthContext
	raw, rerr := j.readFile(modrinthContextFile)
	if rerr == nil && json.Unmarshal(raw, &recorded) == nil && recorded.same(rc) {
		return nil
	}
	rc.ManifestBefore = "none"
	if m, err := j.readFile(".modrinth-manifest.json"); err == nil {
		rc.ManifestBefore = manifestHash(m)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err // can't tell what is on disk: leave the old record, which refuses the skip
	}
	rc.At = now
	content, err := json.Marshal(rc)
	if err != nil {
		return err
	}
	owner := modrinthContextFile
	if rerr != nil {
		owner = "."
	}
	return j.writeOwnedAtomic(modrinthContextFile, content, 0o644, j.ownerOf(owner))
}

// refSet splits a MODRINTH_PROJECTS value into its refs. itzg splits the same
// value on commas and newlines and trims each entry (normalizeOptionList).
func refSet(list string) map[string]bool {
	set := map[string]bool{}
	for _, r := range strings.FieldsFunc(list, func(c rune) bool { return c == ',' || c == '\n' }) {
		if r = strings.TrimSpace(r); r != "" {
			set[r] = true
		}
	}
	return set
}

// isSafeJarName reports whether name is a plain file name safe to use as a
// single jailed component for j.exists: no path separators and not "..".
//
// Two of ReadInstalled's three inputs are attacker-controlled: srv.Version
// (readVanillaInstalled derives the jar name from it; UpdateServerVersion only
// checks != "" — internal/api/service.go) and a manifest's Files[0] (/data is
// user-writable via the file manager, SFTP, and custom-jar upload — ADR-0031 —
// so the manifest itself can be hand-edited). isConcreteRelease's tolerant
// parseRelease (image.go, "tolerate odd suffixes") lets a crafted version like
// "1.21.11/../../../../etc/passwd" through as a concrete release, and a
// manifest jar name is never re-validated at all. The jail already refuses a
// name that escapes the data dir, but this guard keeps a multi-segment name from
// even reaching j.exists as a host-side file-existence oracle (the container-side
// boot just fails when the path is wrong, but the host shouldn't be answering
// "does this path exist" for an arbitrary owner-chosen string at all). Refusing
// costs one networked install, same as every other "can't prove it" case in
// this file.
func isSafeJarName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\`)
}

// readVanillaInstalled has no manifest to read: itzg names the jar
// deterministically and already skips the download when it exists. The only
// thing dragging Mojang into the boot is resolveVersion, which runs before that
// check — so we bypass the vanilla script entirely with TYPE=CUSTOM.
//
// Only concrete releases qualify: "LATEST" is a sentinel itzg resolves against
// Mojang on purpose, and pinning it to disk would silently freeze a server the
// owner asked to track the newest version.
func readVanillaInstalled(j *jail, version string) *Installed {
	if !isConcreteRelease(version) {
		return nil
	}
	jar := "minecraft_server." + strings.ReplaceAll(version, " ", "_") + ".jar"
	if !isSafeJarName(jar) {
		return nil // crafted version (see isSafeJarName) — refuse rather than prove anything
	}
	if ok, err := j.exists(jar); err != nil || !ok {
		return nil
	}
	return &Installed{Jar: "/data/" + jar}
}

// isConcreteRelease reports whether version names one exact release, i.e. not
// "LATEST", not a snapshot, not empty. Covers both the legacy "1.x[.y]" scheme
// and the "NN.x[.y]" scheme Minecraft jumped to at 26.1 (see
// isNewSchemeRelease / javaTagForVersion in image.go).
func isConcreteRelease(version string) bool {
	if version == "" || strings.EqualFold(version, "LATEST") {
		return false
	}
	if isNewSchemeRelease(version) { // provision/image.go
		return true
	}
	_, _, ok := parseRelease(version) // provision/image.go
	return ok
}
