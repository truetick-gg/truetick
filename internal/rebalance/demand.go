// Package rebalance models EXPECTED PEAK demand for a node so a rebalancer
// can act before capacity is actually exhausted, not just after. It is a pure
// data-in/data-out package: no store, no cluster, no registry, no
// time.Now() — every function takes the servers, the config windows, and
// "now" as explicit arguments so tests can pin exact boundaries and callers
// control what "now" and "config" mean.
//
// The core problem this exists to fix (incident 2026-07-28): a server failed
// to start because its node was busy with OTHER servers that had just woken
// up, while the region as a whole had free capacity. The node's CURRENT load
// is useless as an early-warning signal here, because a sleeping victim
// server contributes nothing to "current load" right up until the moment it
// tries (and fails) to wake. So instead of load, this package estimates
// DEMAND: the RAM/CPU a node is expected to need if every "hot" server on it
// wakes at once. "Hot" servers are ones that are already awake, recently
// woke up, were created recently and never got a first start (exactly the
// incident case), or whose owner was recently active in the panel (added by
// task 8) — all of these are servers that could plausibly ask for capacity
// soon.
//
// Demand is an ESTIMATE, not a fact — it is derived from behavioral signals
// (recency windows), not from an observed resource commitment. It must never
// be presented to end users as a measured number; it exists purely to feed
// an internal rebalancing decision.
package rebalance

import (
	"fmt"
	"strings"
	"time"
)

// Server is the minimal per-server view this package needs. It intentionally
// does not import internal/store, internal/cluster, or internal/registry —
// callers translate their own richer records into this shape.
type Server struct {
	ID     string
	NodeID string
	RamMB  int
	// State is the server's current lifecycle state, using the same lowercase
	// strings lifecycle.State.DBString() produces ("running", "starting",
	// "hibernated", "install_failed", "start_failed", ...). Only the
	// hibernated/install_failed/start_failed values are treated as
	// "not currently occupying capacity" — this mirrors the active-server
	// filter in registry.Cache.RunningAllocationForNode, which is the
	// authoritative definition of "active" used by real capacity accounting.
	State            string
	LastActiveAt     *time.Time
	CreatedAt        time.Time
	OwnerLastLoginAt *time.Time
	DiskUsageMB      *int64
	NodeMovedAt      *time.Time
	Plan             string
}

// planFree is the plan string a free-tier server carries. It is the ONE value
// admission branches on: internal/lifecycle/controller.go's admit() checks
// `b.Plan == "free"` (controller.go:649) to decide which of the two disjoint
// cpu budgets the wake is judged against, and internal/api's migrate gate
// does the same (admin_migrate.go:87). Every other plan (metered, flat) draws
// on the paid ceiling, so this is a two-way test, not an enum.
const planFree = "free"

// isFreePlan reports whether a server draws on the node's separate free-pool
// cpu budget instead of the paid one — the model's single copy of admit()'s
// plan test, so the two cannot drift apart one call site at a time.
func isFreePlan(plan string) bool { return plan == planFree }

// Windows configures the recency thresholds Hot uses. These are deployment
// config defaults, not constants of the model — callers decide their values
// (e.g. Active: 7 days, Owner: 3 days) and pass them in explicitly.
type Windows struct {
	// Active bounds how recently a server must have been active (woken, or
	// created without ever starting) to still count as hot.
	Active time.Duration
	// Owner bounds how recently the server's owner must have logged into the
	// panel for that alone to count the server as hot.
	Owner time.Duration
}

// IsAwake reports whether a server in this state currently occupies node
// capacity right now — up, or transitioning. Everything else is "asleep" for
// the purpose of this model. This must stay in lockstep with the active
// filter in registry.Cache.RunningAllocationForNode (State != Hibernated &&
// State != InstallFailed && State != StartFailed) — that filter is what real
// admission counts, so if this list drifts from it, the demand estimate will
// diverge from reality.
//
// Exported because servermove.Move needs the SAME taxonomy for its
// post-Inflight.Begin "is it still asleep" re-check (whole-branch review
// IMPORTANT 4): a second hand-written copy of these three state names in the
// move pipeline is exactly the drift this comment warns about.
func IsAwake(state string) bool { return isAwake(state) }

func isAwake(state string) bool {
	switch state {
	case "hibernated", "install_failed", "start_failed":
		return false
	default:
		return true
	}
}

// Hot reports whether s should be counted toward expected peak demand:
//   - it is currently awake (occupying capacity right now), or
//   - it was active within w.Active of now, or
//   - it was created within w.Active of now and has never had a first start
//     (LastActiveAt is nil) — the exact shape of the 2026-07-28 incident, or
//   - its owner logged into the panel within w.Owner of now.
//
// Window boundaries are inclusive: exactly at the edge counts as hot, so a
// server is never silently dropped by an off-by-one on the boundary tick.
func Hot(s Server, w Windows, now time.Time) bool {
	if isAwake(s.State) {
		return true
	}
	if s.LastActiveAt != nil && now.Sub(*s.LastActiveAt) <= w.Active {
		return true
	}
	// Never started: fall back to CreatedAt against the same Active window
	// (this is the exact shape of the 2026-07-28 incident).
	if s.LastActiveAt == nil && now.Sub(s.CreatedAt) <= w.Active {
		return true
	}
	// Owner recency is checked independently of the two branches above — an
	// owner who just logged in makes the server hot even if it was last
	// active (or created) long ago.
	return s.OwnerLastLoginAt != nil && now.Sub(*s.OwnerLastLoginAt) <= w.Owner
}

// Demand sums the RAM and CPU a node is EXPECTED to need if every hot server
// on it (per Hot, w, now) wakes at once. It does not filter by NodeID —
// callers scope servers to a single node before calling this, the same way
// they scope w/now/cpusForRAM to their own config.
//
// CPU comes back SPLIT across the two disjoint budgets real admission checks
// (internal/lifecycle/controller.go, admit(): a free-plan wake is checked
// against Cap.FreePoolCores alone, every other plan against
// Cores-HeadroomCores-FreePoolCores) — so a free-plan server's cores land in
// freeCPUs and everything else in paidCPUs. RAM is deliberately NOT split:
// admit() checks one shared Cap.RAMMB for every plan, and a model that
// partitioned memory would describe a gate that does not exist.
//
// cpusForRAM maps a server's RAM to its guaranteed CPU quota; production
// callers pass lifecycle.CPUTiers.CPUsForRAM, tests pass a stub — this
// package never computes that mapping itself so it stays decoupled from
// internal/lifecycle. It is the SAME function for both plans: only the axis
// the result is attributed to differs, never the cost itself.
//
// The returned numbers are an ESTIMATE of expected peak demand, not a
// measurement of current usage. Do not surface them to end users.
func Demand(servers []Server, w Windows, now time.Time, cpusForRAM func(ramMB int) float64) (ramMB int, paidCPUs, freeCPUs float64) {
	for _, s := range servers {
		if !Hot(s, w, now) {
			continue
		}
		ramMB += s.RamMB
		if isFreePlan(s.Plan) {
			freeCPUs += cpusForRAM(s.RamMB)
			continue
		}
		paidCPUs += cpusForRAM(s.RamMB)
	}
	return ramMB, paidCPUs, freeCPUs
}

// AtRisk reports whether a node's estimated demand exceeds a buffered ceiling
// on ANY of its three axes alone: the shared RAM pool, the paid CPU budget,
// or the separate free-pool CPU budget. Those are the three ceilings real
// admission checks (internal/lifecycle/controller.go, admit()), and n's
// Usable* fields are expected to have been filled with the SAME formulas —
// this function does not recompute them, it only applies buffer and compares.
//
// buffer is a fraction (0.15 = 15%) shaved off each usable ceiling to leave
// slack for the estimate being wrong; it is a config default, not a constant
// of the model.
//
// It takes the whole Node rather than loose numbers on purpose: the defect
// this replaced (2026-07-30) was a call site that silently judged a node on
// the paid axis alone, which no signature taking one anonymous "usableCPUs"
// could have prevented.
func AtRisk(n Node, buffer float64) bool {
	return atRiskFor(n, false, buffer) || overCeiling(n.DemandFreeCPUs, n.UsableFreeCPUs, buffer)
}

// atRiskFor is AtRisk narrowed to the ceilings a server of ONE plan is
// actually admitted against: the shared RAM pool plus the single cpu axis its
// plan draws on. That is what PickTarget needs — a free candidate is refused
// by a full free pool no matter how empty the paid ceiling is, and a paid
// candidate is not refused by a full free pool it can never draw on, because
// neither is how admit() decides.
//
// The node-wide AtRisk above is the OR of both plans' verdicts: for the
// "should this node shed something" question, a breach anywhere is a breach.
func atRiskFor(n Node, freePlan bool, buffer float64) bool {
	if overCeiling(float64(n.DemandRAMMB), float64(n.UsableRAMMB), buffer) {
		return true
	}
	if freePlan {
		return overCeiling(n.DemandFreeCPUs, n.UsableFreeCPUs, buffer)
	}
	return overCeiling(n.DemandCPUs, n.UsableCPUs, buffer)
}

// relievesBreachedAxis reports whether going from before to after strictly
// lowers demand on at least one axis that is ALREADY over its buffered
// ceiling. It is the "is this move worth making" question, and it has to be
// asked per-axis rather than against any single summary number.
//
// The tempting shortcut — "did the node's overall risk go down", risk being
// the worst of the three axes — is wrong in a way that silently disables the
// entire loop. If the worst axis cannot be improved by any available move (a
// free pool filled by AWAKE servers, which are never candidates; or free-plan
// demand on a node with no pool at all, whose headroom is -Inf and whose risk
// is therefore +Inf both before and after), then no candidate improves the
// maximum and every one of them is refused — including the candidate that
// would relieve a RAM axis genuinely over its ceiling. A node at 94% RAM
// demand would shed nothing at all, which is exactly the incident this
// package was written to prevent.
//
// Axes that are NOT over their ceiling are ignored on purpose: shuffling
// servers to improve an axis that has room to spare is churn, not relief.
// NaN demand (a node whose capacity bookkeeping is broken) fails every strict
// comparison here, so the move is refused — the safe direction.
func relievesBreachedAxis(before, after Node, buffer float64) bool {
	if overCeiling(float64(before.DemandRAMMB), float64(before.UsableRAMMB), buffer) &&
		after.DemandRAMMB < before.DemandRAMMB {
		return true
	}
	if overCeiling(before.DemandCPUs, before.UsableCPUs, buffer) &&
		after.DemandCPUs < before.DemandCPUs {
		return true
	}
	return overCeiling(before.DemandFreeCPUs, before.UsableFreeCPUs, buffer) &&
		after.DemandFreeCPUs < before.DemandFreeCPUs
}

// breachedAxes names the axes that are over their buffered ceiling, with the
// numbers behind the verdict, for the operator log. Empty when nothing is
// breached. Every figure is the model's own demand estimate against the
// node's own reported ceiling — nothing derived, nothing invented.
func breachedAxes(n Node, buffer float64) string {
	var parts []string
	if overCeiling(float64(n.DemandRAMMB), float64(n.UsableRAMMB), buffer) {
		parts = append(parts, fmt.Sprintf("ram %d/%d MB", n.DemandRAMMB, n.UsableRAMMB))
	}
	if overCeiling(n.DemandCPUs, n.UsableCPUs, buffer) {
		parts = append(parts, fmt.Sprintf("paid cpu %.1f/%.1f cores", n.DemandCPUs, n.UsableCPUs))
	}
	if overCeiling(n.DemandFreeCPUs, n.UsableFreeCPUs, buffer) {
		parts = append(parts, fmt.Sprintf("free pool %.1f/%.1f cores", n.DemandFreeCPUs, n.UsableFreeCPUs))
	}
	return strings.Join(parts, ", ")
}

// overCeiling is the single comparison every risk check is built from:
// demand above the buffered ceiling. Strictly greater, matching admit()'s own
// `used+new > ceiling` — exactly at the ceiling is admitted, not refused.
func overCeiling(demand, usable, buffer float64) bool {
	return demand > usable*(1-buffer)
}
