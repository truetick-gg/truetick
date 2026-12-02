package rebalance

import (
	"math"
	"sort"
	"time"
)

// Limits bounds what the rebalancer is allowed to move automatically.
// Values are deployment config, not constants of the model — callers decide
// them (production default: MaxMoveMB ~ 20 GB, ServerCooldown ~ 7 days).
type Limits struct {
	// MaxMoveMB caps the disk volume a single automatic move may drag. A
	// server above this cap is not "too risky to ever move" — an operator
	// can still migrate it by hand — it is just too large for the
	// rebalancer to drag on its own while the node is under pressure.
	MaxMoveMB int64
	// ServerCooldown is the minimum time since a server's last node move
	// before it is eligible to be moved again, to stop ping-pong between
	// two nodes that are both near their ceiling.
	ServerCooldown time.Duration
}

// Blockers carries the facts a caller already looked up from its own store
// (per-server database, network membership, external port mapping, in-flight
// install) that make a move physically break something, as opposed to being
// merely risky. This package never queries any of these itself — it stays
// free of internal/store, internal/cluster, internal/registry — the caller
// (task 12's rebalance loop) is responsible for populating Blockers per
// server ID before calling Eligible/Candidates.
type Blockers struct {
	// HasDatabase: a per-server MariaDB database is created on the owning
	// node and does not follow the server on migration.
	HasDatabase bool
	// InNetwork: the server is a member of a Velocity server network and is
	// bound to a node-local proxy port (ADR-0050) — moving it breaks the
	// network's routing.
	InNetwork bool
	// HasExternalPort: the server has an external backend port a client has
	// hard-coded on their own infrastructure (ADR-0052) — moving it changes
	// the address the client is pointed at.
	HasExternalPort bool
	// Installing: the server is mid-install and has an unfinished, partially
	// written state on disk — there is nothing consistent yet to copy.
	Installing bool
}

// Reason strings returned by Eligible. These are a logging/alerting
// contract (dry-run logs and alerts key off the exact literal), so treat
// them as an enum: do not rename or translate any existing value.
//
// The four EXPORTED ones are exactly what Blockers.Reason can return — the
// "a move physically breaks this" list, which callers outside the rebalance
// loop (the API's admin MigrateServer handle and StartServer's reactive
// rescue) must enforce too. The three unexported ones are loop policy
// (awake / too big to drag / moved too recently), meaningless to those
// callers.
const (
	// ReasonDatabase..ReasonInstalling: see Blockers' field docs.
	ReasonDatabase     = "database"
	ReasonNetwork      = "network"
	ReasonExternalPort = "external_port"
	ReasonInstalling   = "installing"

	reasonRunning  = "running"
	reasonTooLarge = "too_large"
	reasonCooldown = "cooldown"
)

// Reason returns the first hard-exclusion reason set on b, or "" if a move
// breaks nothing physical for this server.
//
// This is THE single list of what a node move breaks. Eligible consults it,
// and so must every caller that moves a server outside the rebalance loop:
// the whole-branch review of feat/node-rebalance found the reactive rescue in
// StartServer gating on capacity alone, so a customer's own Start click could
// relocate a Velocity network member or an external-backend-port server and
// silently break an invariant the API refuses to let that customer break.
// Three independent copies of this list is how the fourth gets forgotten —
// add a blocker HERE (and to the derivation in api.MoveBlockers) and every
// caller enforces it at once.
func (b Blockers) Reason() string {
	if b.HasDatabase {
		return ReasonDatabase
	}
	if b.InNetwork {
		return ReasonNetwork
	}
	if b.HasExternalPort {
		return ReasonExternalPort
	}
	if b.Installing {
		return ReasonInstalling
	}
	return ""
}

// Eligible reports whether s can be auto-moved to another node right now,
// and if not, why. It only answers "is this move physically/operationally
// safe" — whether the move is actually WORTH doing (is the server hot,
// i.e. does moving it away reduce demand risk on its current node) is
// Candidates' job, not this function's.
func Eligible(s Server, b Blockers, lim Limits, now time.Time) (ok bool, reason string) {
	// A server that is currently awake (running, starting, ...) is not at
	// rest: there is no safe moment to relocate its container without an
	// interruption a sleeping-server migration is not designed to cover.
	if isAwake(s.State) {
		return false, reasonRunning
	}
	if reason := b.Reason(); reason != "" {
		return false, reason
	}
	// Only a MEASURED size over the cap blocks the move. An unmeasured size
	// (DiskUsageMB == nil, e.g. a node's first sweep after restart, see
	// cluster-aware-disk-usage-fix) is not proof the server is small, but it
	// is also not proof it is too large — refusing every unmeasured server
	// here would make the rebalancer starve for candidates whenever the
	// disk-usage sweep lags. Candidates' ordering handles the "unknown" case
	// on the other side: it must never treat an unmeasured server as free.
	if s.DiskUsageMB != nil && *s.DiskUsageMB > lim.MaxMoveMB {
		return false, reasonTooLarge
	}
	if s.NodeMovedAt != nil && now.Sub(*s.NodeMovedAt) < lim.ServerCooldown {
		return false, reasonCooldown
	}
	return true, ""
}

// Candidates returns the subset of servers that are both hot (per Hot, w,
// now — moving a cold server wastes transfer bandwidth without shedding any
// demand) and Eligible (per blockers[s.ID], lim, now), ordered so the
// cheapest moves by disk volume come first: for equal RAM, cheaper wins;
// more generally each candidate is ranked by disk MB spent per MB of RAM
// demand removed from the source node (lower is better) — this approximates
// "maximum risk shed per byte transferred" without needing this package to
// recompute CPU demand (Candidates, unlike Demand, has no cpusForRAM hook).
//
// blockers is keyed by Server.ID; a server missing from the map is treated
// as having no blockers (zero value) — same convention as a nil map, which
// is accepted precisely for callers/tests with nothing to block.
//
// Candidates does not filter by NodeID, exactly like Demand: callers scope
// servers to a single (presumably at-risk) node before calling this.
func Candidates(servers []Server, blockers map[string]Blockers, w Windows, lim Limits, now time.Time) []Server {
	out := make([]Server, 0, len(servers))
	for _, s := range servers {
		if !Hot(s, w, now) {
			continue
		}
		if ok, _ := Eligible(s, blockers[s.ID], lim, now); !ok {
			continue
		}
		out = append(out, s)
	}

	sort.SliceStable(out, func(i, j int) bool {
		return moveCost(out[i]) < moveCost(out[j])
	})
	return out
}

// Node is the minimal per-node view PickTarget needs to decide whether a
// server can move there. Like Server, it intentionally excludes
// internal/store, internal/cluster, internal/registry types — callers
// translate their own richer node records into this shape.
type Node struct {
	ID     string
	Region string
	// State mirrors the node's lifecycle: "active" nodes can receive
	// servers; "cordoned"/"draining"/"terminated" nodes never can.
	State string
	// UsableRAMMB is the ONE shared memory ceiling admit() checks for every
	// plan (Cap.RAMMB) — memory is not partitioned by plan, so neither is this.
	UsableRAMMB int
	// UsableCPUs is the PAID cpu ceiling only
	// (Cores-HeadroomCores-FreePoolCores, controller.go's admit()), and
	// UsableFreeCPUs is the wholly separate free-plan pool (Cap.FreePoolCores)
	// carved out of it. The two budgets are disjoint: a free-plan server can
	// never be admitted out of the paid ceiling, however empty it is, and vice
	// versa — so a model with one cpu axis describes a gate that does not
	// exist and can hand a free server to a node whose pool is already full.
	UsableCPUs     float64
	UsableFreeCPUs float64
	// DemandRAMMB/DemandCPUs/DemandFreeCPUs are this node's CURRENT estimated
	// peak demand (see Demand) — i.e. NOT including the server PickTarget is
	// considering moving onto it — split across the same three axes as the
	// Usable* ceilings above. PickTarget adds the candidate server's own
	// demand on top of these (RAM plus the ONE cpu axis its plan is admitted
	// against) before judging risk/gain, since that is what the node's demand
	// would become right after the move.
	DemandRAMMB    int
	DemandCPUs     float64
	DemandFreeCPUs float64
}

// nodeActive is the only State value that may receive a server. Cordoned
// nodes are being emptied deliberately, draining nodes are on their way out,
// and terminated nodes no longer exist — none of them are valid landing
// spots for an automatic move.
const nodeActive = "active"

// PickTarget picks the node to move s to, or "" if no node qualifies. "" is
// a valid, honest answer ("nowhere to move it right now" — e.g. every node
// in the region is already full or on cooldown), not an error; the caller
// (task 12's rebalance loop) is expected to alert on it, not treat it as a
// bug in this function.
//
// A node qualifies only if ALL of:
//  1. Same region as source. Cross-region moves change the player's ping
//     and silently defeat the region they picked at creation — that is not
//     an optimization, it degrades the product.
//  2. State == "active" (see nodeActive).
//  3. It would NOT be at risk (per buffer) ON THE AXES S ITSELF IS ADMITTED
//     AGAINST, after hypothetically receiving s — i.e. the target must not
//     become tomorrow's source. Demand is judged post-move, not pre-move, on
//     purpose: a node that looks fine today but would tip over the moment it
//     takes this server is not a safe target.
//  4. Its post-move normalized headroom exceeds the source's OWN post-move
//     headroom (source demand minus s) by at least minGain. This is the
//     hysteresis: a move that only trades a few percentage points of spare
//     capacity for the cost of a network transfer is not worth it, and
//     without this floor a rebalancer would happily shuffle a server back
//     and forth between two nodes hovering near the same threshold.
//
// "The axes s is admitted against" is the whole point of the plan branch
// here (fix 2026-07-30): a node has TWO disjoint cpu budgets, and admit()
// judges a free-plan wake against Cap.FreePoolCores alone
// (internal/lifecycle/controller.go:651) and everything else against
// Cores-HeadroomCores-FreePoolCores (:655), while RAM is one shared pool for
// both (:646). So s's demand is added to the ONE cpu axis its plan will draw
// on, and both the risk check (3) and the headroom comparison (4) look at
// that axis plus RAM. Judging a free candidate on the paid ceiling — which
// is what this function did before — could send it to a node with a generous
// paid budget and an exhausted free pool, where its very next wake is
// refused with ErrFreePoolBusy: a customer's server made worse off by a move
// we made to improve it. The converse matters just as much: a full free pool
// must NOT refuse a paid candidate that can never draw on it.
//
// Among the nodes that qualify, PickTarget picks the one with the highest
// post-move normalized headroom (usable-demand)/usable, taking the worse
// (smaller) of the RAM and the plan's own CPU axis per node — the bottleneck
// resource is what determines how much room a node actually has left. Ties
// (equal headroom) are broken by the lexicographically smallest node ID:
// nodes is a slice here, but callers (task 12) may well have built it by
// ranging over a map, whose iteration order Go deliberately randomizes, so ID
// ordering is the only tie-break that is reproducible run to run regardless
// of how the caller assembled the slice.
func PickTarget(s Server, source Node, nodes []Node, buffer, minGain float64, cpusForRAM func(ramMB int) float64) string {
	freePlan := isFreePlan(s.Plan)
	ramDelta := s.RamMB
	cpuDelta := cpusForRAM(s.RamMB)

	sourceHeadroom := planHeadroom(shiftDemand(source, -ramDelta, -cpuDelta, freePlan), freePlan)

	var bestID string
	var bestHeadroom float64
	for _, n := range nodes {
		if n.ID == source.ID || n.Region != source.Region || n.State != nodeActive {
			continue
		}

		after := shiftDemand(n, ramDelta, cpuDelta, freePlan)
		if atRiskFor(after, freePlan, buffer) {
			continue
		}

		headroom := planHeadroom(after, freePlan)
		if headroom-sourceHeadroom < minGain {
			continue
		}

		if bestID == "" || headroom > bestHeadroom || (headroom == bestHeadroom && n.ID < bestID) {
			bestID, bestHeadroom = n.ID, headroom
		}
	}
	return bestID
}

// shiftDemand returns n with a candidate's demand added (or, with negative
// deltas, removed): the shared RAM pool always, and the ONE cpu axis the
// candidate's plan is admitted against. It is the single place that decides
// which cpu axis a server belongs to, so PickTarget's hypothetical target and
// the loop's own same-tick bookkeeping (monitor.go's settleNode) cannot
// attribute the same move to two different budgets.
func shiftDemand(n Node, ramDelta int, cpuDelta float64, freePlan bool) Node {
	n.DemandRAMMB += ramDelta
	if freePlan {
		n.DemandFreeCPUs += cpuDelta
		return n
	}
	n.DemandCPUs += cpuDelta
	return n
}

// planHeadroom is normalizedHeadroom scoped to the axes a server of this plan
// is admitted against: the shared RAM pool and the plan's own cpu budget. A
// free-plan candidate looking at a node with no free pool at all
// (UsableFreeCPUs == 0) therefore gets -Inf — correctly the worst possible
// target, since that node can never admit it.
func planHeadroom(n Node, freePlan bool) float64 {
	if freePlan {
		return normalizedHeadroom(n.UsableRAMMB, n.DemandRAMMB, n.UsableFreeCPUs, n.DemandFreeCPUs)
	}
	return normalizedHeadroom(n.UsableRAMMB, n.DemandRAMMB, n.UsableCPUs, n.DemandCPUs)
}

// normalizedHeadroom is the "запас" from §5.2: (usable-demand)/usable, taken
// as the worse of the RAM and CPU axes, since a node is only as free as its
// tightest resource. The CPU axis passed in is whichever budget the caller is
// judging (paid or free pool) — see planHeadroom.
//
// Guarded against usableRAM/usableCPUs <= 0: a node with no usable capacity
// on an axis cannot safely host anything, and dividing by zero there would
// produce NaN (when the numerator is also 0, e.g. a node whose capacity
// fields never finished syncing) or ±Inf. NaN is the dangerous one — it
// compares false against everything, INCLUDING ITSELF, so if it is ever
// recorded as PickTarget's "best headroom so far" no later, real, freer
// candidate can ever be recognized as better and replace it; the broken
// node would then win regardless of how it compares to real candidates.
// moveCost, a few lines below, already treats its own degenerate input
// (RamMB<=0) the same way — as the worst case, not as a value to divide by.
func normalizedHeadroom(usableRAM, demandRAM int, usableCPUs, demandCPUs float64) float64 {
	if usableRAM <= 0 || usableCPUs <= 0 {
		return math.Inf(-1)
	}
	ramHeadroom := (float64(usableRAM) - float64(demandRAM)) / float64(usableRAM)
	cpuHeadroom := (usableCPUs - demandCPUs) / usableCPUs
	if cpuHeadroom < ramHeadroom {
		return cpuHeadroom
	}
	return ramHeadroom
}

// moveCost is the ranking key for Candidates: disk MB per MB of RAM demand
// shed by moving the server away, lower is cheaper/better. An unmeasured
// disk size (nil) must never look "free" — treating it as 0 would make an
// unmeasured server jump to the front of the queue ahead of servers we know
// are actually small, which is backwards: we simply don't know its cost, so
// it is scored as the worst case (larger than any realistic measured size)
// and sorts to the back instead.
func moveCost(s Server) float64 {
	var diskMB int64 = math.MaxInt64
	if s.DiskUsageMB != nil {
		diskMB = *s.DiskUsageMB
	}
	if s.RamMB <= 0 {
		return math.MaxFloat64
	}
	return float64(diskMB) / float64(s.RamMB)
}
