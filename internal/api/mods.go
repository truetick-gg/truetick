package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// modCompatCheckTimeout bounds the ADR-0062 compatibility check. The CF rail
// makes TWO sequential upstream calls — GET /v1/mods/<id> for the class, then
// GET /v1/mods/<id>/files — each capped at 10s by the catalog's own HTTP
// client. Worst case is therefore 20s, which is exactly the budget the panel
// gives the whole server action (web/lib/api.ts DEFAULT_TIMEOUT_MS): it leaves
// nothing for an honest refusal to travel back in. The gate needs a deadline
// strictly inside that budget so it fails closed with its own message before
// the caller gives up on it.
const modCompatCheckTimeout = 8 * time.Second

// resendSpecAfterModsChange pushes the server's spec — its mods list included —
// to the node that owns it (tri-02). An agent node starts a server,
// wake-on-join included, from the spec it holds in memory (cmd/controlplane's
// agentModsLister reads mods from it), and nothing else about a mods write
// reaches that copy: without this a sleeping server woke with the list it had
// before the change, until some unrelated push or an agent reconnect.
//
// A re-send, not a repush (Cache.ResendServerSpecs): a mods change alters
// nothing the cache holds, WatchServers reads the spec — mods included — from
// the store as it sends it, and the event carries no state. Reloading the row
// into the cache could revert a node flip, a plan change or a quota verdict
// that landed while the read was in flight, and a state riding along could
// roll back one the agent reached ahead of the control plane. Nothing here
// waits on I/O, so a caller that stopped waiting cannot cut it short.
func (s *Service) resendSpecAfterModsChange(serverID string) {
	s.cache.ResendServerSpecs([]string{serverID})
}

// catalogInstallType is the TYPE provision.BuildEnv installs a server's catalog
// rows under: a row that predates the Paper default carries "", and BuildEnv
// runs that as PAPER.
func catalogInstallType(srv store.Server) string {
	if srv.Type == "" {
		return "PAPER"
	}
	return srv.Type
}

// modDisplayName is what a refusal calls the project being added: the name the
// caller sent — the panel sends the catalog title next to the base62 id
// (ModsManager: projectId: h.id, name: h.name) — or the ref itself when there
// is none. "l6YH9Als has no build for …" names nothing a person has seen. The
// name is caller-supplied text, and it also names the project in the audit
// row of every dependency it brings (depAuditDetail), so it goes through
// shownName: trimmed, bounded, and the ref instead of anything that could
// change how the rest of the line reads.
func modDisplayName(r *pb.AddServerModRequest) string {
	return shownName(strings.TrimSpace(r.Name), r.ProjectId)
}

// shownName returns name, or fallback when name is empty, longer than 100
// runes, or carries a character that is not text in its own right: a control
// character (Cc), a format character (Cf — U+202E RIGHT-TO-LEFT OVERRIDE,
// U+200B ZERO WIDTH SPACE) or a line or paragraph separator (Zl, Zp). Those
// reorder or break how the rest of a refusal or an audit row displays, and an
// audit row is a forensic record. For text a caller or an upstream author
// chose; fallback is an id the caller cannot shape that way.
func shownName(name, fallback string) string {
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.IndexFunc(name, notTextInName) >= 0 {
		return fallback
	}
	return name
}

func notTextInName(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// sourceLabel is how a refusal names a catalog to a person.
func sourceLabel(source string) string {
	switch source {
	case "modrinth":
		return "Modrinth"
	case "curseforge":
		return "CurseForge"
	}
	return source
}

// serverTypeLabel is how a refusal names a server TYPE to a person.
func serverTypeLabel(typ string) string {
	switch typ {
	case "", "PAPER":
		return "Paper"
	case "PURPUR":
		return "Purpur"
	case "FABRIC":
		return "Fabric"
	case "FORGE":
		return "Forge"
	case "NEOFORGE":
		return "NeoForge"
	case "VELOCITY":
		return "Velocity"
	case "PUMPKIN":
		return "Pumpkin"
	case "VANILLA":
		return "Vanilla"
	}
	return typ
}

// validModRef constrains a mod project_id / version_spec to a slug/id/version
// charset (alphanumeric . _ - +), rejecting the "," ":" whitespace "@" "/" that
// would otherwise inject extra entries when joined into the itzg manifest env
// (L-19). 1..64 chars.
func validModRef(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-' || c == '+':
		default:
			return false
		}
	}
	return true
}

func (s *Service) ListServerMods(ctx context.Context, r *pb.ListServerModsRequest) (*pb.ListServerModsResponse, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	mods, err := s.mods.ListServerMods(ctx, r.Id)
	if err != nil {
		log.Printf("ListServerMods: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// missing is keyed "source|project_id" and only ever holds true for a row
	// we could PROVE is absent from disk — everything else (present, or
	// uninspectable) defaults to OnDisk: true below, per modsMissingOnDisk's
	// fail-open contract.
	missing := s.modsMissingOnDisk(ctx, r.Id, mods)
	out := &pb.ListServerModsResponse{}
	for _, m := range mods {
		pm := &pb.ServerMod{Source: m.Source, ProjectId: m.ProjectID, Name: m.Name, VersionSpec: m.VersionSpec, VersionLabel: m.VersionLabel, InstallState: m.InstallState, OnDisk: !missing[m.Source+"|"+m.ProjectID]}
		// CheckedAt nil means never checked; leave CheckedAtUnix at its zero
		// value so the panel's mapper (web/lib/api.ts) can tell "never" apart
		// from a real timestamp instead of both reading as falsy 0.
		if m.CheckedAt != nil {
			pm.CheckedAtUnix = m.CheckedAt.Unix()
		}
		out.Mods = append(out.Mods, pm)
	}
	return out, nil
}

func (s *Service) AddServerMod(ctx context.Context, r *pb.AddServerModRequest) (*pb.AddServerModResponse, error) {
	return s.addServerMod(ctx, r, false)
}

// CheckServerMod runs every gate AddServerMod runs — ownership, core,
// duplicate identity, compatibility with this server's version, server-side
// only, dependencies — and writes nothing. The AI assistant asks it before it
// shows the owner an Apply card, so a card is never offered for a plugin the
// platform would refuse on the click (yew-smp, 2026-09-25: Citizens had no
// build for Paper 1.21.11 and the refusal only came after Apply).
func (s *Service) CheckServerMod(ctx context.Context, r *pb.AddServerModRequest) (*pb.AddServerModResponse, error) {
	return s.addServerMod(ctx, r, true)
}

func (s *Service) addServerMod(ctx context.Context, r *pb.AddServerModRequest, checkOnly bool) (*pb.AddServerModResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	// Adding mods while an install is in progress is intentional: the installer
	// builds the runnable spec after the install pass, re-reading mods from the DB,
	// so mid-install additions land in the final container.
	if srv.Type == "VANILLA" {
		return nil, status.Error(codes.InvalidArgument, "vanilla servers cannot take plugins or mods")
	}
	// A catalog row only ever installs through MODRINTH_PROJECTS /
	// CURSEFORGE_FILES, and provision.BuildEnv emits those for the loader
	// cores alone: a type with an image profile (VELOCITY, PUMPKIN) goes to
	// proxyEnv, whose env is TYPE, MEMORY and the profile's pins and nothing
	// else. Accepting the row there wrote an entry no start would ever install
	// (cnt-12). An allowlist rather than a denylist of profiled types: a core
	// added later is refused here until something actually installs for it.
	if catalog.InstallKind(catalogInstallType(srv)) == "" {
		label := serverTypeLabel(srv.Type)
		if _, ok := provision.ModUploadDir(srv.Type); ok {
			return nil, status.Errorf(codes.FailedPrecondition, "catalog installs don't work on %s servers, so nothing would ever install this entry. To add a %s plugin, upload its .jar instead", label, label)
		}
		return nil, status.Errorf(codes.FailedPrecondition, "catalog installs don't work on %s servers, so nothing would ever install this entry", label)
	}
	switch r.Source {
	case "modrinth":
	case "curseforge":
		if !s.catalog.CFEnabled() {
			return nil, status.Error(codes.FailedPrecondition, "curseforge is not available yet")
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "source must be modrinth or curseforge")
	}
	if r.ProjectId == "" {
		return nil, status.Error(codes.InvalidArgument, "project_id is required")
	}
	// project_id / version_spec are joined into the itzg MODRINTH_PROJECTS /
	// CURSEFORGE_FILES env with "," and ":", so a ref carrying those (or
	// whitespace/@/URL chars) could inject extra manifest entries. Constrain them
	// to a slug/id/version charset (L-19).
	if !validModRef(r.ProjectId) {
		return nil, status.Error(codes.InvalidArgument, "invalid project_id")
	}
	if r.VersionSpec != "" && !validModRef(r.VersionSpec) {
		return nil, status.Error(codes.InvalidArgument, "invalid version")
	}
	// Bedrock crossplay already installs Geyser and Floodgate from GeyserMC's
	// own downloads, so a catalog row for either is a second copy of a jar that
	// is going to be there anyway — and on Modrinth a fatal one, since every
	// Geyser build published there is a pre-release. Decided before the upstream
	// call: it needs no network, and it is a truer answer than the version-type
	// refusal that would otherwise come back for Geyser.
	if srv.BedrockCrossplay && provision.IsCrossplayBundleProject(r.ProjectId) {
		return nil, status.Errorf(codes.FailedPrecondition, "%s is already installed by Bedrock crossplay on this server. Adding it again would install a second copy", modDisplayName(r))
	}
	// Both gates below can ask an upstream, and they share ONE deadline. The
	// panel gives the whole action 20s (web/lib/api.ts DEFAULT_TIMEOUT_MS), so
	// two independently-bounded checks in series could eat it between them and
	// hand the customer a bare timeout instead of an answer: one budget for the
	// gate, however many questions it has to ask.
	gateCtx, cancelGate := context.WithTimeout(ctx, modCompatCheckTimeout)
	defer cancelGate()
	// The same project under its OTHER name is not a second plugin — it is one
	// manifest entry too many, and itzg dies on it rather than degrading. Its
	// bulk lookup asks Modrinth for N refs and gets N-1 projects back (a project
	// answers once, however many of its names were asked for), then reports the
	// leftover key as "Project(s) could not be located: [<id>]" — exit 2, before
	// Java. yew-smp, 2026-08-28: Multiverse-Core added as 3wmN97b8 at
	// 16:29:33 and as multiverse-core at 16:35:23; a server 35 minutes old could
	// not start again until a row was deleted by hand, and the id itzg named in
	// the log was the innocent one.
	//
	// Deliberately NOT behind catalog.Checkable, unlike the compatibility check
	// below: that one needs a Minecraft version an upstream can index, while
	// this is about identity alone and the duplicate kills a LATEST or SNAPSHOT
	// server just as dead.
	dup, err := s.installedUnderAnotherName(gateCtx, r.Id, r.Source, r.ProjectId, modDisplayName(r))
	if err != nil {
		return nil, err
	}
	if dup != nil {
		shown := dup.Name
		if shown == "" {
			shown = dup.ProjectID
		}
		return nil, status.Errorf(codes.FailedPrecondition, "%s is already installed on this server as %q. That and %q are two names for the same project on %s, and carrying both stops the server from starting", shown, dup.ProjectID, r.ProjectId, sourceLabel(r.Source))
	}
	// An unresolvable project does not degrade the server — it kills it: itzg
	// aborts container init when it cannot resolve an entry of the mods manifest
	// ("No files are available for the project X for loader Y and Minecraft
	// version Z"), which is exit 2 before Java ever starts. So the question is
	// asked here, while the client is still looking at the screen, instead of at
	// the next boot. ADR-0062.
	// checked tracks whether the catalog was actually consulted below, so the
	// stamp after UpsertServerMod only records a verdict we earned — see the
	// comment there for why an unconditional stamp is its own honesty bug.
	checked := false
	// pinLabel is the pinned build's version number, read from the catalog
	// while the pin is checked; "" where nothing could be checked.
	pinLabel := ""
	if catalog.Checkable(srv.Type, srv.Version) {
		// The check is time-bounded: on the CurseForge rail it makes two
		// sequential upstream calls (class, then files), each capped at 10s by the
		// catalog's own HTTP client — a 20s worst case that consumes the panel's
		// entire 20s budget for the action. Without a deadline of our own, a slow
		// upstream hands the customer a bare panel timeout instead of this gate's
		// honest "couldn't check right now". gateCtx is shared with the
		// duplicate-identity check above so the two cannot spend that budget twice.
		err := s.catalog.ProjectInstallable(gateCtx, r.Source, r.ProjectId, srv.Type, srv.Version)
		switch {
		case err == nil:
		case errors.Is(err, catalog.ErrIncompatible):
			return nil, status.Error(codes.FailedPrecondition, s.noBuildRefusal(gateCtx, r, srv))
		case errors.Is(err, catalog.ErrWrongProjectKind):
			// NOT the sentence above: the project may well have a build for this
			// version — it is the wrong KIND of thing (a mod, or a modpack, on a
			// server that takes plugins, or the reverse). catalog.InstallKind is
			// the single source for that split, so this sentence cannot drift
			// away from the check that produced the error.
			kind := catalog.InstallKind(srv.Type)
			return nil, status.Errorf(codes.FailedPrecondition, "%s is not a %s on %s. A %s server installs %ss, and this project is filed under a different category there", modDisplayName(r), kind, sourceLabel(r.Source), serverTypeLabel(srv.Type), kind)
		case errors.Is(err, catalog.ErrPrereleaseOnly):
			// A pinned version is exempt: itzg installs an explicit
			// `project:version` whatever its type, so the pre-release verdict
			// says nothing about THIS add. Refusing it anyway would make the
			// suggestion in the refusal below a lie.
			if r.VersionSpec != "" {
				break
			}
			// NOT the ErrIncompatible sentence: the project has builds for this
			// server, they are just all pre-releases, and telling the customer
			// "no build for PAPER 1.21.11" sends them hunting for one that is
			// already on the page in front of them.
			//
			// The way out named here is pinning, which the branch above honours
			// and the panel offers (ModsManager's version picker, backed by
			// ListModVersions). The panel keys that offer on the words
			// prereleaseOnlyMarker — keep them in the sentence.
			return nil, status.Errorf(codes.FailedPrecondition, "%s has no stable build for %s %s: %s, so there is no latest release to install. To run one anyway, choose a specific version", modDisplayName(r), serverTypeLabel(srv.Type), srv.Version, prereleaseOnlyMarker)
		case errors.Is(err, catalog.ErrCFNumericIDRequired):
			// The ref, not the name: the refusal is about the id's format.
			return nil, status.Errorf(codes.FailedPrecondition, "%s is not a numeric CurseForge project id. Add CurseForge mods and plugins by the numeric id shown on the project page", r.ProjectId)
		case errors.Is(err, catalog.ErrNotFound):
			return nil, status.Errorf(codes.NotFound, "%s was not found on %s", modDisplayName(r), sourceLabel(r.Source))
		default:
			// Fail-closed: we could not verify, so we do not add. Adding blind is
			// what costs hours of downtime; refusing costs a retry.
			log.Printf("AddServerMod: compat check %q/%q: %v", r.Id, r.ProjectId, err)
			return nil, status.Error(codes.Unavailable, "could not check compatibility right now. Try again in a minute")
		}
		// A pin by version id overrides itzg's own loader and Minecraft checks
		// (its docs, mods-and-plugins/modrinth.md), so a pin naming a build for
		// another version installs that build and the server dies at start.
		// The pin must be one of the builds ListModVersions offers.
		if r.VersionSpec != "" {
			if pinLabel, err = s.pinIsABuild(gateCtx, r, srv); err != nil {
				return nil, err
			}
		}
		// Every branch above either returned or is the pinned-prerelease "break":
		// reaching here means ProjectInstallable ran and gave a real answer.
		checked = true
	}
	// A client-side-only mod passes the compatibility gate — Sodium has Fabric
	// builds for 1.21.1 — and still has no business on a server: on Forge or
	// NeoForge it can take the start down, on Fabric it is a jar nothing loads
	// (cnt-07). Asked of mod loaders only (RunsOnServer's scope), and outside
	// catalog.Checkable like the identity gate above: whether a project runs
	// server-side does not depend on the Minecraft version.
	if catalog.InstallKind(srv.Type) == "mod" {
		info, err := s.catalog.ProjectInfo(gateCtx, r.Source, r.ProjectId)
		switch {
		case err == nil:
			if errors.Is(info.RunsOnServer(srv.Type), catalog.ErrClientOnly) {
				shown := shownName(info.Title, modDisplayName(r))
				return nil, status.Errorf(codes.FailedPrecondition, "%s is a client-side mod: %s lists it as unsupported on servers. Each player installs it in their own game instead", shown, sourceLabel(r.Source))
			}
		case errors.Is(err, catalog.ErrNotFound):
			return nil, status.Errorf(codes.NotFound, "%s was not found on %s", modDisplayName(r), sourceLabel(r.Source))
		default:
			log.Printf("AddServerMod: server-side check %q/%q: %v", r.Id, r.ProjectId, err)
			return nil, status.Error(codes.Unavailable, "could not check this project right now. Try again in a minute")
		}
	}
	// What the project cannot run without comes in with it, each as a row of
	// its own (cnt-01, moddeps.go). Only where the compatibility gate could
	// ask (checked): reading a build takes the same Minecraft version it does.
	var deps []depRow
	if checked {
		if deps, err = s.dependencyRows(gateCtx, srv, r); err != nil {
			return nil, err
		}
	}
	if checkOnly {
		return &pb.AddServerModResponse{}, nil
	}
	// Dependencies first: if a write fails part-way, what is left behind is
	// libraries nothing uses yet, not a project without the library it cannot
	// start without. Whatever was written still reaches the node and the
	// timeline — a row is a change whether or not the add finished. Detached,
	// like the repush: the likeliest reason a later write failed is that the
	// caller's context died, and the rows before it are committed regardless.
	written := 0
	interrupted := func() {
		if written == 0 {
			return
		}
		s.resendSpecAfterModsChange(r.Id)
		for _, d := range deps[:written] {
			s.recordAuditDetached(ctx, r.Id, "mods.add", depAuditDetail(r.Source, d))
		}
	}
	for _, d := range deps {
		if err := s.mods.UpsertServerMod(ctx, store.ServerMod{ServerID: r.Id, Source: r.Source, ProjectID: d.projectID, Name: d.name}); err != nil {
			log.Printf("AddServerMod: %q: dependency %q: %v", r.Id, d.projectID, err)
			interrupted()
			return nil, status.Error(codes.Internal, "internal error")
		}
		written++
	}
	err = s.mods.UpsertServerMod(ctx, store.ServerMod{
		ServerID: r.Id, Source: r.Source, ProjectID: r.ProjectId, Name: r.Name, VersionSpec: r.VersionSpec,
		VersionLabel: pinLabel,
	})
	if err != nil {
		log.Printf("AddServerMod: %q: %v", r.Id, err)
		interrupted()
		return nil, status.Error(codes.Internal, "internal error")
	}
	// Stamp only when the gate above actually asked the catalog (checked):
	// otherwise there is no verdict to record, and writing "ok" anyway would
	// be a claim nobody earned — the exact defect this whole feature exists to
	// close, just relocated. catalog.Checkable is false, and checked stays
	// false, for the LATEST/SNAPSHOT version sentinels: itzg resolves those at
	// container start, so no upstream can be asked about them, yet a server
	// can carry either in production (validMCVersion accepts SNAPSHOT from a
	// public-API caller). A false "ok" there would show the customer a bogus
	// "checked <timestamp>" AND sort behind genuinely unchecked rows in the
	// revalidator's checked_at ASC NULLS FIRST queue — the row we know least
	// about would be picked up last instead of first.
	//
	// When checked is true, this stamps the verdict we already paid for
	// rather than making the revalidator re-earn it. Best-effort either way:
	// the row exists regardless, and an unstamped row simply reads as "not
	// checked yet", which the revalidator picks up first.
	if checked {
		if _, _, err := s.mods.SetServerModInstallState(ctx, r.Id, r.Source, r.ProjectId, store.ModStateOK); err != nil {
			log.Printf("AddServerMod: stamp verdict %q/%q: %v", r.Id, r.ProjectId, err)
		}
		// Each dependency's build was read against this very server
		// (dependencyRows' ProjectBuild: the same file-level oracle and
		// release rule as ProjectInstallable), so its verdict is earned too.
		for _, d := range deps {
			if _, _, err := s.mods.SetServerModInstallState(ctx, r.Id, r.Source, d.projectID, store.ModStateOK); err != nil {
				log.Printf("AddServerMod: stamp verdict %q/%q: %v", r.Id, d.projectID, err)
			}
		}
	}
	s.resendSpecAfterModsChange(r.Id)
	// Recorded only after the row exists, and never for a refusal — the audit
	// timeline is a record of changes, not of attempts. Detail carries the
	// source alongside the id for the same reason RemoveServerMod's does: the
	// id alone does not say which rail it came from.
	//
	// Why this exists: on slatesmp (2026-08-23) a paying customer's plugin list
	// grew by dozens of entries he said he had not installed, and the only
	// honest answer we could give him was that we do not record additions.
	// Removals were audited from the start; the action that can break a server
	// was the invisible one.
	//
	// Detached (recordAuditDetached): every row is committed by now, so a
	// caller that stopped waiting must not take the records with it.
	detail := r.Source + " " + r.ProjectId
	if r.VersionSpec != "" {
		detail += " @ " + r.VersionSpec // a pin change is also an add: the timeline shows which build
	}
	s.recordAuditDetached(ctx, r.Id, "mods.add", detail)
	// A dependency row is one the owner did not click: its record says which
	// project brought it, or the list grows by entries nobody remembers adding
	// — slatesmp's complaint, made by the platform itself.
	for _, d := range deps {
		s.recordAuditDetached(ctx, r.Id, "mods.add", depAuditDetail(r.Source, d))
	}
	return &pb.AddServerModResponse{}, nil
}

// depAuditDetail keeps a plain add's "<source> <id>" shape and says why the row
// exists: "modrinth P7dR8mSH (Fabric API) — added as a dependency of Chunky".
func depAuditDetail(source string, d depRow) string {
	return fmt.Sprintf("%s %s (%s) — added as a dependency of %s", source, d.projectID, d.name, d.of)
}

func (s *Service) RemoveServerMod(ctx context.Context, r *pb.RemoveServerModRequest) (*pb.RemoveServerModResponse, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	// An uploaded jar lives as a real file on the data volume; remove it before
	// dropping the row so it doesn't linger (and get loaded) on the next start.
	// project_id is the on-disk relative path (e.g. plugins/Foo.jar). A missing
	// file is fine — the row removal is the source of truth.
	if r.Source == "upload" {
		if err := s.router.DeleteFile(ctx, r.Id, r.ProjectId); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("RemoveServerMod: delete upload file %q/%q: %v", r.Id, r.ProjectId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
	}
	if _, err := s.mods.DeleteServerMod(ctx, r.Id, r.Source, r.ProjectId); err != nil {
		log.Printf("RemoveServerMod: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.resendSpecAfterModsChange(r.Id)
	// Recorded after BOTH steps succeed. On the upload rail this is the same
	// router.DeleteFile the file manager uses, reached through another RPC —
	// the customer's own jar leaves the volume for good. Source is in the detail
	// because the project id alone does not say whether a catalog entry was
	// dropped or a file was deleted. Detached for the same reason as the file
	// handlers: the jar is off the volume whether or not the caller waited.
	s.recordAuditDetached(ctx, r.Id, "mods.remove", r.Source+" "+r.ProjectId)
	return &pb.RemoveServerModResponse{}, nil
}

func (s *Service) RetryInstall(ctx context.Context, r *pb.RetryInstallRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if srv.State != "install_failed" || srv.ModpackPlatform == "" {
		return nil, status.Error(codes.FailedPrecondition, "server has no failed install to retry")
	}
	ok, err := s.router.BeginInstall(ctx, srv.ID)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	if !ok {
		return nil, status.Error(codes.Aborted, "an install for this server is already in progress")
	}
	return s.GetServer(ctx, &pb.GetServerRequest{Id: r.Id})
}

func (s *Service) SearchModpacks(ctx context.Context, r *pb.SearchModpacksRequest) (*pb.SearchModpacksResponse, error) {
	hits, err := s.catalog.SearchModpacks(ctx, r.Query, r.Platform)
	if err != nil {
		return nil, catalogErr("SearchModpacks", err)
	}
	out := &pb.SearchModpacksResponse{}
	for _, h := range hits {
		out.Hits = append(out.Hits, &pb.ModpackHit{
			Platform: h.Platform, Id: h.ID, Slug: h.Slug, Name: h.Name,
			IconUrl: h.IconURL, Description: h.Description, Downloads: h.Downloads,
		})
	}
	return out, nil
}

func (s *Service) GetModpackVersions(ctx context.Context, r *pb.GetModpackVersionsRequest) (*pb.GetModpackVersionsResponse, error) {
	vers, err := s.catalog.ModpackVersions(ctx, r.Platform, r.Project)
	if err != nil {
		return nil, catalogErr("GetModpackVersions", err)
	}
	out := &pb.GetModpackVersionsResponse{}
	for _, v := range vers {
		out.Versions = append(out.Versions, &pb.PackVersion{Id: v.ID, Name: v.Name, McVersion: v.McVersion, Loader: v.Loader})
	}
	return out, nil
}

func (s *Service) SearchProjects(ctx context.Context, r *pb.SearchProjectsRequest) (*pb.SearchProjectsResponse, error) {
	res, err := s.catalog.SearchProjects(ctx, r.Query, r.Platform, r.ServerType, r.McVersion)
	if err != nil {
		return nil, catalogErr("SearchProjects", err)
	}
	// SearchDegraded travels with the hits: the upstream search index was down
	// and these came from the exact-slug fallback alone, so the panel must not
	// present them as the full result set.
	out := &pb.SearchProjectsResponse{SearchDegraded: res.Degraded}
	for _, h := range res.Hits {
		out.Hits = append(out.Hits, &pb.ProjectHit{
			Platform: h.Platform, Id: h.ID, Slug: h.Slug, Name: h.Name,
			IconUrl: h.IconURL, Description: h.Description,
		})
	}
	return out, nil
}

// BrowseProjects answers "what is there?" — the question the search box cannot
// answer, because it requires already knowing the name.
func (s *Service) BrowseProjects(ctx context.Context, r *pb.BrowseProjectsRequest) (*pb.BrowseProjectsResponse, error) {
	res, err := s.catalog.BrowseProjects(ctx, r.Category, r.Platform, r.ServerType, r.McVersion)
	if err != nil {
		return nil, catalogErr("BrowseProjects", err)
	}
	out := &pb.BrowseProjectsResponse{}
	if len(res.Hits) == 0 {
		// Nothing to stamp — skip the popular-set read entirely rather than pay
		// for a lookup (and, on a cold cache, a store round-trip under
		// popularMods' mutex) whose result would be thrown away on every hit.
		return out, nil
	}
	popular := s.popular.Set(ctx)
	for _, h := range res.Hits {
		out.Hits = append(out.Hits, &pb.ProjectHit{
			Platform: h.Platform, Id: h.ID, Slug: h.Slug, Name: h.Name,
			IconUrl: h.IconURL, Description: h.Description,
			// PopularModProjects (internal/store) is source='modrinth'-scoped, so
			// an id match only means something on that platform. Unreachable today
			// (browse only wires Modrinth's project ids into this set), but the
			// check makes the platform scoping structural instead of accidental.
			UsedHere: h.Platform == "MODRINTH" && popular[h.ID],
		})
	}
	return out, nil
}

// catalogErr maps catalog errors onto gRPC codes.
func catalogErr(op string, err error) error {
	switch {
	case errors.Is(err, catalog.ErrCFNotConfigured):
		return status.Error(codes.FailedPrecondition, "curseforge is not available yet")
	case errors.Is(err, catalog.ErrNotFound):
		return status.Error(codes.NotFound, "not found")
	case errors.Is(err, catalog.ErrBrowseUnsupported):
		return status.Error(codes.FailedPrecondition, "browse is not available for this catalog")
	case errors.Is(err, catalog.ErrInvalidCategory):
		return status.Error(codes.InvalidArgument, "unknown category")
	default:
		log.Printf("%s: %v", op, err)
		return status.Error(codes.Internal, "catalog unavailable")
	}
}

// noBuildRefusal is the sentence for ErrIncompatible (cnt-06): the project by
// name, the core the way a person says it, and — when the upstream can say —
// what the project DOES have, read by a second query without the Minecraft
// version filter. "fRQREgAc has no build for PAPER 1.21.11" named nothing the
// customer had seen and left them to guess whether the project was dead, too
// new or simply elsewhere. The second query is an embellishment: when it
// fails, the plain sentence still goes out.
func (s *Service) noBuildRefusal(ctx context.Context, r *pb.AddServerModRequest, srv store.Server) string {
	name, core := modDisplayName(r), serverTypeLabel(srv.Type)
	const fatal = "installing it would stop this server from starting"
	plain := fmt.Sprintf("%s has no build for %s %s, so %s", name, core, srv.Version, fatal)
	h, err := s.catalog.BuildHistory(ctx, r.Source, r.ProjectId, srv.Type)
	if err != nil {
		log.Printf("AddServerMod: build history %q/%q: %v", r.Id, r.ProjectId, err)
		return plain
	}
	switch {
	case h.Builds == 0:
		// Not "for 1.21.11": no Minecraft version would do.
		return fmt.Sprintf("%s has no %s build for any Minecraft version, so %s", name, core, fatal)
	case h.NewestStable != "" && h.NewestAny != h.NewestStable:
		return fmt.Sprintf("%s exists but has no build for %s %s. Its newest stable %s build is for Minecraft %s (pre-releases reach %s); %s", name, core, srv.Version, core, h.NewestStable, h.NewestAny, fatal)
	case h.NewestStable != "":
		return fmt.Sprintf("%s exists but has no build for %s %s. Its newest stable %s build is for Minecraft %s; %s", name, core, srv.Version, core, h.NewestStable, fatal)
	case h.NewestAny != "":
		// The catalog installs stable builds only (itzg's versionType=release),
		// so a pre-release-only history is not a version to move to.
		return fmt.Sprintf("%s exists but has no build for %s %s. It has only pre-release %s builds, the newest for Minecraft %s; %s", name, core, srv.Version, core, h.NewestAny, fatal)
	}
	return plain
}

// installedUnderAnotherName returns the row on this server that is the SAME
// upstream project as ref but stored under a different identifier, or nil when
// there is none. Errors come back as the status the caller should return.
//
// Two things it deliberately does not do. It does not treat ref already being
// installed under exactly this name as a duplicate: that is an upsert of one
// row, one manifest entry, and a string comparison settles it without spending
// an upstream call. And it does not look across sources — a CurseForge id and a
// Modrinth slug land in different manifests and cannot collide in one.
//
// Slugs are compared case-insensitively: Modrinth resolves a slug whatever its
// case, so a stored row can carry a spelling the canonical identity does not
// match byte-for-byte. Project ids are compared exactly, because they are
// case-sensitive base62 — folding them would let two different projects read as
// one and refuse a legitimate add with a claim that is simply false.
//
// Fail-closed, like the compatibility gate: an identity we could not establish
// is not evidence of absence, and adding blind is what put yew-smp in a
// crash loop. Refusing costs a retry.
//
// shown is how a refusal names the project to a person (modDisplayName).
func (s *Service) installedUnderAnotherName(ctx context.Context, serverID, source, ref, shown string) (*store.ServerMod, error) {
	rows, err := s.mods.ListServerMods(ctx, serverID)
	if err != nil {
		log.Printf("AddServerMod: list mods %q: %v", serverID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	others := make([]store.ServerMod, 0, len(rows))
	for _, m := range rows {
		if m.Source != source {
			continue
		}
		if m.ProjectID == ref {
			return nil, nil
		}
		others = append(others, m)
	}
	if len(others) == 0 {
		return nil, nil
	}
	ident, err := s.catalog.ProjectAliases(ctx, source, ref)
	switch {
	case err == nil:
	case errors.Is(err, catalog.ErrNotFound):
		// The same sentence the compatibility gate gives a bogus ref. Reporting
		// "could not check right now" for a project that does not exist would
		// send the customer back to retry something that can never succeed.
		return nil, status.Errorf(codes.NotFound, "%s was not found on %s", shown, sourceLabel(source))
	default:
		log.Printf("AddServerMod: identity %q/%q: %v", serverID, ref, err)
		return nil, status.Error(codes.Unavailable, "could not check this project right now. Try again in a minute")
	}
	for i, m := range others {
		if (ident.ID != "" && m.ProjectID == ident.ID) ||
			(ident.Slug != "" && strings.EqualFold(m.ProjectID, ident.Slug)) {
			return &others[i], nil
		}
	}
	return nil, nil
}
