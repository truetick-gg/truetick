// Package capwatch watches per-region free capacity against a configured
// buffer target and alerts the operator (semi-auto policy, strategy W2/D2):
// it never provisions anything — the reactive path stays behind
// fleet.autoProvision (W1). Metrics are the existing CapacitySnapshots the
// Router already transports from every node; a real paid-admission refusal
// (PaidWakeBusy delta) alerts immediately, a soft breach only after it is
// sustained. Node states other than "active" do not count as capacity.
package capwatch

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

type Deps struct {
	ListNodes func(ctx context.Context) ([]store.Node, error)
	Snapshot  func(nodeID string) (lifecycle.CapacitySnapshot, bool)
	// LookupServer resolves a refused server id to its record, so the alert
	// can name the server the way its owner does (hostname, account) and not
	// by opaque id alone. Optional: a nil dep, or a miss, degrades that line
	// to the bare id — a refusal is never dropped because its record could
	// not be read.
	LookupServer func(ctx context.Context, id string) (store.Server, bool)
	Notify       func(subject, body string)
	FetchStock   func(ctx context.Context, region string) string
	Logf         func(format string, args ...any)
}

type Config struct {
	MinFreeCores    float64
	MinFreeRamMB    int
	SustainedFor    time.Duration
	AlertCooldown   time.Duration
	RefusalCooldown time.Duration
	// Contention detector (spec 2026-09-09 §3.1.3) — per NODE, not region.
	// Busy: Σ actual cores / usable cores > ContentionBusyFraction sustained
	// for ContentionSustainedFor. Throttle: any container throttled more than
	// ContentionThrottlePct of its CFS periods (immediate). Either alerts,
	// once per ContentionAlertCooldown; a recovery notice follows when both
	// clear. Nodes without a reading (zero ContentionAt) are skipped — an old
	// agent is "unknown", never "idle". Both thresholds at 0 leaves the
	// detector inert (not configured).
	ContentionBusyFraction  float64
	ContentionThrottlePct   float64
	ContentionSustainedFor  time.Duration
	ContentionAlertCooldown time.Duration
}

// maxNamedRefusals bounds how many refused servers one alert lists. The
// Discord notifier truncates the whole subject+body payload at 1900 chars
// (NewNotifier), so an unbounded list would silently eat the node breakdown
// and the OVH stock block underneath it. Anything beyond this is COUNTED and
// said out loud, never quietly dropped.
const maxNamedRefusals = 12

type regionState struct {
	breachSince time.Time // zero = no active breach
	lastAlert   time.Time
	alerted     bool // breach alert sent, recovery notice pending
	lastRefusal time.Time
	// pending are refusals seen since the last refusal alert went out, and
	// pendingDelta is the counter movement over the same span. They are
	// per-region state rather than per-tick because RefusalCooldown is an
	// hour: without them, every refusal inside that hour would be dropped on
	// the floor and the operator would learn about one of them ever.
	pending      []pendingRefusal
	pendingDrop  int // refusals older than the newest maxNamedRefusals, counted not listed
	pendingDelta uint64
}

// nodeContention is the detector's per-NODE memory. It is deliberately not
// folded into regionState: contention is a property of one machine's cores —
// a region is a fine place to ask "is there room to sell", and a useless one
// to ask "whose neighbours are fighting".
type nodeContention struct {
	busySince time.Time // zero = not currently over the busy fraction
	// clearSince is when the node first looked clear again while an alert was
	// standing. The recovery notice waits out ContentionSustainedFor on it, so
	// a value oscillating around the threshold cannot produce an
	// alert/cleared/alert stream out of one incident.
	clearSince time.Time
	lastAlert  time.Time
	alerted    bool              // contention alert sent, recovery notice pending
	raisedBy   contentionTrigger // which trigger(s) raised the standing alert
}

// contentionTrigger records WHICH of the two independent triggers raised the
// standing alert. Recovery has to clear the same trigger that fired: an alert
// raised by throttle cannot be closed by a node that stopped reporting a
// throttle figure (-1), because "we no longer measure it" is not "it stopped".
type contentionTrigger uint8

const (
	triggerBusy     contentionTrigger = 1 << 0
	triggerThrottle contentionTrigger = 1 << 1
)

func (t contentionTrigger) String() string {
	switch t {
	case triggerBusy:
		return "busy"
	case triggerThrottle:
		return "throttle"
	case triggerBusy | triggerThrottle:
		return "busy+throttle"
	default:
		return "none"
	}
}

// pendingRefusal is one refusal plus the node that refused it (the node id is
// not in the wire record — it is the map key the snapshot came from).
type pendingRefusal struct {
	lifecycle.PaidRefusal
	NodeID string
}

type Monitor struct {
	d   Deps
	cfg Config
	now func() time.Time

	regions      map[string]*regionState
	contention   map[string]*nodeContention // nodeID -> contention detector state
	lastPaidBusy map[string]uint64          // nodeID -> last seen cumulative counter
	seenBusy     map[string]bool            // nodeID был виден хотя бы раз (база снята)
}

func New(d Deps, cfg Config, now func() time.Time) *Monitor {
	return &Monitor{d: d, cfg: cfg, now: now,
		regions: map[string]*regionState{}, contention: map[string]*nodeContention{},
		lastPaidBusy: map[string]uint64{}, seenBusy: map[string]bool{}}
}

type regionAgg struct {
	freePaidCores float64
	freeRamMB     int
	refusalDelta  uint64
	refusals      []pendingRefusal // new refusals this tick, with the node that refused
	lines         []string         // per-node breakdown for alert bodies
}

func (m *Monitor) Tick(ctx context.Context) {
	nodes, err := m.d.ListNodes(ctx)
	if err != nil {
		m.d.Logf("capwatch: list nodes: %v", err)
		return
	}
	agg := map[string]*regionAgg{}
	for _, n := range nodes {
		snap, ok := m.d.Snapshot(n.ID)
		if !ok && !expectsReading(n.State) {
			m.contentionGap(n.ID) // not wired: nothing to observe this tick
			continue
		}
		a := agg[n.Region]
		if a == nil {
			a = &regionAgg{}
			agg[n.Region] = a
		}
		// A node that should answer but gave no reading: !ok — its read
		// failed, timed out, or the heartbeat liveness reports it down
		// (cluster.Router.CapacityForNode) — or an ALL-ZERO snapshot, which is
		// how a failed read arrived before the router could say ok=false, and
		// which still is no measurement: a node with neither usable cores nor
		// usable RAM does not exist. Taking either for a reading poisons
		// everything downstream: the counter baseline rebases to 0, so the
		// next successful poll reads the node's entire lifetime refusal count
		// as one tick's delta and fires a "paid admission refused" alert for
		// refusals that happened hours ago, or never. The node is named in the
		// breakdown instead (docs/ops/deploy.md tells the operator what the
		// line means) and counts nothing.
		if !ok || (snap.CoresUsable <= 0 && snap.RAMUsableMB <= 0) {
			a.lines = append(a.lines, fmt.Sprintf("  %s: no capacity reading (node unreachable?)", n.ID))
			m.contentionGap(n.ID) // an unreachable node is not an observation either
			continue
		}
		// Refusal counters are meaningful on every reachable node regardless
		// of state; free capacity only on active ones.
		prev, seen := m.lastPaidBusy[n.ID], m.seenBusy[n.ID]
		delta := uint64(0)
		if seen && snap.PaidWakeBusy > prev {
			delta = snap.PaidWakeBusy - prev
		}
		if seen {
			// PaidRefusal.Seq IS the counter value at the moment of refusal,
			// so the previous counter reading is exactly the high-water mark
			// of what we have already reported — no separate cursor needed.
			// A counter that went BACKWARDS means the agent restarted: its
			// ring restarted with it, so the old high-water would swallow
			// every refusal until the node passed its pre-restart count.
			since := prev
			if snap.PaidWakeBusy < prev {
				since = 0
			}
			for _, r := range snap.RecentPaidRefusals {
				if r.Seq > since {
					a.refusals = append(a.refusals, pendingRefusal{PaidRefusal: r, NodeID: n.ID})
				}
			}
		}
		// First sight of a node consumes its ring without reporting, for the
		// same reason the counter takes a silent baseline: those refusals
		// predate this monitor and were possibly already alerted by the
		// process before a control-plane restart.
		m.lastPaidBusy[n.ID], m.seenBusy[n.ID] = snap.PaidWakeBusy, true

		a.refusalDelta += delta
		if n.State != "active" {
			// A cordoned/draining node is not watched for contention, so its
			// windows must not keep accruing while nobody is looking either.
			m.contentionGap(n.ID)
			continue
		}
		// Contention is per-node and independent of the region aggregate: a
		// region with cores to spare can still have one node whose tenants are
		// fighting over the same physical cores.
		m.evalContention(n, snap)
		freeCores := (snap.CoresUsable - snap.FreePoolCores) - snap.PaidCoresUsed
		freeRAM := snap.RAMUsableMB - snap.RAMUsedMB
		a.freePaidCores += freeCores
		a.freeRamMB += freeRAM
		a.lines = append(a.lines, fmt.Sprintf("  %s: %.1f paid cores free, %d MB free, %d active servers",
			n.ID, freeCores, freeRAM, snap.ActiveServers))
	}

	names := make([]string, 0, len(agg))
	for r := range agg {
		names = append(names, r)
	}
	sort.Strings(names)
	for _, region := range names {
		m.evalRegion(ctx, region, agg[region])
	}
}

// expectsReading reports whether a node in this state is wired into the router
// and so should answer a capacity read. nodereg wires every remote node that is
// not terminated, and keeps a "down" one wired so it can come back on its next
// heartbeat. A terminated node has been unwired and a provisioning one has not
// bootstrapped yet: for either, no reading is the normal answer, not an outage.
func expectsReading(state string) bool {
	switch state {
	case "active", "down", "cordoned", "draining":
		return true
	}
	return false
}

func (m *Monitor) evalRegion(ctx context.Context, region string, a *regionAgg) {
	st := m.regions[region]
	if st == nil {
		st = &regionState{}
		m.regions[region] = st
	}
	now := m.now()

	// Accumulate first, alert second: a refusal that lands inside the cooldown
	// must still be carried into the next alert rather than dropped.
	st.pendingDelta += a.refusalDelta
	st.pending = append(st.pending, a.refusals...)
	if over := len(st.pending) - maxNamedRefusals; over > 0 {
		st.pending = append(st.pending[:0], st.pending[over:]...)
		st.pendingDrop += over
	}
	if (st.pendingDelta > 0 || len(st.pending) > 0) && now.Sub(st.lastRefusal) >= m.cfg.RefusalCooldown {
		st.lastRefusal = now
		// The count is the larger of the two honest readings. They can differ
		// legitimately: an agent that predates the identity field reports only
		// the counter (named = 0), and an agent that just restarted reports
		// only identities (its counter went backwards, so the delta is 0).
		count := st.pendingDelta
		if n := uint64(len(st.pending) + st.pendingDrop); n > count {
			count = n
		}
		m.d.Notify(
			fmt.Sprintf("[truetick] PAID ADMISSION REFUSED in %s (+%d)%s", region, count, refusalSubjectTail(st.pending)),
			fmt.Sprintf("A paying create/wake was refused for capacity in region %q (%d since the last alert).\n%s\n\nNode capacity now:\n%s\n%s",
				region, count, m.refusalDetail(ctx, st), strings.Join(a.lines, "\n"), m.stock(ctx, region)),
		)
		st.pending, st.pendingDrop, st.pendingDelta = nil, 0, 0
	}

	breach := a.freePaidCores < m.cfg.MinFreeCores || a.freeRamMB < m.cfg.MinFreeRamMB
	switch {
	case breach && st.breachSince.IsZero():
		st.breachSince = now
	case breach:
		if now.Sub(st.breachSince) >= m.cfg.SustainedFor && now.Sub(st.lastAlert) >= m.cfg.AlertCooldown {
			st.lastAlert, st.alerted = now, true
			m.d.Notify(
				fmt.Sprintf("[truetick] capacity buffer low in %s: %.1f cores / %d MB free", region, a.freePaidCores, a.freeRamMB),
				fmt.Sprintf("Region %q free paid capacity is below target (min %.1f cores / %d MB) for %s.\n%s\n%s\nRunbook: docs/ops/deploy.md §capacity-alert",
					region, m.cfg.MinFreeCores, m.cfg.MinFreeRamMB, m.cfg.SustainedFor, strings.Join(a.lines, "\n"), m.stock(ctx, region)),
			)
		}
	case !breach && st.alerted:
		// Recovery closes the incident: reset the cooldown anchor too, or a
		// genuinely new sustained breach right after would sit silenced for up
		// to AlertCooldown while the operator's last signal reads "recovered".
		st.breachSince, st.alerted, st.lastAlert = time.Time{}, false, time.Time{}
		m.d.Notify(
			fmt.Sprintf("[truetick] capacity recovered in %s: %.1f cores / %d MB free", region, a.freePaidCores, a.freeRamMB),
			fmt.Sprintf("Region %q is back above the buffer target.", region),
		)
	default:
		st.breachSince = time.Time{}
	}
}

// evalContention is the per-node CPU-contention detector (spec 2026-09-09
// §3.1.3). It runs on ACTIVE nodes only and shares nothing with the capacity
// path above: capacity asks "can we still sell here", contention asks "are the
// servers already here getting the cores they were promised".
//
// Two independent triggers, either of which alerts (once per cooldown):
//   - busy: Σ actual cores of the running game containers, as a fraction of
//     USABLE cores (= physical cores minus the reservation headroom), stays
//     above ContentionBusyFraction for ContentionSustainedFor. Physical cores
//     are not on the capacity wire, so usable is what we can honestly divide
//     by — and 80 % of usable is a stricter (earlier-firing) bar than 80 % of
//     physical, which is the conservative side to err on for an alert.
//   - throttle: the worst container in the set was throttled on more than
//     ContentionThrottlePct of its CFS periods. That is the kernel saying a
//     container wanted CPU and did not get it, so it fires immediately — no
//     sustain window.
//
// Recovery is deliberately asymmetric to raising. An alert closes only on a
// reading that SHOWS its trigger gone (a throttle-raised alert needs a known
// throttle figure at or under the threshold; the -1 "no figure" reading holds
// the alert open), and only after that clear state has held for
// ContentionSustainedFor. Both sustain windows count only OBSERVED time —
// a tick with no reading restarts them.
func (m *Monitor) evalContention(n store.Node, snap lifecycle.CapacitySnapshot) {
	if m.cfg.ContentionBusyFraction <= 0 && m.cfg.ContentionThrottlePct <= 0 {
		return // detector not configured
	}
	// Zero ContentionAt means NO READING — an agent predating the wire fields,
	// an unreachable node, a collector with nothing fresh. "No reading" is
	// unknown, never idle: skipping is the only honest move, and it also keeps
	// a stale/absent reading from clearing a real alert (the recovery notice
	// below is unreachable for such a node).
	if snap.ContentionAt.IsZero() || snap.CoresUsable <= 0 {
		m.contentionGap(n.ID)
		return
	}
	now := m.now()
	st := m.contention[n.ID]
	if st == nil {
		st = &nodeContention{}
		m.contention[n.ID] = st
	}
	frac := snap.BusyCores / snap.CoresUsable
	busy := m.cfg.ContentionBusyFraction > 0 && frac > m.cfg.ContentionBusyFraction
	// MaxThrottlePct < 0 is "CPU was measured, no container carried a throttle
	// figure" — unknown, and `unknown > threshold` must stay false. The
	// comparison below already gives that, and the body renders it as n/a
	// rather than as a fabricated 0.0%.
	throttled := m.cfg.ContentionThrottlePct > 0 && snap.MaxThrottlePct > m.cfg.ContentionThrottlePct
	if busy {
		if st.busySince.IsZero() {
			st.busySince = now
		}
	} else {
		st.busySince = time.Time{}
	}
	sustained := busy && now.Sub(st.busySince) >= m.cfg.ContentionSustainedFor
	if sustained || throttled {
		st.clearSince = time.Time{} // still contending: any recovery run restarts
		trigger := contentionTrigger(0)
		if sustained {
			trigger |= triggerBusy
		}
		if throttled {
			trigger |= triggerThrottle
		}
		// The standing alert accumulates its triggers even while the cooldown
		// suppresses the notification: a throttle spike that arrives during a
		// busy incident still has to be cleared by a real throttle reading.
		st.raisedBy |= trigger
		if !st.alerted || now.Sub(st.lastAlert) >= m.cfg.ContentionAlertCooldown {
			// The runbook anchor below (deploy.md §model-b-w4) is written by
			// task 8 of this plan — the two must stay in sync, an alert that
			// points an operator at a section that does not exist is worse
			// than one that points at nothing.
			subject := fmt.Sprintf("[truetick] CPU CONTENTION on %s (%s)", n.ID, n.Region)
			// The explanation depends on WHICH trigger fired: only the busy
			// trigger (Σ actual cores vs usable) says anything about neighbours.
			// Per-container throttling is the kernel enforcing that one
			// container's OWN cgroup cpu.max burst cap — it fires even with the
			// rest of the node idle, so pinning it on neighbours would be a false
			// causal claim (hard rules 5/10; a single pinned server, e.g.
			// walnutsmp, trips this with nobody else contending).
			var explanation string
			switch {
			case sustained && throttled:
				explanation = fmt.Sprintf(
					"Busy > %.0f%% of usable cores for %s means servers are contending for the node's cores and are being held to their baseline, "+
						"and at least one container is also throttled at its cap (%.1f%%).",
					100*m.cfg.ContentionBusyFraction, m.cfg.ContentionSustainedFor, snap.MaxThrottlePct)
			case sustained:
				explanation = fmt.Sprintf(
					"Busy > %.0f%% of usable cores for %s means servers are contending for the node's cores and are being held to their baseline.",
					100*m.cfg.ContentionBusyFraction, m.cfg.ContentionSustainedFor)
			default: // throttle only — reachable here only when sustained is false (see the `if` above)
				explanation = fmt.Sprintf(
					"Trigger: throttle — at least one container is pinned at its own CPU cap (%.1f%% of its CFS periods throttled); "+
						"that server wants more than its burst cap. This does NOT by itself mean neighbours are under CPU pressure: node busy is %.0f%% of usable cores. "+
						"Look at that server's MSPT and its tier; the table (cpuTiers) decides its cap.",
					snap.MaxThrottlePct, 100*frac)
			}
			body := fmt.Sprintf(
				"Trigger: %s.\n"+
					"Node %s: %.2f actual cores busy of %.1f usable (%.0f%% of usable cores = cores minus headroom), worst container throttle %s of CFS periods, reading at %s.\n"+
					"%s "+
					"Check MSPT on this node (panel) before deciding; rollback = revert cpuTiers on this node's config (deploy.md §model-b-w4).",
				trigger,
				n.ID, snap.BusyCores, snap.CoresUsable, 100*frac, throttlePctText(snap.MaxThrottlePct), snap.ContentionAt.UTC().Format(time.RFC3339),
				explanation)
			m.d.Notify(subject, body)
			st.alerted, st.lastAlert = true, now
		}
		return
	}
	if !st.alerted {
		st.clearSince = time.Time{}
		return
	}
	// An alert is standing. Closing it needs a reading that actually shows the
	// trigger gone — not merely one that fails to show it present.
	clear := !busy
	if st.raisedBy&triggerThrottle != 0 {
		// -1 is "no throttle figure in this reading". It is unknown, and
		// unknown must not close a throttle alert: the containers may still be
		// throttling with nobody looking. A known figure at or under the
		// threshold does close it.
		clear = clear && snap.MaxThrottlePct >= 0 && snap.MaxThrottlePct <= m.cfg.ContentionThrottlePct
	}
	if !clear {
		st.clearSince = time.Time{}
		return
	}
	// Clear has to HOLD for the same window a breach does, or a value
	// oscillating around the threshold turns one incident into an
	// alert/cleared/alert stream and the operator learns to ignore all three.
	if st.clearSince.IsZero() {
		st.clearSince = now
	}
	if now.Sub(st.clearSince) < m.cfg.ContentionSustainedFor {
		return
	}
	m.d.Notify(fmt.Sprintf("[truetick] CPU contention cleared on %s", n.ID),
		fmt.Sprintf("Node %s: %.2f cores busy of %.1f usable, worst throttle %s, clear since %s.",
			n.ID, snap.BusyCores, snap.CoresUsable, throttlePctText(snap.MaxThrottlePct), st.clearSince.UTC().Format(time.RFC3339)))
	st.alerted, st.raisedBy, st.clearSince = false, 0, time.Time{}
}

// contentionGap restarts a node's contention sustain windows because this tick
// produced no usable reading for it. There are four ways that happens and every
// one of them has to land here, or the window silently counts unobserved time:
// no snapshot at all, an all-zero "unreachable" snapshot, a node that is not
// active, and a snapshot whose contention fields are empty (zero ContentionAt).
//
// "Busy for five minutes" has to mean five minutes we actually WATCHED —
// carrying busySince across a hole would let two samples an hour apart, with
// nothing observed between them, satisfy the window and page an operator about
// a node nobody measured. clearSince restarts for the mirror reason.
//
// A standing alert is deliberately NOT cleared here: a gap is an absence of
// evidence, never evidence of recovery.
func (m *Monitor) contentionGap(nodeID string) {
	if st := m.contention[nodeID]; st != nil {
		st.busySince, st.clearSince = time.Time{}, time.Time{}
	}
}

// throttlePctText renders the worst-container throttle for an alert body.
// A negative value is the wire's "measured for CPU, no throttle figure"
// sentinel — printing it as 0.0% would state a measurement nobody took, and
// printing "-1.0%" is nonsense, so it reads n/a.
func throttlePctText(pct float64) string {
	if pct < 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", pct)
}

// refusalSubjectTail names the refused server in the SUBJECT line. Discord
// shows the subject first and an operator reading it on a phone should learn
// what broke without opening the body — "a paying wake was refused in eu" is
// exactly the alert this whole mechanism exists to replace.
func refusalSubjectTail(pending []pendingRefusal) string {
	if len(pending) == 0 {
		return "" // counter-only reading (old agent): nothing honest to name
	}
	// Newest first: the operator is being paged about what just happened.
	r := pending[len(pending)-1]
	tail := fmt.Sprintf(": %s on %s", r.ServerID, r.NodeID)
	if n := len(pending) - 1; n > 0 {
		tail += fmt.Sprintf(" (+%d more)", n)
	}
	return tail
}

// refusalDetail renders one line per named refusal. Everything on the line is
// measured: the ask comes from the refusing node, the hostname/account from
// the servers table. A server whose record can't be read says so rather than
// being left out or guessed at.
func (m *Monitor) refusalDetail(ctx context.Context, st *regionState) string {
	if len(st.pending) == 0 {
		return "No per-server detail (the refusing node predates it — upgrade the agent to name the server)."
	}
	var b strings.Builder
	b.WriteString("Refused servers (newest last):\n")
	for _, r := range st.pending {
		at := "time unknown"
		if !r.At.IsZero() {
			at = r.At.UTC().Format("15:04:05Z")
		}
		who := "no server record — deleted since?"
		if m.d.LookupServer != nil {
			if srv, ok := m.d.LookupServer(ctx, r.ServerID); ok {
				who = fmt.Sprintf("%s, account %s", srv.Hostname, srv.AccountID)
			}
		}
		b.WriteString(fmt.Sprintf("  %s  %s (%s)  %s %d MB / %.1f cores — %s out of %s\n",
			at, r.ServerID, who, r.Plan, r.RamMB, r.CPUs, r.NodeID, r.Reason))
	}
	if st.pendingDrop > 0 {
		b.WriteString(fmt.Sprintf("  ...and %d earlier refusal(s) not listed (alert lists the newest %d).\n", st.pendingDrop, maxNamedRefusals))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *Monitor) stock(ctx context.Context, region string) string {
	if m.d.FetchStock == nil {
		return ""
	}
	if s := m.d.FetchStock(ctx, region); s != "" {
		return "OVH stock:\n" + s
	}
	return ""
}

// Run drives Tick on a ticker until ctx is cancelled.
func (m *Monitor) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Tick(ctx)
		}
	}
}
