package serverstats

import (
	"testing"
	"time"
)

// The oracle for the bug this whole change exists for: a live measurement taken
// on prod (ashsmp, eu-2, 2026-07-31) where the mean tick time was 48.9ms —
// under the 50ms budget, so the old min(target, 1000/mspt) formula printed a
// flat 20.0 — while the world's own tick counter advanced 352 ticks in 20.064s.
func TestObserveMeasuresAchievedRateNotTickLength(t *testing.T) {
	r := newRateTracker()
	t0 := time.Unix(1_785_000_000, 0)

	if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 841762, At: t0,
		Players: 20, PlayersLive: true, Target: 20, Interval: 20 * time.Second}); ok {
		t.Fatal("first reading has nothing to subtract from; must not yield a TPS")
	}

	tps, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 842114,
		At:      t0.Add(20064 * time.Millisecond),
		Players: 20, PlayersLive: true, Target: 20, Interval: 20 * time.Second})
	if !ok {
		t.Fatal("second reading must yield a TPS")
	}
	if tps < 17.5 || tps > 17.6 {
		t.Fatalf("tps = %v, want ~17.55 (352 ticks / 20.064s), NOT 20.0", tps)
	}
}

func TestObserveGates(t *testing.T) {
	t0 := time.Unix(1_785_000_000, 0)
	const iv = 5 * time.Second

	seed := func(r *rateTracker, ticks int64) {
		r.Observe(rateInput{ServerID: "s1", Ticks: ticks, At: t0,
			Players: 1, PlayersLive: true, Target: 20, Interval: iv})
	}

	t.Run("negative delta resets instead of reporting", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		// container recreated: the world counter restarts lower
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 10, At: t0.Add(iv),
			Players: 1, PlayersLive: true, Target: 20, Interval: iv}); ok {
			t.Fatal("negative delta must not produce a TPS")
		}
		// ...and the reseed must have happened, so the NEXT pass works
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 110, At: t0.Add(2 * iv),
			Players: 1, PlayersLive: true, Target: 20, Interval: iv}); !ok {
			t.Fatal("tracker must have reseeded from the lower value")
		}
	})

	t.Run("stalled world with players online is an honest zero", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		tps, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5000, At: t0.Add(iv),
			Players: 3, PlayersLive: true, Target: 20, Interval: iv})
		if !ok || tps != 0 {
			t.Fatalf("tps=%v ok=%v, want 0/true — the server really did stop ticking", tps, ok)
		}
	})

	t.Run("stalled world with nobody online is pause-when-empty, not a stall", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5000, At: t0.Add(iv),
			Players: 0, PlayersLive: true, Target: 20, Interval: iv}); ok {
			t.Fatal("an empty paused server must report no TPS, not 0 TPS")
		}
	})

	t.Run("stalled world with an unreadable player count claims nothing", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		// Players must be > 0 here: with Players=0 the "nobody online" branch
		// (in.Players > 0 is false) would swallow this case regardless of
		// PlayersLive, and the test would pass for the wrong reason — it would
		// not catch a regression that dropped the "in.PlayersLive &&" guard.
		// Players: 3 forces the PlayersLive clause to be the only thing standing
		// between this and the "honest zero" branch above.
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5000, At: t0.Add(iv),
			Players: 3, PlayersLive: false, Target: 20, Interval: iv}); ok {
			t.Fatal("a player count that was never read must not be used to pick a branch, even when it claims players are present")
		}
	})

	t.Run("wall gap far outside the poll interval resets", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		// hibernate → wake: the counter resumes where it stopped, hours later
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5100, At: t0.Add(2 * time.Hour),
			Players: 1, PlayersLive: true, Target: 20, Interval: iv}); ok {
			t.Fatal("a gap of hours must not be divided into a fake 0.01 TPS")
		}
	})

	t.Run("rounding overshoot is clamped, impossible overshoot is dropped", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		tps, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5101, At: t0.Add(iv),
			Players: 1, PlayersLive: true, Target: 20, Interval: iv})
		if !ok || tps != 20 {
			t.Fatalf("tps=%v ok=%v, want clamp to 20 (101 ticks/5s = 20.2, +1%%)", tps, ok)
		}

		r2 := newRateTracker()
		seed(r2, 5000)
		if _, ok := r2.Observe(rateInput{ServerID: "s1", Ticks: 5400, At: t0.Add(iv),
			Players: 1, PlayersLive: true, Target: 20, Interval: iv}); ok {
			t.Fatal("80 TPS is physically impossible; a broken parser must not print it")
		}
	})

	t.Run("owner-lowered target is respected", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		// 51 ticks/5s = 10.2 TPS: strictly above the lowered target (10) but at
		// exactly the clamp boundary (10 * overshootTolerance = 10.2), so it
		// lands in the clamp-to-target branch, not the reject branch.
		// This must be > the default target's own passthrough range too: if the
		// custom Target were silently ignored and defaultTargetTPS (20) used
		// instead, 10.2 is below both 20 and 20*1.02, so it would come back
		// unclamped as 10.2, not 10 — that mismatch is what makes this test
		// actually exercise the override, instead of passing the same way
		// regardless of which target got used (as 5050/10 exactly did).
		tps, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5051, At: t0.Add(iv),
			Players: 1, PlayersLive: true, Target: 10, Interval: iv})
		if !ok || tps != 10 {
			t.Fatalf("tps=%v ok=%v, want 10 — `tick rate 10` makes 10/s the ceiling", tps, ok)
		}
	})

	t.Run("forget drops state so a restarted server reseeds", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		r.Forget("s1")
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5100, At: t0.Add(iv),
			Players: 1, PlayersLive: true, Target: 20, Interval: iv}); ok {
			t.Fatal("after Forget the next reading is a first reading")
		}
	})

	t.Run("default target is used when not configured", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		// Target: 0 triggers the default (20). Expect 101 ticks / 5s = 20.2,
		// which should clamp to the target 20 under overshootTolerance.
		tps, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5101, At: t0.Add(iv),
			Players: 1, PlayersLive: true, Target: 0, Interval: iv})
		if !ok || tps != 20 {
			t.Fatalf("tps=%v ok=%v, want 20 (default target applied, then clamped)", tps, ok)
		}
	})

	t.Run("wall too short is rejected", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		// wall=1s < Interval/2=2.5s; delta=20 ticks → 20 TPS.
		// Without the wall-gap gate, 20 TPS would return (20, true).
		// With the gate: (0, false).
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5020, At: t0.Add(1 * time.Second),
			Players: 1, PlayersLive: true, Target: 20, Interval: iv}); ok {
			t.Fatal("a wall gap shorter than Interval/2 must not produce a TPS")
		}
	})

	t.Run("without configured interval, reports no rate", func(t *testing.T) {
		r := newRateTracker()
		seed(r, 5000)
		// Contract test (not a discriminating test): without a configured poll interval,
		// we cannot distinguish a gap from a hibernation, so we report nothing.
		// wall=3s, delta=60 ticks → 20 TPS.
		// This test is intentionally caught by the wall-range gate, not the explicit
		// Interval check, because at Interval <= 0, the condition "wall > 5*Interval"
		// is always true for positive wall. The explicit guard remains for contract
		// documentation and future-proofing.
		if _, ok := r.Observe(rateInput{ServerID: "s1", Ticks: 5060, At: t0.Add(3 * time.Second),
			Players: 1, PlayersLive: true, Target: 20, Interval: 0}); ok {
			t.Fatal("without Interval config, must report nothing; contract: no rate without known cadence")
		}
	})
}

// TestHeadlineTPSCountsAcrossTheWindow is the oracle from the task-7 brief: the
// tile's headline is counted off the world tick counter across the window
// (last-first / actual seconds elapsed), never averaged from per-poll ratios —
// same rule as aggregateMinute (buckets.go). It also proves the function
// reports how much ticking it really measured, not the nominal window: a
// shortened series must come back with a shortened actual, so a caller can
// never caption a number with 60 seconds it did not have.
func TestHeadlineTPSCountsAcrossTheWindow(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	var series []Sample
	for i := 0; i <= 12; i++ { // 13 readings, 5s apart, 88 ticks each = 17.6/s
		series = append(series, Sample{
			At:       now.Add(time.Duration(i-12) * 5 * time.Second),
			TickLive: true, TickCountLive: true, TickCount: int64(100_000 + i*88),
			TPSSource: TPSSourceMeasured,
		})
	}

	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok || tps < 17.59 || tps > 17.61 {
		t.Fatalf("tps = %v ok = %v, want ~17.6", tps, ok)
	}
	if actual != 60*time.Second {
		t.Fatalf("actual window = %v, want 60s", actual)
	}

	// Only 10 seconds of data in a 60s window — freshly-seeded history (a
	// control-plane restart, or an agent node's push cache still backfilling).
	// The tile must be told its real window, and on a window the readings do
	// not cover, that is 5s rather than 10s: the oldest step has nothing
	// behind it to prove the world ticked through all of it, and no bound over
	// it either (task 9b — see TestHeadlineTPSKeepsRule2OnFreshlySeededHistory
	// for the red badge counting it anyway used to produce).
	short := series[len(series)-3:]
	_, actual, ok = HeadlineTPS(short, time.Minute, now)
	if !ok || actual != 5*time.Second {
		t.Fatalf("actual = %v ok = %v; the tile must be told its real window", actual, ok)
	}

	if _, _, ok := HeadlineTPS(series[:1], time.Minute, now); ok {
		t.Fatal("a single reading spans no window")
	}
}

// TestHeadlineTPSCoreSourceAverages proves the accommodation for cores that
// report their own TPS (Paper's /tps, Forge/NeoForge's tps command): they
// carry no world tick counter to subtract, so the headline for them is the
// mean of what each one reported in the window — mirroring aggregateMinute's
// same branch, never a fabricated counter-based rate.
func TestHeadlineTPSCoreSourceAverages(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-10 * time.Second), TickLive: true, TPS: 19.9, TPSSource: TPSSourceCore},
		{At: now.Add(-5 * time.Second), TickLive: true, TPS: 19.7, TPSSource: TPSSourceCore},
		{At: now, TickLive: true, TPS: 19.6, TPSSource: TPSSourceCore},
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("three core readings must yield a headline")
	}
	if tps < 19.72 || tps > 19.74 { // mean(19.9, 19.7, 19.6) = 19.733...
		t.Fatalf("tps = %v, want ~19.73 (mean of the core's own readings)", tps)
	}
	if actual != 10*time.Second {
		t.Fatalf("actual = %v, want 10s — the span between the first and last CORE reading", actual)
	}
}

// TestHeadlineTPSSingleCoreReadingSpansNoWindow mirrors the counter-side "one
// reading" case for TPSSourceCore: a lone core reading has nothing to average
// against, so reporting it as a headline would silently promote one poll to a
// window-wide claim.
func TestHeadlineTPSSingleCoreReadingSpansNoWindow(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{{At: now, TickLive: true, TPS: 19.9, TPSSource: TPSSourceCore}}
	if _, _, ok := HeadlineTPS(series, time.Minute, now); ok {
		t.Fatal("a single core reading spans no window")
	}
}

// TestHeadlineTPSIgnoresReadingsOutsideWindow proves the window bound is
// actually enforced: a reading older than `window` (and, symmetrically, one
// stamped after `now`) must not smuggle its ticks into the delta.
func TestHeadlineTPSIgnoresReadingsOutsideWindow(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		// 90s before now: outside a 60s window entirely.
		{At: now.Add(-90 * time.Second), TickLive: true, TickCountLive: true, TickCount: 90_000, TPSSource: TPSSourceMeasured},
		{At: now.Add(-30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000, TPSSource: TPSSourceMeasured},
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_600, TPSSource: TPSSourceMeasured},
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("the two in-window readings must yield a headline")
	}
	if actual != 30*time.Second {
		t.Fatalf("actual = %v, want 30s — the out-of-window reading must not extend it", actual)
	}
	if tps < 19.99 || tps > 20.01 { // 600 ticks / 30s = 20.0
		t.Fatalf("tps = %v, want 20.0 (600/30s) — the 90s-old reading must not be subtracted from", tps)
	}
}

// TestHeadlineTPSTrimsAPausedTail is the Task 9 review round-2 finding: a
// window that CROSSES the moment the world's last player left has a real,
// nonzero whole-window delta (ticking happened for part of it) — so it does
// not hit honestZeroDelta at all — but dividing that real head by a span that
// also counts the frozen tail understates the rate for as long as the pause
// has lasted (~20*(span-k)/span, k seconds into the pause). Arithmetically
// real, semantically false: a perfectly healthy, now-empty server reads as
// "lagging" for up to a minute. The fix must re-measure over the shortened,
// still-honest active portion instead.
func TestHeadlineTPSTrimsAPausedTail(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	// Active for the first 30s of a 60s window (20 ticks/s), then the last
	// player leaves and the world pauses for the trailing 30s (flat counter).
	series := []Sample{
		{At: now.Add(-60 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
		{At: now.Add(-45 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_300,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
		{At: now.Add(-30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_600,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0}, // last player just left
		{At: now.Add(-15 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_600,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0}, // paused
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_600,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0}, // still paused
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("30s of real ticking in the window must yield a headline")
	}
	if tps < 19.99 || tps > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (600 ticks / 30s active) — NOT ~10.0 (600/60s, diluted by the paused tail)", tps)
	}
	if actual != 30*time.Second {
		t.Fatalf("actual = %v, want 30s — the real span that was actually ticking, not the nominal 60s window", actual)
	}
}

// TestHeadlineTPSTrimsAOneSampleTail is the minimal case of the same fix: the
// pause starts on the very LAST in-window reading, so exactly one step is flat
// and everything before it is genuinely ticking. The headline must still be
// stated, over the ticking that preceded the pause.
//
// Task 9b filled this fixture out to cover its own window (it used to hold 20
// seconds of history against a 60s window). That combination is warm-up, not a
// trailing pause: on freshly-seeded history the first step is no longer exempt
// from rule 2, so the old three-reading fixture had nothing left to measure
// and asserted a headline that today's rule correctly refuses. Filling the
// window keeps the case under test (a one-reading pause at the end) in the
// state it actually occurs in — a server that has been polled for minutes.
func TestHeadlineTPSTrimsAOneSampleTail(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	var series []Sample
	for i := 0; i <= 5; i++ { // -60s..-10s, 10s apart, 200 ticks each = 20/s
		series = append(series, Sample{
			At: now.Add(time.Duration(i-6) * 10 * time.Second), TickLive: true,
			TickCountLive: true, TickCount: int64(100_000 + i*200),
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2,
		})
	}
	series[len(series)-1].Players = 0 // the last player leaves on the -10s reading
	series = append(series, Sample{   // ...and the world is parked for one reading
		At: now, TickLive: true, TickCountLive: true, TickCount: 101_000,
		TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0,
	})

	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("the active intervals before the pause must still yield a headline")
	}
	if tps < 19.99 || tps > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (1000 ticks / 50s active) — NOT ~16.7 (1000/60s, diluted by the one paused step)", tps)
	}
	if actual != 50*time.Second {
		t.Fatalf("actual = %v, want 50s — the five steps that ticked, without the parked one", actual)
	}
}

// TestHeadlineTPSTrimsALeadingPause is review round 4's finding: a window
// that BEGINS while the world is still paused (nobody online yet) and a
// player joins partway through was the mirror-image dilution the round-3
// fix left unfixed. Dividing the active period's real delta by the FULL
// span (including the leading pause) understates the rate for as long as
// the join is recent — a healthy, freshly-joined server reads "can't keep
// up" in front of the very players who just connected.
//
// Round 5 sharpened what "the active period" means here: the step the join
// landed in (-30s -> -15s below) is excluded too, ticks and seconds
// together, because the world was parked for an unknown part of it. So the
// honest measurement is the 15s that followed, not 30s — see
// TestHeadlineTPSExcludesTheStepTickingResumedIn.
func TestHeadlineTPSTrimsALeadingPause(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-60 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0},
		{At: now.Add(-45 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0}, // still paused
		{At: now.Add(-30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2}, // a player just joined
		{At: now.Add(-15 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_300,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_600,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("15s of provable ticking in the window must yield a headline")
	}
	if tps < 19.99 || tps > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (300 ticks / 15s fully ticking) — NOT ~10.0 (600/60s, diluted by the leading pause)", tps)
	}
	if actual != 15*time.Second {
		t.Fatalf("actual = %v, want 15s — the steps the world ticked THROUGH, excluding the one the join landed in", actual)
	}
}

// TestHeadlineTPSRefusesWhenOnlyTheResumingStepAdvanced is the boundary of the
// round-5 rule: the ONLY step that advanced is the one ticking resumed inside,
// so every second we could divide by is contaminated by an unknown amount of
// dead time. There is no honest rate to state from that — silence (the tile's
// "Gathering enough samples for a headline rate.") is the correct answer, not
// a number diluted by however long the world stayed parked before the join.
//
// This fixture used to assert the opposite (a headline of ~20.0 over "10s"),
// which is exactly the defect: 200 ticks really did happen, but they happened
// in some unknown sub-interval of those 10 seconds, not across all of it.
func TestHeadlineTPSRefusesWhenOnlyTheResumingStepAdvanced(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-20 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0}, // paused, nobody yet
		{At: now.Add(-10 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2}, // a player just joined
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_200,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
	}
	if tps, actual, ok := HeadlineTPS(series, time.Minute, now); ok {
		t.Fatalf("the resuming step is the only advancing one — no honest span remains (got tps=%v actual=%v)", tps, actual)
	}
}

// TestHeadlineTPSExcludesTheStepTickingResumedIn is review round 5's finding.
// Round 4's rule discarded a step only when the counter was FLAT across it,
// which leaves the step ticking RESUMED in fully counted — dead seconds and
// all. A player joining w seconds into a poll interval therefore
// left w dead seconds in the denominator, and the reported rate was
// 20*A/(A+w), with A the genuinely active time: below the 18 TPS badge
// threshold until A >= 9w — about 22 seconds of red "Not keeping up" behind
// an ordinary join at a 5s cadence (worse on unluckier alignment). Nothing
// gates that away: tpsSource is MEASURED and the server is perfectly healthy.
//
// The fix pairs the numerator with the denominator: a step contributes its
// ticks AND its duration, or neither. The resuming step contributes neither,
// because only part of it was spent ticking and the counter cannot say which
// part.
func TestHeadlineTPSExcludesTheStepTickingResumedIn(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	// A 5s poll cadence around a join that lands 2.5s into one interval.
	series := []Sample{
		{At: now.Add(-20 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0},
		{At: now.Add(-15 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0}, // still parked
		{At: now.Add(-10 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_050,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 1}, // joined 2.5s in: 50 ticks in 2.5s
		{At: now.Add(-5 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_150,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 1}, // 100 ticks / 5s
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_250,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 1}, // 100 ticks / 5s
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("two fully-ticking steps after the join must yield a headline")
	}
	if tps < 19.99 || tps > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (200 ticks / 10s fully-ticking) — NOT ~16.7 (250/15s, the resuming step's dead 2.5s still in the denominator)", tps)
	}
	if actual != 10*time.Second {
		t.Fatalf("actual = %v, want 10s — only the steps the world provably ticked THROUGHOUT", actual)
	}
}

// TestHeadlineTPSCountsEveryStepWhenNothingPaused proves the claim that makes
// the exclusion above safe: on a window with no flat step at all, keeping the
// ticks and the seconds of each step together telescopes back to exactly
// (last - first) / (last.At - first.At). A genuinely lagging server — which
// still ticks, only slowly, so no step is ever flat — therefore cannot be
// masked by any of this machinery, including a near-stalled step (10 ticks in
// 15 seconds below) that a "drop the suspicious steps" rule would have thrown
// away and turned into a healthy-looking 20.0.
func TestHeadlineTPSCountsEveryStepWhenNothingPaused(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	counts := []int64{100_000, 100_300, 100_310, 100_610, 100_910} // 300, 10, 300, 300
	var series []Sample
	for i, c := range counts {
		series = append(series, Sample{
			At: now.Add(time.Duration(i-4) * 15 * time.Second), TickLive: true,
			TickCountLive: true, TickCount: c, TPSSource: TPSSourceMeasured,
			PlayersLive: true, Players: 3, TargetTPS: 20,
		})
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("a window where every step advanced must yield a headline")
	}
	if actual != 60*time.Second {
		t.Fatalf("actual = %v, want the full 60s — with nothing paused, the summed steps telescope to the whole span", actual)
	}
	if tps < 15.16 || tps > 15.18 { // 910 ticks / 60s
		t.Fatalf("tps = %v, want ~15.17 (910/60s) — a slow server must stay visibly slow, never rounded up by dropping its worst step", tps)
	}
}

// TestCounterTargetClampsAgainstTheCoresOwnTargetRate covers counterTarget on
// a core whose target is NOT the vanilla 20: `tick rate` is settable from the
// panel console and target_tps rides the cluster wire, so a server running at
// 40 is a real, reachable state. Both existing clamp tests use TargetTPS: 20,
// which is also defaultTargetTPS — so they pass unchanged against a
// counterTarget that ignores the samples entirely. This one does not: at the
// default, a genuine 40 TPS reading is 40 > 20*1.02, counterRate refuses, the
// tile falls back to "—" and aggregateMinute writes NO row for the minute —
// a silent hole in the 24h chart for every server that raised its tick rate.
func TestCounterTargetClampsAgainstTheCoresOwnTargetRate(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	// A full window of history (task 9b: three readings covering the last 10
	// seconds of a 60s window is warm-up, and warm-up drops the oldest step —
	// which would have left this test asserting a span it no longer measures.
	// The clamp under test is the same either way; the fixture is now the
	// state a long-running 40 TPS server is actually in).
	var series []Sample
	for i := 0; i <= 6; i++ { // -60s..0, 10s apart, 400 ticks each = 40/s
		series = append(series, Sample{
			At: now.Add(time.Duration(i-6) * 10 * time.Second), TickLive: true,
			TickCountLive: true, TickCount: int64(100_000 + i*400),
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, TargetTPS: 40,
		})
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("a server ticking at its own configured 40/s target must yield a headline, not be refused as an overshoot")
	}
	if tps != 40 {
		t.Fatalf("tps = %v, want exactly 40.0 — the core's own target, not the vanilla 20 default", tps)
	}
	if actual != 60*time.Second {
		t.Fatalf("actual = %v, want 60s", actual)
	}
}

// TestHeadlineTPSTrimsAMiddlePause is the case neither a leading-only nor a
// trailing-only trim catches: a player leaves partway through the window and
// a (possibly different) player rejoins before it closes, so BOTH endpoints
// (the window's first and last readings) sit inside genuinely active
// stretches — the dilution is a gap in the MIDDLE, invisible to any fix that
// only inspects the two edges. The correct measure excludes exactly the
// paused interval's own duration from the denominator, wherever it falls —
// plus, since round 5, the step the rejoin landed in (-20s -> now below),
// which is part paused and part ticking in unknown proportion.
func TestHeadlineTPSTrimsAMiddlePause(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-60 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
		{At: now.Add(-40 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_400,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0}, // the player leaves here
		{At: now.Add(-20 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_400,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2}, // a player rejoins here
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_800,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("the first stretch's 20s of provable ticking must yield a headline")
	}
	if tps < 19.99 || tps > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (400 ticks / 20s) — NOT ~13.3 (800/60s, diluted by the middle pause)", tps)
	}
	if actual != 20*time.Second {
		t.Fatalf("actual = %v, want 20s — the stretch before the pause; the rejoin's own step is part-paused and excluded", actual)
	}
}

// TestHeadlineTPSClampsQuantizationOvershootOnATrimmedWindow is review round
// 4's finding 4: trimming makes short active spans routine, and on a short
// span tick-count quantization is a much larger fraction of the result —
// the same reason rateTracker.Observe (rate.go) clamps a rounding overshoot
// to the target instead of printing something physically impossible like
// "20.2 of 20". HeadlineTPS had no equivalent clamp before this fix.
func TestHeadlineTPSClampsQuantizationOvershootOnATrimmedWindow(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-60 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, TargetTPS: 20},
		{At: now.Add(-10 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, TargetTPS: 20}, // still parked
		{At: now.Add(-5 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_050,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, TargetTPS: 20}, // player joined mid-step: excluded, ticks and seconds both
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_151,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, TargetTPS: 20}, // 101 ticks / 5s = 20.2, within tolerance
	}
	tps, _, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("a rounding-noise overshoot must still yield a reading, clamped to the target")
	}
	if tps != 20 {
		t.Fatalf("tps = %v, want exactly 20.0 (clamped) — not 20.2, a rate that cannot physically occur", tps)
	}
}

// TestHeadlineTPSRejectsImpossibleOvershootOnATrimmedWindow is the negative
// half: an overshoot too large to be rounding noise must be refused outright
// (same overshootTolerance boundary as rateTracker.Observe), not clamped and
// not printed as a fabricated number.
func TestHeadlineTPSRejectsImpossibleOvershootOnATrimmedWindow(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-60 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, TargetTPS: 20},
		{At: now.Add(-10 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, TargetTPS: 20}, // still parked
		{At: now.Add(-5 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_050,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, TargetTPS: 20}, // player joined mid-step: excluded
		{At: now, TickLive: true, TickCountLive: true, TickCount: 100_350,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, TargetTPS: 20}, // 300 ticks / 5s = 60 — impossible
	}
	if tps, actual, ok := HeadlineTPS(series, time.Minute, now); ok {
		t.Fatalf("an impossible overshoot must be refused, not clamped or printed (got tps=%v actual=%v)", tps, actual)
	}
}

// The "fully paused window is unchanged" case is already covered, with an
// identical fixture, by TestHeadlineTPSPauseWhenEmptyYieldsNoReading below
// (review round 4 caught the byte-for-byte duplicate this file used to carry
// under a different name — removed rather than kept as dead weight).

// TestHeadlineTPSPauseWhenEmptyYieldsNoReading is the Task 7 review's finding
// 1: a genuinely running vanilla/Fabric world with nobody online enters its
// own pause-when-empty-seconds state — `tick query` keeps answering
// (TickLive/TickCountLive stay true) but the tick loop itself is parked, so
// the world tick counter simply does not advance. This is NOT a sleeping/
// hibernated server (which would have TickLive false throughout, a different
// case already covered elsewhere) — it is a healthy, empty world. Reporting
// tps=0.0 here would fabricate a "frozen server" reading for a server that is
// working exactly as designed.
func TestHeadlineTPSPauseWhenEmptyYieldsNoReading(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0},
		{At: now, TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0},
	}
	if tps, actual, ok := HeadlineTPS(series, time.Minute, now); ok {
		t.Fatalf("an unmoving counter with nobody confirmed online must not report a reading — pause-when-empty is a feature, not a stall (got tps=%v actual=%v)", tps, actual)
	}
}

// TestHeadlineTPSGenuineStallWithPlayersReportsZero is the positive half of
// the same rule: the identical unmoving counter, but this time a player is
// confirmed online partway through the window — a real tick-loop stall with
// someone actually affected by it, which the panel must be able to show as
// tps=0.0 rather than silence.
//
// The actual == 30s assertion below is load-bearing across the language
// boundary, not incidental: this branch returns the FULL contiguous window
// (nothing ticked, so there is no active span to sum), and that is what lets
// the tile caption this one state "no ticks in the last 30s" while every
// other counter-path state gets "across Ns of ticking". Return a summed
// active span here and the caption goes false on the only server that is
// genuinely frozen — see counterRate's comment on that branch (rate.go) and
// Dashboard.tsx's caption.
func TestHeadlineTPSGenuineStallWithPlayersReportsZero(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	series := []Sample{
		{At: now.Add(-30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0},
		{At: now.Add(-15 * time.Second), TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2}, // a player joins mid-window
		{At: now, TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2},
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("a genuinely stalled tick loop with players present must produce a reading, not silence")
	}
	if tps != 0 {
		t.Fatalf("tps = %v, want 0.0 — the counter really did not advance", tps)
	}
	if actual != 30*time.Second {
		t.Fatalf("actual = %v, want 30s", actual)
	}
}

// TestHeadlineTPSKeepsRule2OnFreshlySeededHistory is the task-9b defect: the
// first-step exemption in activeTicking (rate.go) is defensible only on a
// window the readings actually COVER, where the counted span is nearly the
// whole window and the one hidden dead stretch is at most a poll interval
// (HeadlineFloorTPS's bound). Right after a control-plane restart — or while
// an agent node's push cache is still backfilling — the window holds a few
// seconds of history instead, and the old code exempted the first step there
// too: a parked reading followed by the step a join landed in got counted
// whole, dead seconds and all, so a HEALTHY world reported 20*A/(A+w) with A
// as small as the history itself. Below the badge threshold until A >= 9w —
// up to ~45 seconds of red "Not keeping up" behind an ordinary join, on a
// server whose world is ticking at exactly its target.
func TestHeadlineTPSKeepsRule2OnFreshlySeededHistory(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	mk := func(back time.Duration, ticks int64, players int) Sample {
		return Sample{At: now.Add(-back), TickLive: true, TickCountLive: true,
			TickCount: ticks, TPSSource: TPSSourceMeasured, PlayersLive: true,
			Players: players, TargetTPS: 20}
	}

	// 15 seconds of history in a 60s window, polled every 5s: the oldest
	// reading is a parked one, and a player joined 2.5s into the step after it
	// (50 ticks in that step's second half, 100 ticks in each full step since).
	series := []Sample{
		mk(15*time.Second, 100_000, 0),
		mk(10*time.Second, 100_050, 1),
		mk(5*time.Second, 100_150, 1),
		mk(0, 100_250, 1),
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("two fully-ticking steps after the join must still yield a headline")
	}
	if tps < 19.99 || tps > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (200 ticks / 10s of provable ticking) — NOT ~16.7 "+
			"(250/15s: the join's own step counted whole because the window's oldest "+
			"reading happened to be its predecessor)", tps)
	}
	if actual != 10*time.Second {
		t.Fatalf("actual = %v, want 10s — the steps the world provably ticked THROUGH", actual)
	}

	// The minimal shape of the same state: the resuming step is the only step
	// there is. Dropping it costs one poll of history and the tile says
	// "Gathering enough samples for a headline rate." until the next one —
	// honest, where the old code printed 10.0 of 20 (50 ticks over 5s, half of
	// which the world was parked) and painted the badge red.
	twoReadings := []Sample{mk(5*time.Second, 100_000, 0), mk(0, 100_050, 1)}
	if tps, actual, ok := HeadlineTPS(twoReadings, time.Minute, now); ok {
		t.Fatalf("a resuming step with no history behind it is not a rate (got tps=%v actual=%v)", tps, actual)
	}
}

// TestPollCadenceKeepsTheFirstStepFloorAboveTheAlarmThreshold makes the link
// between statsInterval and the "not keeping up" badge machine-checked instead
// of merely commented (task-9b finding 1).
//
// activeTicking (rate.go) exempts a COVERED window's first step from rule 2,
// and a resume does hide in it routinely: as the window slides, parked samples
// age out in order, so for exactly one poll interval after every join the last
// parked sample is the oldest one left and the resuming step becomes step one.
// What makes that safe is not rarity — it is the bound HeadlineFloorTPS
// computes: with the whole window counted, the understatement is at most one
// poll interval out of (window - interval) seconds. That bound is a function
// of the CADENCE. At the shipped 5s it lands above the alarm threshold; widen
// statsInterval and it sinks below, turning roughly every second player join
// into ~10 seconds of red badge on a perfectly healthy server.
//
// The threshold is read off the exported TPSAlarmThreshold constant rather
// than written here as 18, so this test tracks the Go side of the number —
// the single value both Alerter and DipDetector's down-trigger are defined
// against (alerter.go). The PANEL keeps its own copy of the same 18 in
// web/lib/tps.ts (notKeepingUp) — no compiler links the two languages, so if
// that one ever moves, this bound has to be re-derived against the new value
// by hand.
func TestPollCadenceKeepsTheFirstStepFloorAboveTheAlarmThreshold(t *testing.T) {
	// The cadence every committed config sets. cmd/controlplane's
	// TestShippedConfigsKeepTheHeadlineFloorAboveTheAlarmThreshold loads those
	// files and fails if one of them drifts to a cadence this bound cannot
	// carry; this test owns the arithmetic behind that verdict.
	const shippedStatsInterval = 5 * time.Second
	alarm := TPSAlarmThreshold

	floor := HeadlineFloorTPS(HeadlineWindow, shippedStatsInterval, defaultTargetTPS)
	if floor < alarm {
		t.Fatalf("floor = %.2f TPS at a %v cadence over a %v window, under the %.1f alarm threshold: "+
			"one poll after an ordinary join, a healthy server reads as 'not keeping up'", floor, shippedStatsInterval, HeadlineWindow, alarm)
	}
	if floor < 18.18 || floor > 18.19 {
		t.Fatalf("floor = %v, want ~18.18 (20 * (60-5-5) / (60-5)). If the window, the target or "+
			"the formula moved, re-derive the bound and the config warning's advice with it", floor)
	}

	// The floor has to TRACK the cadence — otherwise the check above is a
	// constant dressed up as a measurement. A wider poll interval leaves more
	// dead time inside the exempt step and must therefore read lower.
	if wide := HeadlineFloorTPS(HeadlineWindow, 10*time.Second, defaultTargetTPS); wide >= floor {
		t.Fatalf("floor at a 10s cadence = %v, at 5s = %v; a wider cadence must lower the bound", wide, floor)
	}
}

// TestHeadlineTPSCountsTheFirstStepOfACoveredWindow is the other half of the
// task-9b rule, and the shape production is actually in: the window opens
// between two polls, so its oldest reading sits a fraction of a poll interval
// AFTER the opening edge — never exactly on it. That window is covered, the
// first step keeps its exemption from rule 2, and its ticks and seconds count.
// Requiring the reading to land exactly on the edge would drop a poll interval
// off every healthy window in the fleet, forever, for nothing.
func TestHeadlineTPSCountsTheFirstStepOfACoveredWindow(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	var series []Sample
	// 12 readings 5s apart, the oldest 58s back: the window's first 2 seconds
	// are ahead of it (the previous reading aged out one poll ago).
	for i := 0; i < 12; i++ {
		series = append(series, Sample{
			At:       now.Add(-58*time.Second + time.Duration(i)*5*time.Second),
			TickLive: true, TickCountLive: true, TickCount: int64(100_000 + i*100),
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, TargetTPS: 20,
		})
	}
	tps, actual, ok := HeadlineTPS(series, time.Minute, now)
	if !ok {
		t.Fatal("a covered window of nothing but advancing steps must yield a headline")
	}
	if tps < 19.99 || tps > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (1100 ticks / 55s)", tps)
	}
	if actual != 55*time.Second {
		t.Fatalf("actual = %v, want 55s — all eleven steps, first one included; the window's oldest "+
			"reading lands mid-phase in production, and treating that as warm-up would shorten every healthy window", actual)
	}
}
