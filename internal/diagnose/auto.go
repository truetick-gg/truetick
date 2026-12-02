package diagnose

import (
	"context"
	"log"
	"sync"
	"time"
)

// RunFunc executes one diagnosis of serverID right now. Mirrors Router.
// Diagnose's own contract (internal/cluster/router.go): error means
// "unknown," and the caller must record NOTHING — never a zero-value
// Snapshot standing in for "we didn't measure."
type RunFunc func(ctx context.Context, serverID string) (Snapshot, error)

// SaveFunc persists one already-taken snapshot.
type SaveFunc func(ctx context.Context, snap Snapshot) error

// LastFunc answers "when was serverID last diagnosed, of ANY kind" (auto or
// manual). It deliberately does not distinguish kind: spec §5's third
// cooldown is exactly this symmetry — a manual run the owner just triggered
// must suppress the next automatic one, and an automatic one must suppress
// a manual re-click, without either side special-casing the other's kind.
// found=false means the server has never been diagnosed.
type LastFunc func(ctx context.Context, serverID string) (last time.Time, found bool, err error)

// NodeForFunc resolves the node currently running serverID, for the
// node-wide cooldown below.
//
// This exists, instead of OnDip simply taking a nodeID parameter, because
// of where OnDip is actually called from: the collector's hot scrape path
// (internal/serverstats/collector.go, ~line 284) only carries a
// serverstats.ServerAddr, which has no node id field — dragging one through
// that struct for the sake of this one cold feature would be a bad trade.
// Resolving the node lazily, only when a dip actually fires, keeps the hot
// path untouched.
//
// ok=false means the node is not known right now (e.g. a race with the
// server being deleted, or a registry that has not caught up yet). OnDip
// must not treat that as some sentinel node id — a fabricated id could
// collide with a real node's cooldown entry, silently gating an unrelated
// node. Instead, an unresolved node simply skips the node-wide cooldown:
// the snapshot is still taken, gated only by the per-server/manual cooldown.
type NodeForFunc func(serverID string) (nodeID string, ok bool)

// AutoConfig sets the two cooldown durations AutoSnapshotter enforces
// itself. The third cooldown from spec §5 — shared with the manual button —
// is not a duration here at all: it falls out of LastFunc being
// kind-agnostic (see its doc comment).
type AutoConfig struct {
	PerServer time.Duration // one auto/manual diagnosis per SERVER per this
	PerNode   time.Duration // one auto diagnosis per NODE per this
}

// AutoSnapshotter takes at most one lag diagnosis per DipDown event
// (serverstats.DipDetector), gated by the three cooldowns spec §5 names:
//
//  1. per-node, in memory, checked FIRST: when a NODE sinks, every server on
//     it dips at once, and profiling all of them would finish off the node
//     precisely when it is already struggling — a diagnostic tool that
//     worsens the thing it diagnoses is not a diagnostic tool. Not
//     persisted: it is a rate limit on the tool itself, not evidence, and
//     does not need to survive a control-plane restart.
//  2. per-server, backed by LastFunc: an hour-long dip must not produce
//     twenty diagnoses of the same server.
//  3. shared with the manual "Diagnose now" button: LastFunc reads the
//     latest diagnosis of ANY kind, so a manual run just taken suppresses
//     the automatic one and vice versa, with neither side aware of the
//     other's existence.
type AutoSnapshotter struct {
	run    RunFunc
	save   SaveFunc
	last   LastFunc
	nodeOf NodeForFunc
	cfg    AutoConfig
	now    func() time.Time

	mu       sync.Mutex
	nodeLast map[string]time.Time
}

// NewAutoSnapshotter builds an AutoSnapshotter. now is injected for
// deterministic tests, same convention as DipDetector's caller and every
// other clock-reading type in this slice.
func NewAutoSnapshotter(run RunFunc, save SaveFunc, last LastFunc, nodeOf NodeForFunc, cfg AutoConfig, now func() time.Time) *AutoSnapshotter {
	return &AutoSnapshotter{
		run: run, save: save, last: last, nodeOf: nodeOf, cfg: cfg, now: now,
		nodeLast: map[string]time.Time{},
	}
}

// OnDip is called for every DipDown event. It applies the three cooldowns
// from spec §5 and takes at most one snapshot.
//
// The node cooldown is reserved (its timestamp written) as soon as OnDip
// decides to proceed past it — BEFORE running or saving anything, not
// after. A sinking node fires DipDown for many servers in a very short
// window; reserving only on success would let a burst of near-simultaneous
// calls all pass the node check before any of them finishes, defeating the
// exact protection this cooldown exists for.
func (a *AutoSnapshotter) OnDip(ctx context.Context, serverID string) {
	nodeID, nodeKnown := a.nodeOf(serverID)

	if nodeKnown {
		a.mu.Lock()
		last, ok := a.nodeLast[nodeID]
		now := a.now()
		if ok && now.Sub(last) < a.cfg.PerNode {
			a.mu.Unlock()
			return
		}
		a.nodeLast[nodeID] = now
		a.mu.Unlock()
	}
	// nodeKnown == false: the node-wide cooldown is skipped entirely (see
	// NodeForFunc's doc comment) — fall through to the per-server cooldown
	// and, absent that, still take the snapshot.

	last, found, err := a.last(ctx, serverID)
	if err != nil {
		log.Printf("diagnose: auto-snapshot cooldown check for %s: %v", serverID, err)
		return
	}
	if found && a.now().Sub(last) < a.cfg.PerServer {
		return
	}

	snap, err := a.run(ctx, serverID)
	if err != nil {
		// RunFunc's contract (Router.Diagnose's own doc comment) is that an
		// error means "unknown" — recording an empty Snapshot here would
		// read back as "we measured everything and it was all clean," the
		// exact fabricated-alibi shape hard rule 5 forbids.
		log.Printf("diagnose: auto-snapshot for %s: %v", serverID, err)
		return
	}
	// Belt-and-suspenders, not a live workaround: both legs now stamp
	// Snapshot.ServerID themselves — the local leg's probe composition
	// (cmd/controlplane/diagnoseprobe.go) and, since lag-diagnostics Task
	// 10b (ruling R29), the remote leg's mapDiagnostic (internal/cluster/
	// remote.go) too, from the id it was asked to diagnose. Before R29 the
	// remote leg's wire DiagnosticSnapshot carried no server-id field at
	// all, so a server on an agent node came back with ServerID=="" here,
	// and RunServerDiagnostic (internal/api/diagnostics.go) had
	// independently discovered and patched around the same gap. This guard
	// is now unreachable in practice; it stays because OnDip already has
	// serverID as its own parameter for free, and a defensive stamp costs
	// nothing against a future Node implementation that regresses the same
	// way.
	if snap.ServerID == "" {
		snap.ServerID = serverID
	}
	if err := a.save(ctx, snap); err != nil {
		log.Printf("diagnose: auto-snapshot save for %s: %v", serverID, err)
		return
	}
}
