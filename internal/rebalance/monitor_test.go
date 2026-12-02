package rebalance

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func fixedNow() time.Time { return now() }

// atRiskNode — a node whose expected peak is already above the buffered ceiling.
func atRiskNode() Node { return node("na-1", "na", 16384, 8, 15000, 7) }

func freeNode() Node { return node("na-2", "na", 32768, 16, 2000, 1) }

// deps — Deps in which the at-risk node na-1 holds one hot sleeping server
// with a small world, and na-2 is free.
func deps(t *testing.T) Deps {
	t.Helper()
	small := int64(412)
	return Deps{
		ListNodes: func(context.Context) ([]Node, error) { return []Node{atRiskNode(), freeNode()}, nil },
		ListServers: func(_ context.Context, nodeID string) ([]Server, error) {
			if nodeID != "na-1" {
				return nil, nil
			}
			return []Server{hotSleeping("s1", 2048, &small)}, nil
		},
		Blockers:   func(context.Context, string) (Blockers, error) { return Blockers{}, nil },
		MeasureMB:  func(context.Context, string) (int64, bool, error) { return small, true, nil },
		Move:       func(context.Context, string, string, string) error { return nil },
		Notify:     func(string, string) {},
		Logf:       func(string, ...any) {},
		CPUsForRAM: func(int) float64 { return 1 },
	}
}

// multiAtRiskDeps has TWO independently at-risk nodes (na-1, na-2), each
// with its own eligible hot candidate (s1, s2), and one big free target
// (na-9) with room for both — needed to prove a budget actually bounds
// SEVERAL available real moves, not just observe that a single-candidate
// fixture never exceeds it regardless (review Important 5).
func multiAtRiskDeps(t *testing.T) Deps {
	t.Helper()
	small1, small2 := int64(400), int64(500)
	return Deps{
		ListNodes: func(context.Context) ([]Node, error) {
			return []Node{
				node("na-1", "na", 16384, 8, 15000, 7),
				node("na-2", "na", 16384, 8, 15000, 7),
				node("na-9", "na", 65536, 32, 0, 0),
			}, nil
		},
		ListServers: func(_ context.Context, nodeID string) ([]Server, error) {
			switch nodeID {
			case "na-1":
				return []Server{hotSleeping("s1", 2048, &small1)}, nil
			case "na-2":
				return []Server{hotSleeping("s2", 2048, &small2)}, nil
			default:
				return nil, nil
			}
		},
		Blockers: func(context.Context, string) (Blockers, error) { return Blockers{}, nil },
		MeasureMB: func(_ context.Context, id string) (int64, bool, error) {
			if id == "s1" {
				return small1, true, nil
			}
			return small2, true, nil
		},
		Move:       func(context.Context, string, string, string) error { return nil },
		Notify:     func(string, string) {},
		Logf:       func(string, ...any) {},
		CPUsForRAM: func(int) float64 { return 1 },
	}
}

func cfgEnabled() Config {
	return Config{Enabled: true, Interval: 10 * time.Minute, Windows: wins(), Buffer: 0.15, MinGain: 0.05,
		Limits: lims(), MaxMovesPerTick: 1, MaxMovesPerDay: 5, NoTargetAlertCooldown: 6 * time.Hour}
}

func cfgDisabled() Config { c := cfgEnabled(); c.Enabled = false; return c }

// Rollout is dormant: the disabled monitor scores and logs, but must NEVER move.
func TestTickWithEnabledFalseNeverMoves(t *testing.T) {
	d := deps(t)
	d.Move = func(context.Context, string, string, string) error {
		t.Fatal("disabled monitor must not move anything")
		return nil
	}
	m := NewMonitor(d, cfgDisabled(), fixedNow)
	m.Tick(context.Background())
}

func TestTickMovesOneCandidateWhenAtRisk(t *testing.T) {
	var moved [3]string
	d := deps(t)
	d.Move = func(_ context.Context, id, from, to string) error { moved = [3]string{id, from, to}; return nil }
	NewMonitor(d, cfgEnabled(), fixedNow).Tick(context.Background())
	if moved[0] == "" {
		t.Fatal("an at-risk node with an eligible candidate and a free target must produce a move")
	}
	if moved[1] == moved[2] {
		t.Fatalf("source and target must differ, got %v", moved)
	}
}

// No free target exists → don't move, but honestly say the region needs a box.
func TestTickAlertsWhenNoTargetExists(t *testing.T) {
	var subj string
	d := deps(t)
	d.ListNodes = func(context.Context) ([]Node, error) { return []Node{atRiskNode()}, nil }
	d.Move = func(context.Context, string, string, string) error {
		t.Fatal("must not move when there is no target")
		return nil
	}
	d.Notify = func(s, _ string) { subj = s }
	NewMonitor(d, cfgEnabled(), fixedNow).Tick(context.Background())
	if subj == "" {
		t.Fatal("no-target case must alert the operator, not fail silently")
	}
}

func TestTickRespectsMaxMovesPerTick(t *testing.T) {
	moves := 0
	d := deps(t)
	d.Move = func(context.Context, string, string, string) error { moves++; return nil }
	cfg := cfgEnabled()
	cfg.MaxMovesPerTick = 1
	NewMonitor(d, cfg, fixedNow).Tick(context.Background())
	if moves > 1 {
		t.Fatalf("MaxMovesPerTick=1 but made %d moves", moves)
	}
}

// A live size measurement outranks a stale disk_usage_mb: the sweep is periodic.
func TestTickUsesLiveSizeMeasurementBeforeMoving(t *testing.T) {
	measured := false
	d := deps(t)
	d.MeasureMB = func(context.Context, string) (int64, bool, error) { measured = true; return 30000, true, nil }
	d.Move = func(context.Context, string, string, string) error {
		t.Fatal("a server measured at 30 GB exceeds maxMoveMB and must not move")
		return nil
	}
	NewMonitor(d, cfgEnabled(), fixedNow).Tick(context.Background())
	if !measured {
		t.Fatal("size must be re-measured live before the move decision")
	}
}

// The seven-reason contract (plan.go's reasonRunning..reasonCooldown) has to
// reach the operator, not just Candidates' internal decision (which discards
// it, plan.go:122) — otherwise a week of dry-run logs can't tell "node full
// of DB-backed servers" from "everything's on cooldown", which is exactly
// the distinction the dry-run week exists to let the founder make (review
// Important 1).
func TestTickLogsRefusalReasonsWhenNoEligibleCandidate(t *testing.T) {
	moved := now().Add(-24 * time.Hour) // inside the 7d ServerCooldown
	r1 := Server{ID: "r1", State: "running", RamMB: 2048, CreatedAt: now()}
	r2 := hotSleeping("r2", 2048, nil)
	r3 := hotSleeping("r3", 2048, nil)
	r3.NodeMovedAt = &moved

	d := deps(t)
	d.ListNodes = func(context.Context) ([]Node, error) { return []Node{atRiskNode()}, nil }
	d.ListServers = func(context.Context, string) ([]Server, error) { return []Server{r1, r2, r3}, nil }
	d.Blockers = func(_ context.Context, id string) (Blockers, error) {
		if id == "r2" {
			return Blockers{HasDatabase: true}, nil
		}
		return Blockers{}, nil
	}

	var lines []string
	d.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	NewMonitor(d, cfgEnabled(), fixedNow).Tick(context.Background())

	joined := strings.Join(lines, "\n")
	for _, want := range []string{"r1", "running", "r2", "database", "r3", "cooldown"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected the refusal log to mention %q, got:\n%s", want, joined)
		}
	}
}

// Disabled (dry-run) must never let the per-tick/per-day move BUDGET stop it
// from evaluating other at-risk nodes: the budget only bounds REAL moves
// (task-12 brief ties MaxMovesPerTick/MaxMovesPerDay to Enabled=true).
// Regression for review Important 2: budget consumption in dry-run meant
// only the alphabetically-first at-risk node was ever logged, and after
// MaxMovesPerDay ticks (~50 minutes at the default 10m interval) the WHOLE
// loop went silent until the next UTC day.
func TestTickDryRunEvaluatesEveryAtRiskNodeWithoutConsumingBudget(t *testing.T) {
	d := multiAtRiskDeps(t)
	var lines []string
	d.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	d.Move = func(context.Context, string, string, string) error {
		t.Fatal("dry-run must not move anything")
		return nil
	}

	cfg := cfgDisabled()
	cfg.MaxMovesPerTick = 1 // the tight default — must not gate evaluation while disabled

	NewMonitor(d, cfg, fixedNow).Tick(context.Background())

	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "s1") || !strings.Contains(joined, "s2") {
		t.Fatalf("both at-risk nodes' candidates must be logged in a single tick even with MaxMovesPerTick=1, got:\n%s", joined)
	}
}

// TestTickRespectsMaxMovesPerTick (verbatim from the brief, above) can pass
// even with the MaxMovesPerTick guard deleted entirely: its fixture has only
// one candidate on one node, so "moves > 1" is unreachable regardless of
// whether the cap exists (review Important 5). This fixture has two
// independently at-risk nodes, each with its own candidate and a shared free
// target, so a real budget leak would actually be observed.
func TestTickRespectsMaxMovesPerTickAcrossNodes(t *testing.T) {
	d := multiAtRiskDeps(t)
	moves := 0
	d.Move = func(context.Context, string, string, string) error { moves++; return nil }

	cfg := cfgEnabled()
	cfg.MaxMovesPerTick = 1

	NewMonitor(d, cfg, fixedNow).Tick(context.Background())

	if moves != 1 {
		t.Fatalf("MaxMovesPerTick=1 with two eligible candidates on two nodes: got %d real moves, want exactly 1", moves)
	}
}

// A node whose RAM and paid budget are both calm can still be unable to
// admit the free-plan servers sitting on it: the free pool is its own
// ceiling (controller.go:651). Such a node must be evaluated and shed like
// any other at-risk node — before the free axis existed in the model, Tick
// looked straight past it and the loop was silent while free wakes were
// being refused with ErrFreePoolBusy.
func TestTickShedsNodeAtRiskOnFreePoolAxisAlone(t *testing.T) {
	var moved [3]string
	small := int64(412)
	// na-1: RAM 4096/13926 and paid 1/6.8 are calm; free 1.8 is over the
	// 2 x 0.85 = 1.7 core buffered pool ceiling.
	src := withFreePool(node("na-1", "na", 16384, 8, 4096, 1), 2, 1.8)
	dst := withFreePool(node("na-2", "na", 32768, 16, 2000, 1), 8, 0)
	free := hotSleeping("f1", 2048, &small)
	free.Plan = "free"

	d := deps(t)
	d.ListNodes = func(context.Context) ([]Node, error) { return []Node{src, dst}, nil }
	d.ListServers = func(_ context.Context, nodeID string) ([]Server, error) {
		if nodeID != "na-1" {
			return nil, nil
		}
		return []Server{free}, nil
	}
	d.Move = func(_ context.Context, id, from, to string) error { moved = [3]string{id, from, to}; return nil }

	NewMonitor(d, cfgEnabled(), fixedNow).Tick(context.Background())

	if moved != [3]string{"f1", "na-1", "na-2"} {
		t.Fatalf("a node over its free-pool ceiling must be shed onto a node with pool room, got %v", moved)
	}
}

// Same-tick bookkeeping has to land on the axis the moved server actually
// occupies. na-9's pool (2 cores, buffered ceiling 1.7) fits exactly one of
// these two free-plan servers: after s1 lands there, s2 has nowhere to go and
// the loop must say so instead of sending it to a pool it just filled. If the
// simulated demand shift went to the paid axis instead, na-9 would still look
// empty on the free axis and s2 would be moved onto a node that will refuse
// its first wake.
func TestTickTracksAMovedFreeServerOnTheFreeAxisWithinTheTick(t *testing.T) {
	small1, small2 := int64(400), int64(500)
	atRiskFree := func(id string) Node {
		return withFreePool(node(id, "na", 16384, 8, 12000, 1), 2, 1.8)
	}
	freeServer := func(id string, disk *int64) Server {
		s := hotSleeping(id, 2048, disk)
		s.Plan = "free"
		return s
	}

	moves := 0
	notifies := 0
	d := deps(t)
	d.ListNodes = func(context.Context) ([]Node, error) {
		return []Node{atRiskFree("na-1"), atRiskFree("na-2"), withFreePool(node("na-9", "na", 65536, 32, 0, 0), 2, 0)}, nil
	}
	d.ListServers = func(_ context.Context, nodeID string) ([]Server, error) {
		switch nodeID {
		case "na-1":
			return []Server{freeServer("s1", &small1)}, nil
		case "na-2":
			return []Server{freeServer("s2", &small2)}, nil
		default:
			return nil, nil
		}
	}
	d.MeasureMB = func(_ context.Context, id string) (int64, bool, error) {
		if id == "s1" {
			return small1, true, nil
		}
		return small2, true, nil
	}
	d.Move = func(context.Context, string, string, string) error { moves++; return nil }
	d.Notify = func(string, string) { notifies++ }

	cfg := cfgEnabled()
	cfg.MaxMovesPerTick, cfg.MaxMovesPerDay = 5, 5 // wide: only the free pool may bind

	NewMonitor(d, cfg, fixedNow).Tick(context.Background())

	if moves != 1 {
		t.Fatalf("na-9's free pool fits exactly one of the two free servers: got %d moves, want 1", moves)
	}
	if notifies != 1 {
		t.Fatalf("the second at-risk node has no qualifying target left and must alert: got %d notifies, want 1", notifies)
	}
}

// freePoolBoundDeps — a node whose free pool is full BECAUSE its free-plan
// servers are awake (an awake server is never a candidate, plan.go's
// reasonRunning), so that axis cannot be relieved by any move available to
// the loop. Its only eligible candidates are two sleeping PAID servers. The
// parameters are what the tests below vary: how much RAM demand the node
// carries, and how big its (full) pool is.
func freePoolBoundDeps(t *testing.T, demandRAM int, poolCores, freeDemand float64) Deps {
	t.Helper()
	small := int64(400)
	src := withFreePool(node("na-1", "na", 16384, 8, demandRAM, 1), poolCores, freeDemand)
	dst := withFreePool(node("na-2", "na", 65536, 32, 0, 0), 8, 0)

	d := deps(t)
	d.ListNodes = func(context.Context) ([]Node, error) { return []Node{src, dst}, nil }
	d.ListServers = func(_ context.Context, nodeID string) ([]Server, error) {
		if nodeID != "na-1" {
			return nil, nil
		}
		p1, p2 := hotSleeping("paid-1", 2048, &small), hotSleeping("paid-2", 2048, &small)
		p1.Plan, p2.Plan = "metered", "metered"
		return []Server{p1, p2}, nil
	}
	return d
}

// Splitting risk per axis without splitting the SHEDDING loop makes the loop
// haul servers that cannot possibly help: this node is at risk only because
// its free pool is full, and moving a paying customer's world across the
// network leaves that pool exactly as full (estimated risk 0.90 -> 0.90), so
// the same futile moves would repeat every tick until the day's budget ran
// out. Real disruption for two paying customers, zero effect on the binding
// constraint.
func TestTickSkipsAMoveThatCannotReduceTheBindingRisk(t *testing.T) {
	d := freePoolBoundDeps(t, 12000, 2, 1.8) // RAM 12000/16384 and paid 1/8 are both calm
	moves := 0
	d.Move = func(context.Context, string, string, string) error { moves++; return nil }
	var lines []string
	d.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	cfg := cfgEnabled()
	cfg.MaxMovesPerTick, cfg.MaxMovesPerDay = 5, 5 // wide: the budget must not be what stops this

	NewMonitor(d, cfg, fixedNow).Tick(context.Background())

	if moves != 0 {
		t.Fatalf("a move that leaves the binding axis untouched must not happen: got %d moves", moves)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "paid-1") || !strings.Contains(joined, "skipping") {
		t.Fatalf("the operator log must say why the candidate was passed over, got:\n%s", joined)
	}
}

// The other side of that gate, so it blocks only the useless case: the SAME
// node, now also over its RAM ceiling (15000 of 16384, buffered 13926) — a
// paid server's departure relieves an axis that is genuinely over its
// ceiling, so it must still be moved. A gate phrased as "refuse unless the
// candidate is on the binding axis" would wrongly block this one.
func TestTickStillMovesWhenTheCandidateSheddsTheBindingAxis(t *testing.T) {
	d := freePoolBoundDeps(t, 15000, 2, 1.8)
	var moved [3]string
	d.Move = func(_ context.Context, id, from, to string) error { moved = [3]string{id, from, to}; return nil }

	NewMonitor(d, cfgEnabled(), fixedNow).Tick(context.Background())

	if moved != [3]string{"paid-1", "na-1", "na-2"} {
		t.Fatalf("a move that does lower the node's risk must still happen, got %v", moved)
	}
}

// The dead zone a scalar "did the worst axis improve" gate opens: RAM is over
// its buffered ceiling by less than a megabyte (13927 against 13926.4) while
// the free pool sits at 0.90 fill and cannot be relieved by anything, because
// what fills it is AWAKE and awake servers are never candidates. The maximum
// of the three axes is then the free pool, unimprovable, so a max-based gate
// refuses every candidate — including this paid server, whose departure is
// exactly what the breached RAM axis needs.
//
// The band is not academic: with the free pool full, everything from the RAM
// ceiling up to ~15000 MB is dead, and 15000 is where the neighbouring test
// happens to sit. A node at 94.6% RAM demand — the shape of the 2026-07-28
// incident this whole package exists for — sheds nothing and, because no
// candidate ever reaches PickTarget, does not even alert that the region
// needs a box.
func TestTickMovesWhenABreachedAxisIsRelievedThoughAnotherIsPinned(t *testing.T) {
	cases := []struct {
		name       string
		demandRAM  int
		poolCores  float64
		freeDemand float64
	}{
		// The dead band a max-based gate opens, swept rather than sampled:
		// everything from the buffered RAM ceiling up to the point where RAM
		// risk finally overtakes the pinned pool's 0.90.
		{"one MB over the buffered RAM ceiling", 13927, 2, 1.8},
		{"just inside the band", 14000, 2, 1.8},
		{"mid band", 14500, 2, 1.8},
		{"top of the band", 14700, 2, 1.8},
		{"above the band", 15000, 2, 1.8},
		// The pool sizes the spec actually deploys (§5a: NA 1 core, EU 2), at
		// their ordinary steady state — one or two awake free servers filling
		// the pool completely. A max-based gate pins these nodes outright:
		// fill 1.00 means risk 1.00, and nothing a move can do beats it.
		{"NA pool, one awake free server", 15499, 1, 1.0},
		{"EU pool, two awake free servers", 15499, 2, 2.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := freePoolBoundDeps(t, tc.demandRAM, tc.poolCores, tc.freeDemand)
			var moved [3]string
			moves := 0
			d.Move = func(_ context.Context, id, from, to string) error {
				moved = [3]string{id, from, to}
				moves++
				return nil
			}

			cfg := cfgEnabled()
			cfg.MaxMovesPerTick, cfg.MaxMovesPerDay = 5, 5 // wide: the gate, not the budget, must decide

			NewMonitor(d, cfg, fixedNow).Tick(context.Background())

			if moved != [3]string{"paid-1", "na-1", "na-2"} {
				t.Fatalf("a candidate that relieves the breached RAM axis must move even while the free pool stays pinned, got %v", moved)
			}
			if moves != 1 {
				t.Fatalf("once RAM is back under its ceiling nothing else helps: got %d moves, want exactly 1", moves)
			}
		})
	}
}

// The same pinning at its most extreme: a hot free-plan server on a node with
// NO free pool at all (UsableFreeCPUs == 0 — a node where the free tier is
// off, or one whose pool was lowered under what already lives there). That
// axis is breached and its normalized headroom is -Inf, so riskOf is +Inf
// both before AND after any move — under a max-based gate, +Inf is never less
// than +Inf and the node is pinned forever, no matter how far over its RAM
// ceiling it goes.
func TestTickIsNotPinnedByAFreePoolItCanNeverServe(t *testing.T) {
	small := int64(400)
	src := withFreePool(node("na-1", "na", 16384, 8, 15000, 1), 0, 1) // no pool, but free demand on it
	dst := withFreePool(node("na-2", "na", 65536, 32, 0, 0), 8, 0)
	paid := hotSleeping("paid-1", 2048, &small)
	paid.Plan = "metered"

	var moved [3]string
	d := deps(t)
	d.ListNodes = func(context.Context) ([]Node, error) { return []Node{src, dst}, nil }
	d.ListServers = func(_ context.Context, nodeID string) ([]Server, error) {
		if nodeID != "na-1" {
			return nil, nil
		}
		return []Server{paid}, nil
	}
	d.Move = func(_ context.Context, id, from, to string) error { moved = [3]string{id, from, to}; return nil }

	NewMonitor(d, cfgEnabled(), fixedNow).Tick(context.Background())

	if moved != [3]string{"paid-1", "na-1", "na-2"} {
		t.Fatalf("an unservable free pool must not veto relief of the breached RAM axis, got %v", moved)
	}
}

// MaxMovesPerDay had no coverage at all (review Important 5). This pins the
// UTC-day rollover: the same real-world state (deps' static fixture),
// re-evaluated across repeated ticks, counts against the SAME day's budget
// until the day rolls over, then resets.
func TestTickRespectsMaxMovesPerDayAcrossTicks(t *testing.T) {
	d := deps(t)
	moves := 0
	d.Move = func(context.Context, string, string, string) error { moves++; return nil }

	cfg := cfgEnabled()
	cfg.MaxMovesPerDay = 1
	cfg.MaxMovesPerTick = 5 // wide enough that only the day limit can bind

	clock := now()
	nowFn := func() time.Time { return clock }
	m := NewMonitor(d, cfg, nowFn)

	m.Tick(context.Background())
	if moves != 1 {
		t.Fatalf("first tick: got %d moves, want 1", moves)
	}

	m.Tick(context.Background()) // same UTC day, budget already spent
	if moves != 1 {
		t.Fatalf("second tick same day: got %d moves total, want still 1 (day budget spent)", moves)
	}

	clock = clock.Add(25 * time.Hour) // into the next UTC day
	m.Tick(context.Background())
	if moves != 2 {
		t.Fatalf("third tick next day: got %d moves total, want 2 (day budget reset)", moves)
	}
}

// alertNoTarget must not fire on every tick: both neighbors on this alert
// channel throttle (capwatch's AlertCooldown/RefusalCooldown, memWatch's
// Cooldown). "At-risk node, no qualifying target" is the MOST likely steady
// state in a small (2-3 node) region — exactly what this alert is for —
// so untamed it is 144 Discord messages and 144 emails a day, indefinitely
// (review Important 3).
func TestAlertNoTargetRespectsCooldown(t *testing.T) {
	d := deps(t)
	d.ListNodes = func(context.Context) ([]Node, error) { return []Node{atRiskNode()}, nil }
	notifies := 0
	d.Notify = func(string, string) { notifies++ }

	cfg := cfgEnabled()
	cfg.NoTargetAlertCooldown = 6 * time.Hour

	clock := now()
	nowFn := func() time.Time { return clock }
	m := NewMonitor(d, cfg, nowFn)

	m.Tick(context.Background())
	if notifies != 1 {
		t.Fatalf("first tick: got %d notifies, want 1", notifies)
	}

	m.Tick(context.Background()) // same clock, well inside the cooldown
	if notifies != 1 {
		t.Fatalf("second tick inside cooldown: got %d notifies total, want still 1", notifies)
	}

	clock = clock.Add(7 * time.Hour) // past the 6h cooldown
	m.Tick(context.Background())
	if notifies != 2 {
		t.Fatalf("tick past cooldown: got %d notifies total, want 2", notifies)
	}
}
