package rebalance

import (
	"testing"
	"time"
)

func wins() Windows { return Windows{Active: 7 * 24 * time.Hour, Owner: 3 * 24 * time.Hour} }

func TestHotRunningServer(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	if !Hot(Server{State: "running", CreatedAt: now.Add(-time.Hour * 24 * 365)}, wins(), now) {
		t.Fatal("a running server is hot by definition")
	}
}

func TestHotRecentlyWoken(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	ago := now.Add(-6 * 24 * time.Hour)
	if !Hot(Server{State: "hibernated", LastActiveAt: &ago, CreatedAt: ago}, wins(), now) {
		t.Fatal("woken 6d ago is inside the 7d window")
	}
}

func TestColdLongDormant(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	ago := now.Add(-8 * 24 * time.Hour)
	if Hot(Server{State: "hibernated", LastActiveAt: &ago, CreatedAt: ago}, wins(), now) {
		t.Fatal("woken 8d ago is outside the 7d window")
	}
}

// This is exactly the 2026-07-28 incident: a server was created, never
// started, and its node filled up in the meantime.
func TestHotNeverStartedButNew(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	if !Hot(Server{State: "hibernated", LastActiveAt: nil, CreatedAt: now.Add(-2 * 24 * time.Hour)}, wins(), now) {
		t.Fatal("created 2d ago and never started must count as hot")
	}
}

func TestColdNeverStartedAndOld(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	if Hot(Server{State: "hibernated", LastActiveAt: nil, CreatedAt: now.Add(-30 * 24 * time.Hour)}, wins(), now) {
		t.Fatal("created 30d ago and never started is cold")
	}
}

func TestHotByOwnerLogin(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour)
	login := now.Add(-2 * 24 * time.Hour)
	if !Hot(Server{State: "hibernated", LastActiveAt: &old, CreatedAt: old, OwnerLastLoginAt: &login}, wins(), now) {
		t.Fatal("owner logged in 2d ago (inside the 3d window) makes the server hot")
	}
}

// Window boundaries are inclusive: exactly at the edge counts as "inside".
func TestWindowBoundaryIsInclusive(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	exactly := now.Add(-7 * 24 * time.Hour)
	if !Hot(Server{State: "hibernated", LastActiveAt: &exactly, CreatedAt: exactly}, wins(), now) {
		t.Fatal("exactly at the window edge must be hot")
	}
}

// Same inclusive-boundary rule, but for the never-started/CreatedAt branch:
// created exactly w.Active ago, no LastActiveAt, must still be hot.
func TestNeverStartedBoundaryIsInclusive(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	exactly := now.Add(-7 * 24 * time.Hour)
	if !Hot(Server{State: "hibernated", LastActiveAt: nil, CreatedAt: exactly}, wins(), now) {
		t.Fatal("created exactly at the window edge with no first start must be hot")
	}
}

// Same inclusive-boundary rule, but for the owner-login branch: owner logged
// in exactly w.Owner ago, while LastActiveAt/CreatedAt are both long outside
// the Active window, must still be hot.
func TestOwnerLoginBoundaryIsInclusive(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour)
	exactly := now.Add(-3 * 24 * time.Hour)
	if !Hot(Server{State: "hibernated", LastActiveAt: &old, CreatedAt: old, OwnerLastLoginAt: &exactly}, wins(), now) {
		t.Fatal("owner login exactly at the window edge must be hot")
	}
}

func TestAtRiskWhenDemandExceedsBufferedRAM(t *testing.T) {
	// usable 16384 MB, buffer 0.15 → ceiling 13926 MB.
	if !AtRisk(Node{UsableRAMMB: 16384, UsableCPUs: 8, DemandRAMMB: 14000}, 0.15) {
		t.Fatal("14000 MB of expected demand is above the 13926 MB buffered ceiling")
	}
	if AtRisk(Node{UsableRAMMB: 16384, UsableCPUs: 8, DemandRAMMB: 13000}, 0.15) {
		t.Fatal("13000 MB is below the ceiling — not at risk")
	}
}

func TestAtRiskOnCPUAxisAlone(t *testing.T) {
	// RAM is calm, cores are not. One axis alone is enough.
	if !AtRisk(Node{UsableRAMMB: 16384, UsableCPUs: 8, DemandRAMMB: 1024, DemandCPUs: 7.5}, 0.15) {
		t.Fatal("cpu demand above the buffered ceiling must trip risk on its own")
	}
}

// The free pool is its own admission ceiling (controller.go:651 checks a
// free-plan wake against Cap.FreePoolCores alone), so it is its own risk
// axis: a node can be perfectly calm on RAM and on its paid budget and still
// be unable to admit the free-plan servers sitting on it.
func TestAtRiskOnFreePoolAxisAlone(t *testing.T) {
	// free pool 2 cores, buffer 0.15 → ceiling 1.7 cores.
	calm := Node{UsableRAMMB: 16384, DemandRAMMB: 1024, UsableCPUs: 8, DemandCPUs: 1, UsableFreeCPUs: 2}
	over := calm
	over.DemandFreeCPUs = 1.8
	if !AtRisk(over, 0.15) {
		t.Fatal("1.8 cores of free-plan demand is above the 1.7 core buffered free-pool ceiling — the node is at risk")
	}
	under := calm
	under.DemandFreeCPUs = 1.6
	if AtRisk(under, 0.15) {
		t.Fatal("1.6 cores of free-plan demand is below the free-pool ceiling — not at risk")
	}
}

// A node with no free pool at all (FreePoolCores = 0, the shape of every node
// where the free tier is off) must not be permanently "at risk" just because
// its free ceiling is zero: zero demand against a zero ceiling is not a
// breach, exactly as admit()'s `used+new > ceiling` admits the 0 > 0 case.
func TestAtRiskIgnoresAnEmptyFreePoolWithNoFreeDemand(t *testing.T) {
	if AtRisk(Node{UsableRAMMB: 16384, DemandRAMMB: 1024, UsableCPUs: 8, DemandCPUs: 1}, 0.15) {
		t.Fatal("a calm node with no free pool and no free demand is not at risk")
	}
}

// Demand has no test in the brief; added for coverage since it's part of
// this task's public surface. Sums only hot servers, skips cold ones.
func TestDemandSumsOnlyHotServers(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	coldAgo := now.Add(-30 * 24 * time.Hour)
	servers := []Server{
		{ID: "hot-running", RamMB: 2048, State: "running", CreatedAt: coldAgo},
		{ID: "cold-hibernated", RamMB: 4096, State: "hibernated", LastActiveAt: &coldAgo, CreatedAt: coldAgo},
	}
	cpusForRAM := func(ramMB int) float64 { return float64(ramMB) / 1024 }

	ramMB, paidCPUs, _ := Demand(servers, wins(), now, cpusForRAM)

	if ramMB != 2048 {
		t.Fatalf("expected only the hot server's 2048 MB, got %d", ramMB)
	}
	if paidCPUs != 2 {
		t.Fatalf("expected only the hot server's 2 cpus, got %v", paidCPUs)
	}
}

// Demand must attribute each hot server's cpu cost to the budget its plan is
// ACTUALLY admitted against (controller.go:649-656): free-plan cores to the
// free pool, every other plan to the paid ceiling. RAM stays one shared sum
// across all plans, exactly as controller.go:646 checks it.
//
// Without the split, a node holding one 1-core free-plan server and one
// 2-core paid server reports 3 paid cores and an empty free pool — arithmetic
// that describes no gate this fleet has.
func TestDemandAttributesCPUToThePlanItIsAdmittedAgainst(t *testing.T) {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	yday := now.Add(-24 * time.Hour)
	coldAgo := now.Add(-30 * 24 * time.Hour)
	servers := []Server{
		{ID: "paid-running", RamMB: 2048, State: "running", Plan: "metered", CreatedAt: coldAgo},
		{ID: "free-hot", RamMB: 1024, State: "hibernated", Plan: "free", LastActiveAt: &yday, CreatedAt: coldAgo},
		{ID: "free-cold", RamMB: 4096, State: "hibernated", Plan: "free", LastActiveAt: &coldAgo, CreatedAt: coldAgo},
	}
	cpusForRAM := func(ramMB int) float64 { return float64(ramMB) / 1024 }

	ramMB, paidCPUs, freeCPUs := Demand(servers, wins(), now, cpusForRAM)

	if ramMB != 3072 {
		t.Fatalf("RAM is one shared pool across plans: want 2048+1024 = 3072 MB, got %d", ramMB)
	}
	if paidCPUs != 2 {
		t.Fatalf("paid axis must carry only the metered server's 2 cpus, got %v", paidCPUs)
	}
	if freeCPUs != 1 {
		t.Fatalf("free axis must carry only the hot free-plan server's 1 cpu, got %v", freeCPUs)
	}
}
