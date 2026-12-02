// Package modcheck re-earns the per-mod install verdict that internal/catalog
// hands out at add time. The verdict goes stale on its own — a Minecraft
// version change, an upstream project archived, a version pulled — and nothing
// re-asked until this package existed (slatesmp, 2026-08-23).
package modcheck

import (
	"context"
	"errors"
	"log"
	"time"

	"mchost/internal/catalog"
	"mchost/internal/store"
)

// Store is the slice of the store this sweep needs.
type Store interface {
	ListServerModsForCheck(ctx context.Context, limit int32) ([]store.ServerMod, error)
	ListServerMods(ctx context.Context, serverID string) ([]store.ServerMod, error)
	ListServers(ctx context.Context) ([]store.Server, error)
	// GetServer resolves a single server by id. Used by SweepServer, which only
	// ever needs one row and must not pay for a fleet-wide ListServers (plus
	// the ports/mods hydration ListServers pulls in for every server) just to
	// find it.
	GetServer(ctx context.Context, id string) (store.Server, error)
	// SetServerModInstallState always stamps checked_at (review round 3: the
	// column means "when we last checked", not "when the verdict last
	// changed") and returns the row's TRUE pre-image install_state
	// (prevState), read and written atomically. Sweep/SweepServer compute
	// "changed" from prevState rather than the in-memory snapshot read at
	// sweep-start, so two overlapping sweeps computing the same new verdict
	// for one row cannot both report it as changed — the underlying row lock
	// serializes them, and the second writer's prevState IS the first
	// writer's already-committed new value (review round 1, I1). found is
	// false when the mod row no longer exists (deleted concurrently); treat
	// that as "gone, skip".
	SetServerModInstallState(ctx context.Context, serverID, source, projectID, state string) (prevState string, found bool, err error)
	// SetServerModInstallStateForSpec is the same write, conditioned on the
	// row still carrying the version_spec the verdict was computed for: a pin
	// the owner changed mid-sweep must not receive the old pin's verdict.
	// found=false covers "re-pinned" as well as "deleted".
	SetServerModInstallStateForSpec(ctx context.Context, serverID, source, projectID, versionSpec, state string) (prevState string, found bool, err error)
}

// Catalog is internal/catalog's compatibility oracle.
type Catalog interface {
	ProjectInstallable(ctx context.Context, platform, ref, serverType, mcVersion string) error
	// PinFits checks a pinned row's build itself (see sweepBatch).
	PinFits(ctx context.Context, platform, ref, versionSpec, serverType, mcVersion string) (catalog.ModVersion, error)
}

// Change is one verdict transition, reported so the caller can audit and alert.
type Change struct {
	ServerID  string
	Source    string
	ProjectID string
	Name      string
	// From is the row's TRUE pre-image install_state (review round 3):
	// SetServerModInstallState reads and writes it atomically under a row
	// lock, so this is the database's own prior value at the instant of
	// THIS write, not a snapshot taken earlier in the sweep (round 2, Min-3,
	// is superseded — the staleness that doc warned about no longer exists).
	From, To string
	// Type/Version are the server's core type + Minecraft version this
	// verdict was earned against, copied from the same snapshot the check
	// itself used. Folded in here so a caller building an owner-facing
	// message or audit detail never needs a second server lookup (review
	// round 1, M2).
	Type, Version string
	// Hostname/AlertWebhookURL are copied from that same snapshot, for the
	// same reason: a caller building a Discord alert needs neither a second
	// GetServer nor a second cache lookup just to find where to send it.
	Hostname        string
	AlertWebhookURL string
	// AccountID is copied from that same snapshot too (review round 2,
	// Min-2): a caller writing one audit row per changed plugin on a server
	// (e.g. 40 plugins invalidated by one version bump) would otherwise need
	// one GetServer/cache lookup PER PLUGIN just to resolve the same account
	// id every time.
	AccountID string
}

// Options configures a sweep. Zero values are replaced with the defaults below.
type Options struct {
	// BatchLimit caps rows per sweep. ~247 catalog rows (source <> 'upload')
	// existed fleet-wide on 2026-08-23 out of 539 total server_mods rows, so
	// 1000 covers the checkable subset many times over while still bounding a
	// runaway.
	BatchLimit int32
	// Pause spaces upstream calls. catalog.Service caches verdicts for 10
	// minutes and a full sweep finishes inside that window, so the cache — not
	// this pause — is what collapses ~247 rows into far fewer requests.
	Pause time.Duration
	// OnSweepComplete fires at most once per server per Sweep/SweepServer
	// call, carrying every verdict change that run produced for that server —
	// never once per row (review round 1, C1): a 60-plugin server bumped to a
	// new MC version invalidates all 60 rows at once (they all read as
	// From==""), and firing once per row would mean up to 60 audit writes and
	// up to 60 serialized Discord POSTs from one button press, repeating every
	// time the version is toggled. Never fired for a server with zero
	// changes, and never fired at all when a blast-radius gate abandons the
	// whole run (see Sweep's doc).
	OnSweepComplete func(serverID string, changes []Change)
	// OnBatchAbandoned fires when either blast-radius gate abandons an entire
	// Sweep/SweepServer run instead of writing or dispatching anything (see
	// Sweep's doc). Treat this as an operator page, not a log line (review
	// round 2, Min-5): it means an upstream catalog defect is very likely
	// producing false verdicts fleet-wide, and a log-only signal on exactly
	// that kind of incident is one an operator learns about from a customer
	// instead. Nil-safe.
	OnBatchAbandoned func(BatchAbandoned)
}

// BatchAbandoned describes why sweepBatch refused to commit an entire run.
type BatchAbandoned struct {
	// Reason is "ok_to_fatal" (Gate A), "empty_to_fatal_multi_server"
	// (Gate B) or "to_pin_mismatch_multi_server" (Gate P) — see the const
	// block below and sweepBatch for what each one guards against.
	Reason string
	// Checked is how many rows had a verdict formed this run (see Sweep's
	// doc on what "checked" means).
	Checked int
	// FlaggedRows is the count that tripped the gate: okToFatal for Gate A,
	// okToFatal+emptyToFatal for Gate B.
	FlaggedRows int
	// DistinctServers is how many different servers contributed to Checked.
	DistinctServers int
}

const (
	defaultBatchLimit int32 = 1000
	defaultPause            = 110 * time.Millisecond

	// blastRadiusAbsolute and blastRadiusFraction gate Gate A: a sweep must
	// not commit a run where too many previously-ok rows flipped to fatal at
	// once (review round 1, C3). Confirmed: modrinth.go's 404 handler maps to
	// ErrNotFound, and ErrNotFound is in catalog.go's cacheable-verdict list —
	// so a misconfigured base URL, or an upstream serving 404 for an entire
	// path prefix, flips every ok row in the fleet to not_found in one sweep
	// AND caches that wrong verdict for ten minutes. ~247 checkable rows,
	// ~247 audit rows, ~247 alerts, on a defect that is upstream's, not the
	// fleet's — this project has been burned before by an upstream caching
	// its own refusal. A real fleet does not break all at once; that shape is
	// itself the signal something upstream is lying, not news to forward to
	// 247 owners. BOTH conditions must hold so a tiny sweep (say, 4 checked
	// rows, 2 gone bad) cannot trip the fraction alone. No multi-server
	// requirement: even confined to one server, many simultaneously-fatal
	// PREVIOUSLY-OK verdicts point at an upstream defect for that one
	// (type, version) pairing specifically.
	blastRadiusAbsolute = 10
	blastRadiusFraction = 0.25

	// blastRadiusMultiServerFraction gates Gate B (review round 2, Imp-1):
	// Gate A alone is inert exactly on deploy day — after migration 0069
	// every row starts "", so a 404-shaped outage during the very first sweep
	// writes fatal verdicts fleet-wide and alerts every server with a webhook
	// without a single ok -> fatal transition anywhere, which is precisely
	// the harm Gate A was built for, unprotected on the one day it is most
	// likely. Gate B counts okToFatal+emptyToFatal against the SAME absolute
	// threshold but a higher fraction (empty -> fatal is the ROUTINE shape of
	// an ordinary version change, so the bar has to be higher than Gate A's),
	// and only trips when the batch spans MORE THAN ONE server — see
	// sweepBatch's own doc for why that condition is what makes this correct.
	blastRadiusMultiServerFraction = 0.5
)

// Checker performs sweeps. It holds no mutable state of its own — st/cat/opts
// are all read-only after New — so it is safe to share and call concurrently.
// In production that concurrency is real: the control node's hourly Sweep
// loop and SweepServer's on-demand runs (fired from the version-change path,
// main.go) share one Checker and can overlap.
type Checker struct {
	st   Store
	cat  Catalog
	opts Options
	// sleep implements the pacing delay. Always time.Sleep in production;
	// tests substitute a counter so pacing can be proven without waiting.
	sleep func(time.Duration)
}

func New(st Store, cat Catalog, opts Options) *Checker {
	if opts.BatchLimit <= 0 {
		opts.BatchLimit = defaultBatchLimit
	}
	if opts.Pause <= 0 {
		opts.Pause = defaultPause
	}
	return &Checker{st: st, cat: cat, opts: opts, sleep: time.Sleep}
}

// stateFor maps a catalog answer onto a stored verdict. The second result is
// false when no verdict could be formed — a transport failure, which must leave
// the stored verdict untouched rather than overwrite it with a fabricated one.
func stateFor(err error) (string, bool) {
	switch {
	case err == nil:
		return store.ModStateOK, true
	case errors.Is(err, catalog.ErrPrereleaseOnly):
		return store.ModStatePrereleaseOnly, true
	case errors.Is(err, catalog.ErrIncompatible):
		return store.ModStateNoBuild, true
	case errors.Is(err, catalog.ErrWrongProjectKind):
		return store.ModStateWrongKind, true
	case errors.Is(err, catalog.ErrNotFound):
		return store.ModStateNotFound, true
	default:
		return "", false
	}
}

// pendingVerdict is one row's computed-but-not-yet-written verdict, held in
// the buffer sweepBatch fills before any write happens.
type pendingVerdict struct {
	mod   store.ServerMod
	srv   store.Server
	state string
}

func indexServers(servers []store.Server) map[string]store.Server {
	byID := make(map[string]store.Server, len(servers))
	for _, s := range servers {
		byID[s.ID] = s
	}
	return byID
}

// abandon logs and reports (via OnBatchAbandoned, if wired) that sweepBatch
// refused to commit an entire run. See BatchAbandoned's doc for the fields.
func (c *Checker) abandon(a BatchAbandoned) {
	log.Printf("modcheck: SWEEP ABANDONED (%s) — %d/%d checked rows flagged fatal across %d server(s), over the blast-radius gate; writing nothing this run, dispatching nothing",
		a.Reason, a.FlaggedRows, a.Checked, a.DistinctServers)
	if c.opts.OnBatchAbandoned != nil {
		c.opts.OnBatchAbandoned(a)
	}
}

// sweepBatch is the shared engine behind Sweep and SweepServer (review
// round 1, C1+C3; round 2, Imp-1): it computes every row's verdict into a
// buffer WITHOUT writing anything, applies both blast-radius gates over the
// whole batch, and only then writes and fires at most one OnSweepComplete
// per server for the rows that actually changed. Both entry points funnel
// through this so the safety gates govern every write path into the fleet,
// not just the one they were found on.
//
// "checked" (the first return value, also BatchAbandoned.Checked) means a
// verdict was FORMED this run — the catalog answered and the answer mapped
// to a state (see stateFor), and for a pinned row whose project is ok, PinFits
// answered too — not that it was necessarily WRITTEN: the
// write that follows can still find the value unchanged (a real write still
// happens — checked_at always advances — but Change.From == the new state)
// or fail outright (review round 2, Min-4; this replaces round 1's looser
// "got a verdict" phrasing, which read as "were processed").
func (c *Checker) sweepBatch(ctx context.Context, mods []store.ServerMod, byID map[string]store.Server) (checked, changed int) {
	var buf []pendingVerdict
	var okToFatal, emptyToFatal int
	// flaggedServers counts only servers that contributed a FATAL-classified
	// row (review round 3, Imp-2). The first version of Gate B counted every
	// server with ANY row in the batch — so one modded server contributing
	// 40 genuinely fatal rows, swept alongside twenty unrelated HEALTHY
	// servers, reported distinctServers=21 and let the multi-server
	// condition suppress the very single-server break that condition exists
	// to protect. Indefinitely, too: an abandoned batch writes nothing, so
	// checked_at never advances, the same batch head is re-selected next
	// hour and re-abandoned again. What the gate needs is how many
	// DIFFERENT servers are going fatal, not how many happened to share this
	// sweep with them.
	flaggedServers := map[string]struct{}{}
	// pinFlagged/pinServers feed Gate P (see pinBlastRadius's doc): rows newly
	// turning pin_mismatch, and the servers they are on.
	var pinFlagged int
	pinServers := map[string]struct{}{}
	for _, m := range mods {
		if ctx.Err() != nil {
			break
		}
		srv, ok := byID[m.ServerID]
		if !ok {
			continue // deleted between the two reads
		}
		if !catalog.Checkable(srv.Type, srv.Version) {
			continue
		}
		state, formed := stateFor(c.cat.ProjectInstallable(ctx, m.Source, m.ProjectID, srv.Type, srv.Version))
		// The catalog WAS asked here regardless of what came back — pace
		// after every real call, not only a successful one, or a struggling
		// upstream gets hit with up to BatchLimit unpaced requests during
		// exactly the outage that produced the transport failures.
		c.sleep(c.opts.Pause)
		if !formed {
			continue // no verdict formed; leave what is stored
		}
		// Mirrors AddServerMod's ErrPrereleaseOnly branch EXACTLY
		// (internal/api/mods.go:150-157: the `break` lives INSIDE `case
		// errors.Is(err, catalog.ErrPrereleaseOnly)`) — a pin exempts the
		// release-type verdict and NOTHING else. ErrIncompatible,
		// ErrWrongProjectKind and ErrNotFound still refuse a pinned add
		// there, so not_found and wrong_kind must still be stored here too:
		// they are project-level facts (delisted, or the wrong catalog kind
		// for this server's loader family) that naming a version cannot
		// change. An earlier version of this fix skipped the catalog call
		// entirely for any pinned row and stamped ok unconditionally — wrong
		// on two counts: a pinned Bukkit plugin on a server switched to
		// FABRIC went green with nobody asked, and writing ok without a
		// catalog answer contradicts 1a7393ed, whose whole point is that ok
		// means the catalog was consulted. The catalog is always asked now;
		// only the resulting prerelease_only verdict gets overridden.
		if m.VersionSpec != "" && state == store.ModStatePrereleaseOnly {
			state = store.ModStateOK
		}
		// "The project installs here" is not "the PINNED build does": a pin
		// set for 1.21.1 survives an upgrade to 1.21.4, and a pin by id skips
		// itzg's own compatibility check, so nothing else would ever notice.
		// Asked only once the project-level verdict is ok — a fatal verdict
		// already says more.
		if m.VersionSpec != "" && state == store.ModStateOK {
			_, perr := c.cat.PinFits(ctx, m.Source, m.ProjectID, m.VersionSpec, srv.Type, srv.Version)
			c.sleep(c.opts.Pause)
			switch {
			case perr == nil:
			case errors.Is(perr, catalog.ErrPinNotABuild):
				state = store.ModStatePinMismatch
			default:
				// Transport failure, an answer that contradicts the
				// project-level ok a moment ago, or a CurseForge pin that is
				// not a file id at all (ErrCFFileIDRequired — AddServerMod has
				// refused those since feat/mod-version-pin; "isn't published
				// for X" would be the wrong sentence about one): no verdict
				// formed about the pin, so the stored one stays — never an ok
				// nobody earned.
				continue
			}
		}
		buf = append(buf, pendingVerdict{mod: m, srv: srv, state: state})
		if state == store.ModStatePinMismatch && m.InstallState != store.ModStatePinMismatch {
			pinFlagged++
			pinServers[m.ServerID] = struct{}{}
		}
		if store.IsFatalModState(state) {
			switch m.InstallState {
			case store.ModStateOK:
				okToFatal++
				flaggedServers[m.ServerID] = struct{}{}
			case "":
				emptyToFatal++
				flaggedServers[m.ServerID] = struct{}{}
			}
		}
	}

	if ctx.Err() != nil {
		// The context died mid-batch (process shutdown, most likely) —
		// review round 2, Min-1. Every buffered write below would fail
		// identically against a context this stale, so attempting them
		// anyway would be an N-line log storm for one event, not N signals
		// worth acting on. Nothing was written; the next sweep re-checks
		// these mods fresh.
		log.Printf("modcheck: sweep cancelled mid-batch after forming %d verdict(s); writing nothing", len(buf))
		return 0, 0
	}

	checked = len(buf)
	// distinctServers counts only servers in flaggedServers (review round 3,
	// Imp-2) — see that map's doc for why counting every server in the batch
	// was wrong. Reported in BatchAbandoned so the ops page states what
	// actually tripped the gate, not how big the sweep happened to be.
	distinctServers := len(flaggedServers)

	// Gate A: see blastRadiusAbsolute/blastRadiusFraction's doc.
	if checked > 0 && okToFatal > blastRadiusAbsolute && float64(okToFatal) > blastRadiusFraction*float64(checked) {
		c.abandon(BatchAbandoned{Reason: "ok_to_fatal", Checked: checked, FlaggedRows: okToFatal, DistinctServers: distinctServers})
		return 0, 0
	}
	// Gate B (review round 2, Imp-1): see blastRadiusMultiServerFraction's
	// doc for why Gate A alone is inert on deploy day, and why the
	// multi-server condition is what keeps this one from blocking the
	// legitimate single-server version-bump case. distinctServers here means
	// "servers going fatal", not "servers in the batch" (Imp-2) — a single
	// modded server's own 40-fatal version bump reports distinctServers==1
	// even if twenty unrelated healthy servers were swept in the same run.
	flagged := okToFatal + emptyToFatal
	if checked > 0 && distinctServers > 1 && flagged > blastRadiusAbsolute && float64(flagged) > blastRadiusMultiServerFraction*float64(checked) {
		c.abandon(BatchAbandoned{Reason: "empty_to_fatal_multi_server", Checked: checked, FlaggedRows: flagged, DistinctServers: distinctServers})
		return 0, 0
	}

	// Gate P: pin_mismatch is advisory — no jar dropped, no alert — but a CF
	// files endpoint answering 404 for everything (catalog maps that to
	// ErrPinNotABuild) would still flip every pinned CurseForge row in the
	// fleet at once and write an audit row for each: the outage shape Gates A
	// and B exist for. A real cause (a version change) moves ONE server at a
	// time, so the gate needs more than one server, like Gate B.
	if checked > 0 && len(pinServers) > 1 && pinFlagged > blastRadiusAbsolute && float64(pinFlagged) > blastRadiusFraction*float64(checked) {
		c.abandon(BatchAbandoned{Reason: "to_pin_mismatch_multi_server", Checked: checked, FlaggedRows: pinFlagged, DistinctServers: len(pinServers)})
		return 0, 0
	}

	byServer := map[string][]Change{}
	var order []string // first-seen order, so OnSweepComplete fires deterministically
	for _, p := range buf {
		prev, found, err := c.st.SetServerModInstallStateForSpec(ctx, p.mod.ServerID, p.mod.Source, p.mod.ProjectID, p.mod.VersionSpec, p.state)
		if err != nil {
			log.Printf("modcheck: write verdict %s/%s: %v", p.mod.ServerID, p.mod.ProjectID, err)
			continue
		}
		if !found {
			continue // mod row deleted concurrently — gone, nothing to report
		}
		if prev == p.state {
			continue // checked_at still advanced (see the store doc); no Change to report
		}
		changed++
		ev := Change{
			ServerID: p.mod.ServerID, Source: p.mod.Source, ProjectID: p.mod.ProjectID,
			Name: p.mod.Name, From: prev, To: p.state,
			Type: p.srv.Type, Version: p.srv.Version,
			Hostname: p.srv.Hostname, AlertWebhookURL: p.srv.AlertWebhookURL,
			AccountID: p.srv.AccountID,
		}
		if _, seen := byServer[ev.ServerID]; !seen {
			order = append(order, ev.ServerID)
		}
		byServer[ev.ServerID] = append(byServer[ev.ServerID], ev)
	}
	if c.opts.OnSweepComplete != nil {
		for _, serverID := range order {
			c.opts.OnSweepComplete(serverID, byServer[serverID])
		}
	}
	return checked, changed
}

// Sweep checks one batch, least recently checked first, and returns how many
// rows had a verdict FORMED this run (not necessarily written — see
// sweepBatch's doc on what "checked" means) and how many of those verdicts
// actually changed the stored value. Returns (0, 0) — writing and
// dispatching nothing — when a blast-radius gate abandons the run; see
// BatchAbandoned's doc.
func (c *Checker) Sweep(ctx context.Context) (checked, changed int) {
	mods, err := c.st.ListServerModsForCheck(ctx, c.opts.BatchLimit)
	if err != nil {
		log.Printf("modcheck: list mods: %v", err)
		return 0, 0
	}
	if len(mods) == 0 {
		return 0, 0
	}
	servers, err := c.st.ListServers(ctx)
	if err != nil {
		log.Printf("modcheck: list servers: %v", err)
		return 0, 0
	}
	return c.sweepBatch(ctx, mods, indexServers(servers))
}

// SweepServer re-earns every verdict on one server immediately, rather than
// waiting for Sweep's fleet-wide rotation to reach it. It exists for the
// version-change path: clearing a server's verdicts and leaving them to be
// re-earned up to an hour later would leave a working plugin looking
// unvalidated in the meantime.
//
// Resolves the target via GetServer rather than Sweep's fleet-wide ListServers
// (which also hydrates ports and mods for every server): SweepServer only
// ever needs the one row it was called for.
//
// Uploads have no catalog identity. ListServerMods returns them (unlike
// ListServerModsForCheck, which filters them out in SQL), so they are filtered
// out here before sweepBatch ever sees them.
func (c *Checker) SweepServer(ctx context.Context, serverID string) (checked, changed int) {
	mods, err := c.st.ListServerMods(ctx, serverID)
	if err != nil {
		log.Printf("modcheck: list mods for server %s: %v", serverID, err)
		return 0, 0
	}
	var filtered []store.ServerMod
	for _, m := range mods {
		if m.Source != "upload" {
			filtered = append(filtered, m)
		}
	}
	if len(filtered) == 0 {
		return 0, 0
	}
	srv, err := c.st.GetServer(ctx, serverID)
	if err != nil {
		log.Printf("modcheck: get server %s: %v", serverID, err)
		return 0, 0
	}
	return c.sweepBatch(ctx, filtered, map[string]store.Server{serverID: srv})
}
