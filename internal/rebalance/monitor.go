// Monitor is the periodic loop that ties tasks 6, 9, 10 and 11 together: it
// scores every node's expected peak demand (Demand/AtRisk), and for any node
// that looks like it will exceed its buffered ceiling, tries to shed its
// cheapest eligible hot server (Candidates) onto a qualifying same-region
// target (PickTarget), through the existing move primitive (task 6/7).
//
// It ships with Config.Enabled = false as the intended day-1 rollout state:
// disabled, Tick still runs the FULL decision — score every at-risk node,
// pick a candidate, re-measure its live size, pick a target — and logs
// exactly what it would have done, it just never calls Deps.Move. That is a
// week of dry-run on prod: the founder compares the logged decisions against
// reality before flipping Enabled to true.
//
// MaxMovesPerTick/MaxMovesPerDay bound only REAL Deps.Move calls (Enabled=
// true) — they never gate which at-risk nodes get evaluated or logged, in
// either mode. Getting this wrong once already cost a review round: an
// earlier revision spent the move budget in dry-run too, which (a) meant
// only the alphabetically-first at-risk node was ever visible in a given
// tick and (b) burned the whole day's budget inside the first ~50 minutes,
// after which the loop went completely silent until UTC midnight. See
// settleNode's doc for the current, budget-decoupled evaluation order.
package rebalance

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Deps are the calls the loop makes into the rest of the control-plane.
// Every field is a plain func — no interfaces — mirroring
// internal/capwatch.Deps, so tests wire arbitrary stubs with no mocking
// framework.
type Deps struct {
	ListNodes   func(ctx context.Context) ([]Node, error)
	ListServers func(ctx context.Context, nodeID string) ([]Server, error)
	Blockers    func(ctx context.Context, serverID string) (Blockers, error)
	// MeasureMB re-measures a server's disk usage live (task 6's DirSize),
	// overriding whatever disk_usage_mb the periodic sweep last recorded —
	// see cluster-aware-disk-usage-fix: the sweep is stale by definition,
	// and the first sweep after a node restart reports "unknown" for
	// everything on it. ok=false means "not measured yet", never "zero
	// bytes" — settleNode treats it as "can't confirm this move is safe
	// yet", not as a green light.
	MeasureMB func(ctx context.Context, serverID string) (int64, bool, error)
	Move      func(ctx context.Context, serverID, fromNode, toNode string) error
	// Notify is the SAME operator alert channel internal/capwatch already
	// uses (Discord + email) — this loop does not add a second one.
	Notify func(subject, body string)
	Logf   func(format string, args ...any)
	// CPUsForRAM maps a candidate server's RAM to its guaranteed CPU quota,
	// for PickTarget's post-move risk check. Production callers pass
	// cpuTiers.CPUsForRAM bound to the deployment's fallback — the SAME
	// function ListNodes' own Demand computation uses per node, so a
	// target's post-move CPU risk is judged on the same basis its current
	// demand was computed on. (An earlier revision used a flat 1-core
	// stand-in here instead, which could disagree with the real tiers by
	// 2-4x — see plan.go's PickTarget doc on why the CPU axis alone can be
	// the one that makes a target unsafe.)
	CPUsForRAM func(ramMB int) float64
}

// Config is deployment policy for the loop. Enabled gates the only thing
// that actually touches the fleet (Deps.Move) — see the package doc comment
// for why Enabled=false is the intended day-1 state. Windows/Buffer/MinGain/
// Limits are passed straight through to demand.go/plan.go's Hot, AtRisk,
// Candidates and PickTarget; this package does not reinterpret them.
type Config struct {
	Enabled                         bool
	Interval                        time.Duration
	Windows                         Windows
	Buffer, MinGain                 float64
	Limits                          Limits
	MaxMovesPerTick, MaxMovesPerDay int
	// NoTargetAlertCooldown throttles alertNoTarget per region — the same
	// class of guard as capwatch's AlertCooldown/RefusalCooldown and
	// memWatch's Cooldown. Without it, "at-risk node with no qualifying
	// target" — the single most likely steady state in a small (2-3 node)
	// region, and exactly the condition this alert exists to report — fires
	// on every tick, forever (144/day at the default 10m interval).
	NoTargetAlertCooldown time.Duration
}

// Monitor is a single-goroutine, single-instance loop, the same shape as
// internal/capwatch.Monitor: Run drives Tick on cfg.Interval until ctx is
// cancelled.
type Monitor struct {
	d   Deps
	cfg Config
	now func() time.Time

	// dayKey/movesToday bound real automatic moves per calendar day (UTC) —
	// the same "once per UTC day" convention this codebase already uses for
	// the low-balance notification dedup. A process restart also resets the
	// counter; the guardrail exists to stop runaway churn within a single
	// live process, not to survive restarts to the minute.
	dayKey     string
	movesToday int

	// lastNoTargetAlert throttles alertNoTarget per region (map region ->
	// last-fired time) — see Config.NoTargetAlertCooldown's doc.
	lastNoTargetAlert map[string]time.Time
}

// NewMonitor builds a Monitor. now is injected rather than calling
// time.Now() directly so tests can pin (or advance) a fake clock — see
// fixedNow in monitor_test.go, or the mutable-clock closures the
// day-rollover/cooldown tests use.
func NewMonitor(d Deps, cfg Config, now func() time.Time) *Monitor {
	return &Monitor{d: d, cfg: cfg, now: now, lastNoTargetAlert: map[string]time.Time{}}
}

// riskOf reports how full n's tightest axis is: 1-normalizedHeadroom, i.e.
// the exact same measure AtRisk/PickTarget already judge nodes by, just
// expressed as "how much of the buffer is eaten" rather than "how much
// headroom is left" — the more intuitive framing for a human reading a
// dry-run log. It is an ESTIMATE derived from Demand, not a measurement (see
// demand.go's package doc) — callers must present it as such.
//
// All THREE axes count here, free pool included: this is the node-wide
// number printed next to "is at risk", and AtRisk says a node is at risk if
// any one axis breaches. Printing a comfortable paid figure for a node that
// is being shed because its free pool is full would misreport to the operator
// why the loop acted.
//
// A node with no free pool at all (UsableFreeCPUs == 0, the shape of every
// node where the free tier is off) is simply not measured on that axis — no
// pool is not the same as a full one — unless it is somehow holding free-plan
// demand it can never admit, which is a real, reportable problem.
//
// For a node with non-positive usable capacity on an axis that DOES apply,
// normalizedHeadroom returns -Inf (see its own doc comment for why), which
// makes riskOf return +Inf here, NOT a fraction in [0, 1] — a caller
// printing this value should not assume it is always a plain percentage.
func riskOf(n Node) float64 {
	risk := 1 - normalizedHeadroom(n.UsableRAMMB, n.DemandRAMMB, n.UsableCPUs, n.DemandCPUs)
	if n.UsableFreeCPUs <= 0 && n.DemandFreeCPUs <= 0 {
		return risk
	}
	if freeRisk := 1 - normalizedHeadroom(n.UsableRAMMB, n.DemandRAMMB, n.UsableFreeCPUs, n.DemandFreeCPUs); freeRisk > risk {
		return freeRisk
	}
	return risk
}

// nodeSlice flattens byID into a slice for PickTarget, sorted by ID for
// determinism — PickTarget itself only needs this for its own tie-break, but
// sorting here means byID (built by ranging over whatever Deps.ListNodes
// returned) never leaks Go's randomized map order into behavior.
func nodeSlice(byID map[string]Node) []Node {
	out := make([]Node, 0, len(byID))
	for _, n := range byID {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *Monitor) rollDay(now time.Time) {
	key := now.UTC().Format("2006-01-02")
	if key != m.dayKey {
		m.dayKey = key
		m.movesToday = 0
	}
}

// refusal pairs a rejected hot server with WHY: one of plan.go's seven
// contract reason strings (reasonRunning..reasonCooldown), or
// "blockers_unavailable" for a Blockers lookup failure (a distinct case —
// not a defined-ineligible verdict, just an inability to determine one).
// Candidates itself discards Eligible's reason (plan.go:122), so settleNode
// recomputes it purely for this log — the whole point of a week of dry-run
// logs is letting the founder tell "node full of DB-backed servers" apart
// from "everything's on cooldown", which is impossible without it.
type refusal struct {
	id     string
	reason string
}

// refusalSummary renders refusals as a reason-count aggregate followed by a
// per-server detail list, both sorted for determinism (refusals may have
// been built by ranging over hot servers fetched from a store query with no
// guaranteed order). Empty input renders as "".
func refusalSummary(refusals []refusal) string {
	if len(refusals) == 0 {
		return ""
	}
	counts := make(map[string]int, len(refusals))
	for _, r := range refusals {
		counts[r.reason]++
	}
	reasons := make([]string, 0, len(counts))
	for r := range counts {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	countParts := make([]string, 0, len(reasons))
	for _, r := range reasons {
		countParts = append(countParts, fmt.Sprintf("%d %s", counts[r], r))
	}

	sorted := append([]refusal(nil), refusals...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].id < sorted[j].id })
	idParts := make([]string, 0, len(sorted))
	for _, r := range sorted {
		idParts = append(idParts, fmt.Sprintf("%s:%s", r.id, r.reason))
	}

	return fmt.Sprintf(" (%s) refused: %s", strings.Join(countParts, ", "), strings.Join(idParts, ", "))
}

// Tick runs one evaluation pass: list nodes, find the ones AtRisk (per
// cfg.Buffer against each node's own current demand/usable ceilings from
// Deps.ListNodes), and — in a deterministic, ID-sorted order, since
// Deps.ListNodes may itself have been built by ranging over a map — try to
// shed EVERY one of them, every tick. Nothing here checks the move budget:
// MaxMovesPerTick/MaxMovesPerDay only gate the actual Deps.Move call inside
// settleNode, never whether a node gets evaluated (see the package doc
// comment for why that distinction matters).
func (m *Monitor) Tick(ctx context.Context) {
	nodeList, err := m.d.ListNodes(ctx)
	if err != nil {
		m.d.Logf("rebalance: list nodes: %v", err)
		return
	}

	byID := make(map[string]Node, len(nodeList))
	ids := make([]string, 0, len(nodeList))
	for _, n := range nodeList {
		byID[n.ID] = n
		ids = append(ids, n.ID)
	}
	sort.Strings(ids)

	now := m.now()
	m.rollDay(now)

	movesThisTick := 0
	for _, id := range ids {
		n := byID[id]
		if !AtRisk(n, m.cfg.Buffer) {
			continue
		}
		m.settleNode(ctx, id, byID, now, &movesThisTick)
	}
}

// settleNode tries to shed nodeID's risk by walking its cheapest eligible
// hot server(s), one candidate at a time, until candidates run out or the
// node stops being at risk (checked fresh before every candidate —
// "после каждого переезда пересчитать риск"), or a candidate finds no
// qualifying target (a region-wide fact, not a per-candidate one — trying
// the next, larger candidate on the same node would not fix it, so
// settleNode alerts once and stops for this node this tick).
//
// A candidate whose departure would NOT lower the node's estimated risk is
// skipped before it costs anything (see the gate below): Candidates ranks by
// transfer cost alone and knows nothing about which axis is binding, so on a
// node that is over its ceiling on one axis the cheapest candidates may well
// be the ones that draw on the other.
//
// Every candidate is fully evaluated (live size, target pick, risk numbers)
// regardless of Enabled or remaining move budget — only the decision of
// WHAT TO DO with that evaluation differs three ways:
//   - Enabled=false (dry-run): always log "would move", never call
//     Deps.Move. The simulated demand shift is still applied to byID so a
//     later candidate in THIS tick (this node or another) sees the
//     up-to-date picture — this is same-tick bookkeeping, unrelated to the
//     cross-tick/cross-day move budget below.
//   - Enabled=true but the tick's/day's real-move budget is already spent:
//     log "would move ... but the budget is spent" and stop — this decision
//     is real and did NOT happen, so byID is left untouched.
//   - Enabled=true with budget remaining: call Deps.Move, log the outcome,
//     and only THEN count it against the budget and apply the demand shift.
func (m *Monitor) settleNode(ctx context.Context, nodeID string, byID map[string]Node, now time.Time, movesThisTick *int) {
	servers, err := m.d.ListServers(ctx, nodeID)
	if err != nil {
		m.d.Logf("rebalance: list servers on %s: %v", nodeID, err)
		return
	}

	var hot []Server
	for _, s := range servers {
		if Hot(s, m.cfg.Windows, now) {
			hot = append(hot, s)
		}
	}

	// Blockers are hard safety facts (per-server database, network
	// membership, external port, mid-install), not soft signals like an
	// unmeasured disk size — a lookup failure here means we genuinely don't
	// know whether a move is safe, so the server is excluded outright
	// (fail-closed) rather than defaulted into Candidates' permissive
	// missing-key convention (which exists for callers/tests with nothing
	// to block, not for "we couldn't check").
	blockers := make(map[string]Blockers, len(hot))
	checked := make([]Server, 0, len(hot))
	var refusals []refusal
	for _, s := range hot {
		b, err := m.d.Blockers(ctx, s.ID)
		if err != nil {
			m.d.Logf("rebalance: blockers for %s: %v — treating as not movable this tick", s.ID, err)
			refusals = append(refusals, refusal{s.ID, "blockers_unavailable"})
			continue
		}
		blockers[s.ID] = b
		checked = append(checked, s)
	}

	candidates := Candidates(checked, blockers, m.cfg.Windows, m.cfg.Limits, now)

	isCandidate := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		isCandidate[c.ID] = true
	}
	for _, s := range checked {
		if isCandidate[s.ID] {
			continue
		}
		_, reason := Eligible(s, blockers[s.ID], m.cfg.Limits, now)
		refusals = append(refusals, refusal{s.ID, reason})
	}

	if len(candidates) == 0 {
		m.d.Logf("rebalance: %s is at risk (estimated risk %.2f) but has no eligible candidate to shed right now%s",
			nodeID, riskOf(byID[nodeID]), refusalSummary(refusals))
		return
	}

	for _, cand := range candidates {
		source := byID[nodeID]
		if !AtRisk(source, m.cfg.Buffer) {
			return // this node already shed enough risk earlier in this same tick
		}

		// What this move would do to the SOURCE, computed before anything
		// expensive: the demand shift goes through the SAME shiftDemand
		// PickTarget uses for its hypothetical target, so the axis a candidate
		// is judged against is the axis its demand is actually taken off the
		// source and put on the target — the two cannot drift.
		cpuDelta := m.d.CPUsForRAM(cand.RamMB)
		freePlan := isFreePlan(cand.Plan)
		preRisk := riskOf(source)
		afterSource := shiftDemand(source, -cand.RamMB, -cpuDelta, freePlan)
		postRisk := riskOf(afterSource)

		// Refuse a move that relieves no axis actually over its ceiling. Since
		// risk became per-axis (free pool separate from the paid ceiling), a
		// node can be over its ceiling on ONE axis while its cheapest eligible
		// candidates draw on another — most sharply when the free pool is full
		// precisely BECAUSE its free servers are awake, and an awake server is
		// never a candidate. Without this gate the loop hauls paying
		// customers' worlds across the network for an unchanged risk number,
		// tick after tick, until the candidates or the day's budget run out:
		// real disruption, zero effect on the binding constraint.
		//
		// The question is asked PER AXIS, deliberately not against preRisk/
		// postRisk. Those are the worst axis only, and gating on them lets one
		// unimprovable axis veto relief of every other — which silently pins
		// the very node this loop exists to rescue (see relievesBreachedAxis).
		// preRisk/postRisk stay on as the operator-facing summary in the log
		// lines below, which is all they were ever fit for.
		if !relievesBreachedAxis(source, afterSource, m.cfg.Buffer) {
			m.d.Logf("rebalance: moving %s off %s would not relieve any axis that is over its ceiling (%s) — skipping",
				cand.ID, nodeID, breachedAxes(source, m.cfg.Buffer))
			continue
		}

		measuredMB, ok, err := m.d.MeasureMB(ctx, cand.ID)
		switch {
		case err != nil:
			m.d.Logf("rebalance: measure %s: %v", cand.ID, err)
			continue
		case !ok:
			m.d.Logf("rebalance: %s size not measured yet (unknown-node sweep gap) — skipping this tick", cand.ID)
			continue
		case measuredMB > m.cfg.Limits.MaxMoveMB:
			m.d.Logf("rebalance: %s measured %d MB, over the %d MB move cap — skipping", cand.ID, measuredMB, m.cfg.Limits.MaxMoveMB)
			continue
		}

		targetID := PickTarget(cand, source, nodeSlice(byID), m.cfg.Buffer, m.cfg.MinGain, m.d.CPUsForRAM)
		if targetID == "" {
			m.alertNoTarget(source, cand, measuredMB, now)
			return // region-wide shortage: a different candidate on this node won't fix it
		}

		switch {
		case !m.cfg.Enabled:
			m.d.Logf("rebalance: would move %s %s -> %s (estimated risk %.2f -> %.2f, %d MB measured)",
				cand.ID, nodeID, targetID, preRisk, postRisk, measuredMB)
		case *movesThisTick >= m.cfg.MaxMovesPerTick || m.movesToday >= m.cfg.MaxMovesPerDay:
			m.d.Logf("rebalance: would move %s %s -> %s (estimated risk %.2f -> %.2f, %d MB measured) but the move budget for this tick/day is already spent",
				cand.ID, nodeID, targetID, preRisk, postRisk, measuredMB)
			return
		default:
			if err := m.d.Move(ctx, cand.ID, nodeID, targetID); err != nil {
				m.d.Logf("rebalance: move %s %s -> %s failed: %v", cand.ID, nodeID, targetID, err)
				continue
			}
			m.d.Logf("rebalance: moved %s %s -> %s (estimated risk %.2f -> %.2f, %d MB measured)",
				cand.ID, nodeID, targetID, preRisk, postRisk, measuredMB)
			*movesThisTick++
			m.movesToday++
		}

		// Recompute risk: reflect the (real or dry-run-simulated) decision in
		// both nodes' demand for the rest of this tick, so the next
		// candidate evaluated — on this node or another — sees the
		// up-to-date picture instead of stale numbers. The budget-exhausted
		// case above returns before reaching here on purpose: nothing
		// actually happened, so nothing should be simulated as having
		// happened either.
		byID[nodeID] = afterSource
		byID[targetID] = shiftDemand(byID[targetID], cand.RamMB, cpuDelta, freePlan)
	}
}

// alertNoTarget reports the one case that is a signal, not an error:
// PickTarget honestly answering "nowhere to move it right now". Throttled
// per region by Config.NoTargetAlertCooldown — see its doc comment — since
// "at-risk node, no qualifying target" is likely to recur every tick until
// an operator actually adds capacity. The op-facing message is explicit that
// demand is an estimate, not a live measurement, and that this reads as
// "the region likely needs another box" rather than a bug.
func (m *Monitor) alertNoTarget(source Node, cand Server, measuredMB int64, now time.Time) {
	if last, ok := m.lastNoTargetAlert[source.Region]; ok && now.Sub(last) < m.cfg.NoTargetAlertCooldown {
		m.d.Logf("rebalance: no target in %s for at-risk node %s (alert on cooldown, last fired %s ago)",
			source.Region, source.ID, now.Sub(last).Round(time.Minute))
		return
	}
	m.lastNoTargetAlert[source.Region] = now

	// The free pool is only reported for a node that has one (or is holding
	// free-plan demand): on a node with the free tier off, "0.0 of 0.0 cores"
	// is noise, and inventing an axis in an operator alert is exactly the
	// habit this project does not have.
	freeLine := ""
	if source.UsableFreeCPUs > 0 || source.DemandFreeCPUs > 0 {
		freeLine = fmt.Sprintf(
			"Its separate free-plan pool is estimated at %.1f of %.1f cores — a free-plan wake draws on that pool "+
				"alone, never on the paid ceiling above.\n",
			source.DemandFreeCPUs, source.UsableFreeCPUs)
	}
	candLine := ""
	if isFreePlan(cand.Plan) {
		candLine = " It is on the free plan, so it needs room in a target's free pool, not in its paid ceiling."
	}

	subject := fmt.Sprintf("[truetick] rebalance: no target in %s for at-risk node %s", source.Region, source.ID)
	body := fmt.Sprintf(
		"Node %s (region %s) is estimated at risk: demand %d MB / %.1f paid cpus against %d MB / %.1f usable paid cpus.\n"+
			"%s"+
			"The cheapest eligible candidate is %s (%d MB measured), but no active node in region %q currently "+
			"qualifies as a target (same region, would not itself become at-risk after the move, and clears the "+
			"%.0f%% minimum-gain floor).%s\n"+
			"Demand is an estimate derived from recent activity, not a live measurement — verify against the panel "+
			"before provisioning. This region likely needs another box.",
		source.ID, source.Region, source.DemandRAMMB, source.DemandCPUs, source.UsableRAMMB, source.UsableCPUs,
		freeLine, cand.ID, measuredMB, source.Region, m.cfg.MinGain*100, candLine,
	)
	m.d.Logf("rebalance: %s", subject)
	m.d.Notify(subject, body)
}

// Run drives Tick on cfg.Interval until ctx is cancelled — the same shape as
// internal/capwatch.Monitor.Run.
func (m *Monitor) Run(ctx context.Context) {
	t := time.NewTicker(m.cfg.Interval)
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
