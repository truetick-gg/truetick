package rebalance

import (
	"testing"
	"time"
)

func now() time.Time { return time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC) }
func lims() Limits   { return Limits{MaxMoveMB: 20480, ServerCooldown: 7 * 24 * time.Hour} }

// sleeping — a hibernated server woken yesterday: hot, with no blockers.
func sleeping() Server {
	yday := now().Add(-24 * time.Hour)
	return Server{ID: "s1", State: "hibernated", RamMB: 2048, LastActiveAt: &yday, CreatedAt: yday.Add(-30 * 24 * time.Hour)}
}

func hotSleeping(id string, ramMB int, diskMB *int64) Server {
	s := sleeping()
	s.ID, s.RamMB, s.DiskUsageMB = id, ramMB, diskMB
	return s
}

func ids(ss []Server) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, s.ID)
	}
	return out
}

func TestEligibleRefusesRunningServer(t *testing.T) {
	ok, reason := Eligible(Server{State: "running"}, Blockers{}, lims(), now())
	if ok || reason != "running" {
		t.Fatalf("a running server must never be auto-moved, got ok=%v reason=%q", ok, reason)
	}
}

func TestEligibleRefusesServerWithDatabase(t *testing.T) {
	// per-server MariaDB is created on the owning node and does not migrate with it.
	if ok, reason := Eligible(sleeping(), Blockers{HasDatabase: true}, lims(), now()); ok || reason != "database" {
		t.Fatalf("got ok=%v reason=%q", ok, reason)
	}
}

func TestEligibleRefusesNetworkMember(t *testing.T) {
	// a Velocity network member is bound to a node-local proxy port (ADR-0050).
	if ok, reason := Eligible(sleeping(), Blockers{InNetwork: true}, lims(), now()); ok || reason != "network" {
		t.Fatalf("got ok=%v reason=%q", ok, reason)
	}
}

func TestEligibleRefusesExternalBackendPort(t *testing.T) {
	// the client has hard-coded this port on their end (ADR-0052) — moving it would change the address.
	if ok, reason := Eligible(sleeping(), Blockers{HasExternalPort: true}, lims(), now()); ok || reason != "external_port" {
		t.Fatalf("got ok=%v reason=%q", ok, reason)
	}
}

func TestEligibleRefusesTooLarge(t *testing.T) {
	big := sleeping()
	huge := int64(25143) // elmsmp's real size on 2026-07-26
	big.DiskUsageMB = &huge
	if ok, reason := Eligible(big, Blockers{}, lims(), now()); ok || reason != "too_large" {
		t.Fatalf("25 GB must not be dragged automatically, got ok=%v reason=%q", ok, reason)
	}
}

// Installing isn't in the brief's Step-1 list, but the context enumerates it
// as one of the six real exclusions (unfinished disk state mid-install), and
// Blockers.Installing exists precisely for it — so it gets the same
// single-exception-per-test treatment as its siblings.
func TestEligibleRefusesInstalling(t *testing.T) {
	if ok, reason := Eligible(sleeping(), Blockers{Installing: true}, lims(), now()); ok || reason != "installing" {
		t.Fatalf("got ok=%v reason=%q", ok, reason)
	}
}

func TestEligibleRefusesWithinCooldown(t *testing.T) {
	s := sleeping()
	moved := now().Add(-24 * time.Hour)
	s.NodeMovedAt = &moved
	if ok, reason := Eligible(s, Blockers{}, lims(), now()); ok || reason != "cooldown" {
		t.Fatalf("moved 1d ago is inside the 7d cooldown, got ok=%v reason=%q", ok, reason)
	}
}

// Moving a cold server is pointless: it is not part of demand, so moving it sheds no risk.
func TestCandidatesSkipColdServers(t *testing.T) {
	old := now().Add(-40 * 24 * time.Hour)
	cold := Server{ID: "cold", State: "hibernated", LastActiveAt: &old, CreatedAt: old, RamMB: 2048}
	got := Candidates([]Server{cold}, nil, wins(), lims(), now())
	if len(got) != 0 {
		t.Fatalf("cold server must not be a candidate, got %v", got)
	}
}

// Cheap-by-volume moves go first: maximum risk shed per byte transferred.
func TestCandidatesOrderCheapFirst(t *testing.T) {
	small, large := int64(200), int64(9000)
	a := hotSleeping("big", 4096, &large)
	b := hotSleeping("small", 4096, &small)
	got := Candidates([]Server{a, b}, nil, wins(), lims(), now())
	if len(got) != 2 || got[0].ID != "small" {
		t.Fatalf("cheap-first order expected, got %v", ids(got))
	}
}

// An unmeasured size must never look "free": it has to sort AFTER any
// measured size, not jump the queue as if it cost 0 MB to move.
func TestCandidatesUnmeasuredSizeSortsAfterMeasured(t *testing.T) {
	measured := int64(5000)
	known := hotSleeping("known", 4096, &measured)
	unknown := hotSleeping("unknown", 4096, nil)
	got := Candidates([]Server{unknown, known}, nil, wins(), lims(), now())
	if len(got) != 2 || got[0].ID != "known" || got[1].ID != "unknown" {
		t.Fatalf("unmeasured size must sort after a measured one, got %v", ids(got))
	}
}

// Raw disk MB alone would rank "wasteful" first (500 < 1000), but it has far
// less RAM to shed for that disk spend than "efficient" does — the ranking
// is disk-MB-per-MB-of-RAM-shed, not disk MB alone, so "efficient" must win.
func TestCandidatesOrderNormalizesByRAM(t *testing.T) {
	small, big := int64(500), int64(1000)
	wasteful := hotSleeping("wasteful", 1024, &small) // cost = 500/1024  ≈ 0.488
	efficient := hotSleeping("efficient", 8192, &big) // cost = 1000/8192 ≈ 0.122
	got := Candidates([]Server{wasteful, efficient}, nil, wins(), lims(), now())
	if len(got) != 2 || got[0].ID != "efficient" {
		t.Fatalf("RAM-normalized cost must rank 'efficient' first despite its larger raw disk size, got %v", ids(got))
	}
}

func node(id, region string, usableRAM int, usableCPUs float64, demandRAM int, demandCPUs float64) Node {
	return Node{ID: id, Region: region, State: "active", UsableRAMMB: usableRAM, UsableCPUs: usableCPUs,
		DemandRAMMB: demandRAM, DemandCPUs: demandCPUs}
}

func hot2GB() Server { s := sleeping(); s.RamMB = 2048; return s }

// withFreePool sets the node's separate free-plan cpu budget
// (Cap.FreePoolCores) and the demand already estimated against that axis.
// node() leaves both at zero — the shape of a node with the free tier off.
func withFreePool(n Node, usableFreeCPUs, demandFreeCPUs float64) Node {
	n.UsableFreeCPUs, n.DemandFreeCPUs = usableFreeCPUs, demandFreeCPUs
	return n
}

// freeCand/paidCand — the same hot 2 GB sleeper, on the two plans that are
// admitted against the two disjoint cpu budgets (controller.go:649-656).
func freeCand() Server { s := hot2GB(); s.Plan = "free"; return s }
func paidCand() Server { s := hot2GB(); s.Plan = "metered"; return s }

// flatCPU is the simplest tier function for tests: 1 core for any RAM size.
// In production, lifecycle.CPUTiers.CPUsForRAM is passed here instead.
func flatCPU(int) float64 { return 1 }

func TestPickTargetSameRegionOnly(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 15000, 7)
	eu := node("eu-2", "eu", 65536, 16, 1024, 1)
	if got := PickTarget(hot2GB(), src, []Node{src, eu}, 0.15, 0.05, flatCPU); got != "" {
		t.Fatalf("cross-region target must never be picked, got %q", got)
	}
}

func TestPickTargetSkipsCordoned(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 15000, 7)
	cord := node("na-2", "na", 65536, 16, 0, 0)
	cord.State = "cordoned"
	if got := PickTarget(hot2GB(), src, []Node{src, cord}, 0.15, 0.05, flatCPU); got != "" {
		t.Fatalf("cordoned node must not receive servers, got %q", got)
	}
}

// A target that would itself become a source right after receiving the
// server does not qualify.
func TestPickTargetRefusesNodeThatWouldBecomeAtRisk(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 15000, 7)
	tight := node("na-2", "na", 16384, 8, 13000, 6.5)
	if got := PickTarget(hot2GB(), src, []Node{src, tight}, 0.15, 0.05, flatCPU); got != "" {
		t.Fatalf("target must stay under the risk threshold AFTER the move, got %q", got)
	}
}

// Hysteresis: a move made for a mere percentage point of spare capacity
// doesn't pay for the transfer and would rock the server back and forth.
func TestPickTargetRequiresMinGain(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 14000, 7)
	near := node("na-2", "na", 16384, 8, 13600, 6.8)
	if got := PickTarget(hot2GB(), src, []Node{src, near}, 0.15, 0.05, flatCPU); got != "" {
		t.Fatalf("gain below minGain must not trigger a move, got %q", got)
	}
}

func TestPickTargetPicksFreestQualifyingNode(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 15000, 7)
	ok1 := node("na-2", "na", 32768, 16, 8000, 3)
	ok2 := node("na-3", "na", 32768, 16, 2000, 1)
	if got := PickTarget(hot2GB(), src, []Node{src, ok1, ok2}, 0.15, 0.05, flatCPU); got != "na-3" {
		t.Fatalf("want the freest qualifying node na-3, got %q", got)
	}
}

// Review finding (task 11): TestPickTargetRequiresMinGain's own numbers also
// trip the post-move AtRisk check (near's post-move RAM, 15648, already
// exceeds its buffered ceiling, 13926.4) — so that test passes even with the
// minGain comparison deleted entirely, and doesn't prove hysteresis exists.
// This fixture is built so "near2" clears AtRisk comfortably (post-move RAM
// 10048 and CPU 5 are nowhere near their ceilings) and is rejected on gain
// alone: post-move headroom (0.375) is actually WORSE than the source's own
// post-move headroom (0.5), which is < minGain (0.05) on its own merits.
//
// Verified as a real kill, not a vacuous assertion: commenting out the
// `if headroom-sourceHeadroom < minGain { continue }` line in plan.go makes
// this test fail (PickTarget returns "na-2" instead of "") while the other
// four TestPickTarget* tests stay green — see task-11-report.md for the
// RED/GREEN transcript.
func TestPickTargetRequiresMinGainWhenTargetIsNotAtRisk(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 10000, 5)
	near2 := node("na-2", "na", 16384, 8, 8000, 4)
	if got := PickTarget(hot2GB(), src, []Node{src, near2}, 0.15, 0.05, flatCPU); got != "" {
		t.Fatalf("gain below minGain must reject a target even when it is NOT at risk, got %q", got)
	}
}

// Review finding (task 11): normalizedHeadroom divided by usableRAM/
// usableCPUs with no guard against zero, unlike moveCost's identical
// treatment of RamMB<=0 a few lines below it. A node whose capacity fields
// never got synced (UsableRAMMB == 0, State == "active") produces a 0/0
// division on the RAM axis, which is NaN, not a large-but-finite number.
// NaN compares false against everything, INCLUDING ITSELF: once
// bestHeadroom == NaN is recorded (first node in the slice, so bestID==""
// unconditionally accepts it), the loop's own replacement check
// (`headroom > bestHeadroom || headroom == bestHeadroom`) can never be true
// again for any later, real, freer candidate — the broken node wins forever
// regardless of iteration order. DemandRAMMB is deliberately negative here
// (-2048) purely to land the post-move RAM demand at exactly 0 too, which is
// what is needed to hit the 0/0 form deterministically; it is not a value
// Demand() can ever produce, only a stand-in for "this node's capacity
// bookkeeping is broken."
func TestPickTargetIgnoresNodeWithZeroUsableCapacity(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 15000, 7)
	broken := node("na-9", "na", 0, 100, -2048, 0)
	good := node("na-3", "na", 32768, 16, 2000, 1)
	if got := PickTarget(hot2GB(), src, []Node{src, broken, good}, 0.15, 0.05, flatCPU); got != "na-3" {
		t.Fatalf("a zero-usable-capacity node must never win or permanently block a real candidate, want na-3, got %q", got)
	}
}

// Review finding (task 11): none of the brief's fixtures make CPU the
// binding (smaller) axis for the winning candidate — "a" has far more raw
// RAM headroom than "b" (0.69 vs 0.33), so a RAM-only implementation would
// pick "a". But "a"'s CPU headroom (0.25) is worse than its RAM headroom, so
// once the worse-of-both-axes rule is applied correctly, "b" (0.33, RAM-
// bound) beats "a" (0.25, CPU-bound) — the two implementations disagree, so
// this fixture actually exercises the CPU axis rather than being satisfied
// by looking at RAM alone.
// A free-plan server is admitted against Cap.FreePoolCores ALONE
// (controller.go:651) — the paid ceiling it is never allowed to draw on
// (controller.go:655) says nothing about whether it can wake. na-2 here has
// eight times the source's RAM and four times its paid cores, so every
// paid-axis measure says "plenty of room", while its 1-core free pool is
// already fully committed: sending the candidate there means it is refused
// with ErrFreePoolBusy at the first wake on the node we just moved it to.
func TestPickTargetRefusesFreeCandidateWhenFreePoolIsExhausted(t *testing.T) {
	src := withFreePool(node("na-1", "na", 16384, 8, 15000, 7), 4, 1)
	roomyButPoolFull := withFreePool(node("na-2", "na", 65536, 32, 2000, 1), 1, 1)
	if got := PickTarget(freeCand(), src, []Node{src, roomyButPoolFull}, 0.15, 0.05, flatCPU); got != "" {
		t.Fatalf("a free-plan candidate must not be sent to a node whose free pool cannot admit it, got %q", got)
	}
}

// The same discrimination on the ranking side, not just the refusal side:
// na-2 wins on every paid-axis measure (0.94 headroom against na-3's 0.38)
// but cannot admit a free-plan server at all, while the modest na-3 has an
// empty 4-core pool. The right answer is the node that can actually take it.
func TestPickTargetPrefersFreePoolRoomOverPaidHeadroom(t *testing.T) {
	src := withFreePool(node("na-1", "na", 16384, 8, 15000, 7), 4, 1)
	roomyButPoolFull := withFreePool(node("na-2", "na", 65536, 32, 2000, 1), 1, 1)
	poolHasRoom := withFreePool(node("na-3", "na", 32768, 8, 8000, 4), 4, 0)
	if got := PickTarget(freeCand(), src, []Node{src, roomyButPoolFull, poolHasRoom}, 0.15, 0.05, flatCPU); got != "na-3" {
		t.Fatalf("want na-3, the node whose free pool can actually admit the server, got %q", got)
	}
}

// The mirror, so the fix does not over-refuse: the two budgets are disjoint
// in BOTH directions. A paid candidate is admitted against
// Cores-HeadroomCores-FreePoolCores (controller.go:655) and never touches the
// free pool, so na-2's fully committed pool is none of its business. This one
// passes before the fix as well as after — it exists to pin that the free
// axis was added WITHOUT turning into a blanket refusal on the paid path.
func TestPickTargetAllowsPaidCandidateWhenFreePoolIsBusy(t *testing.T) {
	src := withFreePool(node("na-1", "na", 16384, 8, 15000, 7), 4, 1)
	poolFull := withFreePool(node("na-2", "na", 65536, 32, 2000, 1), 1, 1)
	if got := PickTarget(paidCand(), src, []Node{src, poolFull}, 0.15, 0.05, flatCPU); got != "na-2" {
		t.Fatalf("a busy free pool must not refuse a paid candidate that never draws on it, got %q", got)
	}
}

// The other direction of the same disjointness: na-2's PAID budget is over
// its buffered ceiling (7.5 of 8 cores, ceiling 6.8), which makes the node
// at risk as a whole — but a free-plan server is admitted out of the free
// pool, which is empty here, and out of the shared RAM pool, which is calm.
// Refusing it on the paid axis would model a gate admit() does not have.
func TestPickTargetAllowsFreeCandidateWhenOnlyPaidBudgetIsBusy(t *testing.T) {
	src := withFreePool(node("na-1", "na", 16384, 8, 15000, 7), 1, 1)
	paidBusy := withFreePool(node("na-2", "na", 65536, 8, 2000, 7.5), 8, 0)
	if got := PickTarget(freeCand(), src, []Node{src, paidBusy}, 0.15, 0.05, flatCPU); got != "na-2" {
		t.Fatalf("a busy paid budget must not refuse a free candidate that never draws on it, got %q", got)
	}
}

func TestPickTargetWeighsCPUAxisNotJustRAM(t *testing.T) {
	src := node("na-1", "na", 16384, 8, 15000, 7)
	a := node("na-2", "na", 32768, 8, 8000, 5)  // CPU-bound after move: headroom 0.25
	b := node("na-3", "na", 32768, 8, 20000, 1) // RAM-bound after move: headroom 0.3272
	if got := PickTarget(hot2GB(), src, []Node{src, a, b}, 0.15, 0.02, flatCPU); got != "na-3" {
		t.Fatalf("want the CPU-aware pick na-3 (RAM-bound but freer overall), got %q", got)
	}
}
