package serverstats

import (
	"sync"
	"time"
)

// defaultTargetTPS is the vanilla ticking rate, used when a core does not tell
// us its configured target. It is a ceiling for the measured rate, never a
// value we report on its own (a target is a config, not a measurement).
const defaultTargetTPS = 20.0

// HeadlineWindow is the trailing window the panel tile's headline rate is
// measured over (internal/api's GetServerMetrics passes it to HeadlineTPS).
// It lives here, next to the arithmetic that depends on it, because the
// first-step exemption in activeTicking is only defensible for a given
// window/poll-cadence pair — see HeadlineFloorTPS.
const HeadlineWindow = 60 * time.Second

// HeadlineFloorTPS is the lowest rate a healthy world ticking at `target` can
// be reported at by activeTicking's first-step exemption, for a window of
// `window` polled every `interval`. target <= 0 means the vanilla 20 (the
// worst case: the bound scales with the target, so a world running a higher
// tick rate has proportionally more headroom against a fixed alarm
// threshold).
//
// The derivation, in full, because the number it produces gates a config:
// when the exempt first step is the one ticking resumed in, the readings still
// cover the whole window, so the counted span S is everything from the oldest
// remaining reading to now — at worst window-interval, once the previous
// sample has just aged out — and the only dead time inside it is the single
// w < interval the world stayed parked before the join. The reported rate is
// target*(S-w)/S, minimized at S = window-interval and w -> interval.
//
// This is a bound, not a measurement: it says how far a healthy server's
// headline can be understated for ONE poll, never how far a lagging one is.
// It assumes an even cadence — polls a fixed interval apart. A window covered
// by a handful of far-apart readings (RCON failing, agent pushes dropping)
// widens the possible dead stretch with them, and no config setting bounds
// that; activeTicking's own doc names that residual.
func HeadlineFloorTPS(window, interval time.Duration, target float64) float64 {
	if target <= 0 {
		target = defaultTargetTPS
	}
	counted := window - interval // S: the smallest span the exemption can be reached with
	if counted <= interval {
		return 0 // a cadence this wide bounds nothing: the dead stretch can be the whole span
	}
	return target * (counted - interval).Seconds() / counted.Seconds()
}

// overshootTolerance is how far above the target a measurement may land and
// still be read as rounding noise rather than a broken reading. The world
// counter cannot advance faster than the loop ticks, so anything beyond this
// means the parser, the clock or the counter is wrong — and a fabricated
// "80 TPS" is worse than no number at all.
const overshootTolerance = 1.02

type tickReading struct {
	ticks int64
	at    time.Time
}

// rateInput is one observation of a server's world tick counter plus the
// context needed to decide whether a rate may honestly be derived from it.
type rateInput struct {
	ServerID string
	Ticks    int64
	At       time.Time
	Players  int
	// PlayersLive says Players was actually read this pass. A fabricated zero
	// must never pick the "nobody online" branch below (ADR-0048).
	PlayersLive bool
	Target      float64       // configured target tick rate; <= 0 → defaultTargetTPS
	Interval    time.Duration // configured poll interval, for the wall-gap gate
}

// rateTracker turns successive readings of a world's tick counter into an
// achieved tick rate. It is the whole of "when may we call a number TPS":
// every branch that returns ok=false is a case where reporting anything would
// be a claim we cannot support.
type rateTracker struct {
	mu   sync.Mutex
	last map[string]tickReading
}

func newRateTracker() *rateTracker {
	return &rateTracker{last: map[string]tickReading{}}
}

// Forget drops a server's previous reading, so the next Observe is treated as
// a first reading. Called when a server stops running: its counter will resume
// from the saved world, and the gap in between is not a rate.
func (r *rateTracker) Forget(id string) {
	r.mu.Lock()
	delete(r.last, id)
	r.mu.Unlock()
}

// Observe records a reading and reports the achieved rate since the previous
// one. ok=false means "no honest number this pass"; the reading is still
// stored, so the next pass can measure from it.
func (r *rateTracker) Observe(in rateInput) (tps float64, ok bool) {
	target := in.Target
	if target <= 0 {
		target = defaultTargetTPS
	}

	r.mu.Lock()
	prev, had := r.last[in.ServerID]
	r.last[in.ServerID] = tickReading{ticks: in.Ticks, at: in.At}
	r.mu.Unlock()

	if !had {
		return 0, false // nothing to subtract from
	}

	wall := in.At.Sub(prev.at)
	if wall <= 0 {
		return 0, false
	}

	if in.Interval <= 0 {
		// Interval not configured: we don't know the expected poll cadence, so any
		// wall gap could conceal a hibernation. Fail closed: report nothing.
		// Note: this guard is intentionally overlapped by the wall-range check below
		// (at Interval <= 0, wall > 5*Interval is always true for positive wall).
		// It is kept explicit to document the contract and guard against future
		// changes to the wall-range logic.
		return 0, false
	}

	if wall < in.Interval/2 || wall > 5*in.Interval {
		// Too short to measure, or a gap that spans a hibernation: the counter
		// pauses with the world, so dividing across it invents a near-zero rate.
		return 0, false
	}

	delta := in.Ticks - prev.ticks
	if delta < 0 {
		return 0, false // world reloaded / container recreated; reseeded above
	}
	if delta == 0 {
		// A stopped counter is only news if someone is there to be stopped.
		// With nobody online this is pause-when-empty-seconds, which is a
		// feature, not a stall — and with an unread player count we know
		// neither, so we claim neither.
		if in.PlayersLive && in.Players > 0 {
			return 0, true
		}
		return 0, false
	}

	rate := float64(delta) / wall.Seconds()
	switch {
	case rate > target*overshootTolerance:
		return 0, false
	case rate > target:
		return target, true
	}
	return rate, true
}

// honestZeroDelta decides whether a tick counter that advanced by exactly
// zero ticks across a window may be reported as a genuine tps=0.0, or must be
// treated as "no honest number" instead — the same call rateTracker.Observe
// makes a few lines up in its own delta==0 branch: an unmoving counter is
// only news if someone was there to be stopped. With nobody confirmed online
// this is the vanilla/Fabric tick loop's own pause-when-empty-seconds state
// (a feature, not a stall), and reporting tps=0.0 for it would fabricate a
// "frozen server" reading that never happened.
//
// Shared by HeadlineTPS (below) and aggregateMinute (buckets.go) so the two
// counter-consumers of Sample.TickCount cannot silently diverge on this rule
// a second time — they already had, on the core-branch threshold a few lines
// below (see that comment).
func honestZeroDelta(playersConfirmed bool) (tps float64, ok bool) {
	if playersConfirmed {
		return 0, true
	}
	return 0, false
}

// activeTicking measures the ticking a chronologically-ordered run of
// TickCountLive readings actually PROVES happened: it walks consecutive
// pairs and keeps a step's ticks and its duration TOGETHER, or drops both.
// Numerator and denominator therefore always describe the same set of steps
// — which is the whole point, and the reason this returns the tick total
// rather than leaving the caller to reach for last.TickCount-first.TickCount
// (that shortcut is what review round 5 found broken; see below).
//
// A step is kept only when BOTH hold:
//
//  1. The counter advanced across it. A flat step is the tick loop parked by
//     pause-when-empty-seconds — no ticking happened, so neither its zero
//     ticks nor its seconds belong in a tick RATE. This covers a pause at
//     the window's leading edge (nobody online yet when it opened), its
//     trailing edge (nobody online anymore when it closed), and one strictly
//     in the middle (a player left and a — possibly different — player
//     rejoined before it closed). Review round 3 fixed only the trailing
//     case, by trimming a plateau off the end; round 4 found that a literal
//     mirror ("also trim the leading plateau") still cannot see a middle
//     pause, because neither the first nor the last reading sits inside any
//     plateau then. Summing per-step is the one mechanism that covers all
//     three and any combination of them.
//
//  2. The step BEFORE it also advanced. Otherwise this is the step ticking
//     RESUMED inside — the world was parked for the first w of its seconds
//     and ticking for the rest, and the counter cannot say where the join
//     fell. Review round 5's finding: keeping it whole left those w dead
//     seconds in the denominator, reporting 20*A/(A+w) for A seconds of
//     genuine activity — under the 18 TPS badge threshold until A >= 9w,
//     roughly 22 seconds of red "Not keeping up" behind an ordinary player
//     join at a 5s poll cadence. Dropping the step costs one poll interval
//     of history and buys a number that is true the moment it appears.
//
// The window's FIRST step is exempt from (2) — but ONLY on a window the
// readings actually cover (windowCovered below). There is no earlier reading
// to prove anything about that step, and requiring one would shorten every
// healthy window by a poll interval and break the telescoping identity below.
// A resume DOES hide inside it, routinely: as the window slides, the parked
// samples age out in order, so for exactly one poll interval — roughly
// window-minus-half-an-interval after every single join — the last parked
// sample is the oldest one left and the resuming step becomes step one.
// Review round 5 first justified this as "practically unreachable", which
// was simply false; the real justification is a BOUND. In that arrangement
// every remaining step advanced, so the counted span S is the whole distance
// from that sample to now — between window-interval and window — and the
// only dead time in it is the single w < interval. The reported rate is
// therefore target*(S-w)/S, minimized at S = window-interval and w ->
// interval: HeadlineFloorTPS computes it, and at the shipped 60s window / 5s
// cadence it is 20*50/55 = 18.18, above the 18 TPS alarm threshold, decaying
// out of the window one interval later. Understated by up to ~9% for one
// poll, never alarming.
//
// That floor is sensitive to the poll cadence, so it is a formula and not a
// fact: at a 10s statsInterval it becomes 20*40/50 = 16, which IS below the
// threshold — roughly every second join would then paint a healthy server red
// for one poll. The cadence is therefore not a free knob: cmd/controlplane's
// config validation warns when statsInterval widens past what this bound can
// carry, and TestPollCadenceKeepsTheFirstStepFloorAboveTheAlarmThreshold
// keeps the arithmetic honest.
//
// The bound holds only while the counted span really is ~window, which is
// exactly what windowCovered checks. On freshly-seeded history — a
// control-plane restart, or an agent node's push cache backfilling — the
// window holds a few seconds instead, and a hidden resume can be most of it:
// target*A/(A+w) sinks under the threshold until A >= 9w, up to ~45 seconds
// of red badge behind an ordinary join on a healthy world (task 9b). There
// the first step obeys (2) like every other one and is dropped, which costs
// one poll of history — the headline appears one poll later, which is honest,
// where a red badge on a healthy server is not.
//
// With nothing paused, every step is kept and the sums telescope back to
// exactly last.TickCount-first.TickCount over last.At-first.At — so a
// genuinely lagging server, which still ticks and therefore has no flat
// step, passes through unchanged and cannot be masked here
// (TestHeadlineTPSCountsEveryStepWhenNothingPaused).
//
// Note what this deliberately does NOT consult: the player count. Unlike
// honestZeroDelta below — which needs it, because a fully flat window with
// somebody online is a real stall worth reporting as 0.0 — a flat STEP is
// dropped on the counter's word alone. That is safe TODAY, on today's inputs,
// for a specific reason worth keeping written down: only the vanilla `tick
// query` flavor sets TickCountLive at all (Vanilla/Fabric, and Paper/Purpur
// from 1.20.3 — collector.go's flavorFor), and the two other ways such a loop
// stops ticking do not produce a flat LIVE sample. `/tick freeze` and `/tick
// sprint` are rejected by parseTickQuery (parse.go) before a sample is ever
// marked live, and a loop genuinely wedged by lag cannot answer `time query
// gametime` either — RCON commands run on the server thread — so it yields NO
// TickCountLive sample rather than a flat one. Change either of those (read
// the counter off something other than RCON, accept a frozen tick query) and
// this becomes a blind spot: a partial flat stretch that IS a real stall
// silently leaves the average. The fully-flat window — the one case we can
// actually attribute — still goes through honestZeroDelta with its player
// check intact.
func activeTicking(counterSamples []*Sample, windowStart time.Time) (ticks int64, span time.Duration) {
	covered := windowCovered(counterSamples, windowStart)
	for i := 1; i < len(counterSamples); i++ {
		prev, cur := counterSamples[i-1], counterSamples[i]
		if cur.TickCount <= prev.TickCount {
			continue // flat (or a counter reset): the loop was parked all step
		}
		if i == 1 {
			if !covered {
				continue // warm-up: nothing behind this step, and no bound over it either
			}
		} else if prev.TickCount <= counterSamples[i-2].TickCount {
			continue // ticking resumed INSIDE this step, at an unknown moment
		}
		ticks += cur.TickCount - prev.TickCount
		span += cur.At.Sub(prev.At)
	}
	return ticks, span
}

// windowCovered reports whether the readings reach back to the window's
// opening edge — the precondition activeTicking's first-step exemption rests
// on, and the whole of what "the window is full" means here.
//
// The test is that the oldest reading sits no further past windowStart than
// one poll step: everything older aged out, so the counted span is the window
// (up to that one step) and HeadlineFloorTPS's bound applies to whatever dead
// time the exempt step may hide. One step is measured, not configured — the
// first step's own duration IS one poll interval as this series was actually
// sampled, so the check needs no knowledge of statsInterval and travels
// correctly for samples pushed from an agent node polling on its own cadence.
//
// What this deliberately does NOT accept as proof: the mere existence of
// readings older than the window. Those can sit an hour back with a hole
// between them and the window (the push cache keeps a slept server's samples;
// the collector's own ring does not), and a hole is exactly where a resume
// hides unseen. Coverage is the necessary property, and it is also sufficient
// on its own: a series that begins exactly at windowStart still spans the
// whole window, whether or not anything older was ever recorded.
//
// Callers guarantee len(counterSamples) >= 2.
func windowCovered(counterSamples []*Sample, windowStart time.Time) bool {
	lead := counterSamples[0].At.Sub(windowStart) // window seconds ahead of our oldest reading
	firstStep := counterSamples[1].At.Sub(counterSamples[0].At)
	return lead <= firstStep
}

// counterTarget picks the configured target tick rate to clamp a computed
// rate against — the same fallback rateTracker.Observe's own clamp uses
// (defaultTargetTPS when the core reports none). TargetTPS rides on Sample
// the same way TickCount does: only the "tick" flavor sets it, and it lands
// on the SAME poll as TickCountLive (collector.go's scrapeRCON sets both from
// one RCON round-trip), so any counter sample that carries one is as good as
// another — the most recent is used for no reason beyond being freshest.
func counterTarget(counterSamples []*Sample) float64 {
	for i := len(counterSamples) - 1; i >= 0; i-- {
		if counterSamples[i].TargetTPS > 0 {
			return counterSamples[i].TargetTPS
		}
	}
	return defaultTargetTPS
}

// counterRate turns a chronologically-ordered run of in-window TickCountLive
// readings into an achieved tick rate, or reports that none can be honestly
// stated. Shared by HeadlineTPS (below) and aggregateMinute (buckets.go) so
// these two counter-consumers of Sample.TickCount cannot diverge on any of:
// the zero-delta / pause-when-empty rule (honestZeroDelta above), the
// paused-step rule (activeTicking above), the quantization-overshoot clamp
// below, or the order they are applied in — they already had diverged once
// before, on the core-branch threshold (see honestZeroDelta's own doc for
// that one).
//
// The bug this specific function exists to fix (Task 9 review rounds 2-5): a
// window whose last player left, or whose first player joined, partway
// through — or both, at different points — has a real, nonzero whole-window
// delta, so honestZeroDelta's branch is never even reached, but dividing
// that real delta by a span that also counts any paused stretch understates
// the rate for as long as that stretch lasted. That is arithmetically real
// and semantically false: "this server can't keep up" printed for one that
// is either empty now, or was empty a moment ago. activeTicking (above)
// returns the ticks and the seconds of the steps the world provably ticked
// THROUGH, and this function measures over exactly those — over the whole
// window only when nothing was paused at all (the overwhelmingly common
// case, where the two sums telescope back to the full delta over the full
// span).
//
// The overshoot clamp mirrors rateTracker.Observe's own (rate <= target*
// overshootTolerance gets clamped to target; anything past that is refused
// outright) — added here in review round 4 because trimming makes short
// active spans routine, and on a short span, tick-count quantization
// (ticks are integers; a poll rarely lands on an exact tick boundary) is a
// much larger fraction of the result, so a physically-impossible "20.2 of
// 20" becomes newly reachable where it wasn't when spans were always at
// least a full window.
//
// counterSamples must have at least 2 entries; callers gate on that already
// (a single counter reading spans no interval — a core-reported bucket/
// headline is a completely separate path, handled by each caller's own coreN
// branch, never this function). windowStart is the opening edge of the window
// the caller filtered those samples against — the trailing window's cutoff for
// a headline, the minute's start for a bucket — and it is what lets
// activeTicking tell a covered window from freshly-seeded history.
func counterRate(counterSamples []*Sample, playersConfirmed bool, windowStart time.Time) (tps float64, span time.Duration, ok bool) {
	first, last := counterSamples[0], counterSamples[len(counterSamples)-1]
	fullSpan := last.At.Sub(first.At)
	delta := last.TickCount - first.TickCount
	if fullSpan <= 0 || delta < 0 {
		// Non-positive span (clock skew) or a negative delta (world reload /
		// container recreation) — neither is a rate we can honestly state.
		return 0, 0, false
	}
	if delta == 0 {
		tps, zok := honestZeroDelta(playersConfirmed)
		if !zok {
			return 0, 0, false
		}
		// fullSpan, NOT an active span: nothing ticked here, so there are no
		// active steps to sum, and what the caller gets is the plain
		// contiguous window ending at the newest reading. The panel depends
		// on that: tps == 0 with a nonzero span is producible ONLY on this
		// branch (every step the path below counts advanced by at least one
		// tick, so it cannot return exactly 0.0 over a nonzero span), which
		// is what lets Dashboard.tsx caption this state "no ticks in the
		// last Ns" and every other state "across Ns of ticking". Return a
		// summed active span here and that caption turns into a lie about
		// the one server that is actually frozen.
		return tps, fullSpan, true
	}
	activeTicks, activeSpan := activeTicking(counterSamples, windowStart)
	if activeSpan <= 0 {
		// Reachable, and an honest refusal rather than a defensive guard: it
		// is the window whose ONLY advancing step is the one ticking resumed
		// in (activeTicking's rule 2) — or, on freshly-seeded history, whose
		// only advancing step is the unproven first one — so every second we
		// could divide by carries an unknown amount of parked time. One more
		// poll produces a clean step and a real number; until then the caller
		// shows its "gathering samples" state, which is the truth.
		return 0, 0, false
	}
	rate := float64(activeTicks) / activeSpan.Seconds()
	target := counterTarget(counterSamples)
	switch {
	case rate > target*overshootTolerance:
		return 0, 0, false
	case rate > target:
		return target, activeSpan, true
	}
	return rate, activeSpan, true
}

// HeadlineTPS computes the panel tile's headline tick rate over the trailing
// window ending at now, from the same raw material as aggregateMinute
// (buckets.go): every reading counts off the world tick counter's delta
// across the window, divided by the REAL seconds it took, never a mean of
// per-poll ratios — a mean of ratios is not a ratio, and it drifts the moment
// polls land unevenly. A zero delta ACROSS THE WHOLE WINDOW is only ever
// reported as a real tps=0.0 when a sample in the window confirms someone was
// online (honestZeroDelta above) — otherwise it is the tick loop's own
// pause-when-empty state, and ok comes back false.
//
// A window where a player leaves, or joins, PARTWAY through — or both, at
// different points — is a different case, handled by counterRate/
// activeTicking above: the whole-window delta is real and nonzero (ticking
// happened for part of it), so honestZeroDelta's branch never fires, but
// dividing that real delta by a span that also counts any paused stretch
// (leading, trailing, or in the middle) understates the rate for as long as
// that stretch lasted. counterRate measures over the steps the world provably
// ticked through instead — see its own doc for why.
//
// Cores that report their own TPS (TPSSourceCore — Paper's /tps, Forge/
// NeoForge's `<loader> tps`) have no counter to subtract, so their
// contribution is the mean of what they each said — the same accommodation
// aggregateMinute makes for a core-reported bucket. The threshold differs,
// though: aggregateMinute accepts even a single core reading in its fixed
// one-minute window (a lone self-reported value is still real data for that
// minute), while a headline needs at least two (coreN>=2 below) so `actual`
// describes a real measured span rather than a single instant.
//
// Also note a real imprecision this branch does NOT try to hide: `actual`
// here is the span between OUR polls of the core, not the core's own
// internal averaging window (e.g. Paper's /tps prints means over its own
// fixed 1m/5m/15m windows) — so a core-sourced headline would be describing
// the core's last full minute while `actual` says 10 seconds. Sample carries
// no field today that would let a caller tell "our poll cadence" apart from
// "the core's own reporting window", so this mismatch is left visible here
// rather than silently swallowed; the panel's answer (Task 9) is to print no
// window caption at all for a core-sourced headline.
//
// actual is the time the number was MEASURED OVER, and it is returned even
// when it is shorter than window. On the counter path it is the sum of the
// steps the world provably ticked through (counterRate/activeTicking) — so
// it is a quantity of ticking inside the window, NOT a contiguous stretch
// ending at now: a window holding a 20s pause between two 20s active
// stretches returns 20s (the stretch BEFORE the pause — the rejoin's own
// step is part-paused and excluded with it, so what survives is the earlier
// stretch, not the later one), and a window whose ticking stopped 30 seconds
// ago still returns the 30s it ticked for before that. Only on the core path
// — and on counterRate's honestZeroDelta branch, where nothing ticked at all
// — is it a plain contiguous interval. This distinction is the caller's
// problem to LABEL, not to ignore: "last 60s" over 20 seconds of data is a
// small lie that makes a lagging server look briefly fine, and "last 20s"
// over 20 non-adjacent seconds is a different small lie about continuity —
// which is why the tile says "across 20s of ticking" and not "last 20s",
// except on that zero branch, where it says "no ticks in the last 20s"
// (web/components/Dashboard.tsx).
//
// ok is false whenever fewer than two counter readings (and fewer than two
// core readings) fall in the window: a single point spans no interval, and
// any number derived from it would be fabricated, not measured. Two or more
// readings can still come back false — that is not an oversight but the same
// rule applied further in: a window with no step the world provably ticked
// through has nothing to divide (counterRate's activeSpan branch, reachable
// both on a lone resuming step and on freshly-seeded history), and a window
// whose counter never moved is only a real 0.0 when a player was confirmed
// online for part of it (honestZeroDelta).
func HeadlineTPS(series []Sample, window time.Duration, now time.Time) (tps float64, actual time.Duration, ok bool) {
	cutoff := now.Add(-window)
	var counterSamples []*Sample    // in-window TickCountLive readings, chronological
	var coreFirst, coreLast *Sample // oldest/newest TPSSourceCore reading in range
	var coreSum float64
	var coreN int
	var playersConfirmed bool // any in-window sample where `list` actually answered with players > 0
	for i := range series {
		s := &series[i]
		if s.At.Before(cutoff) || s.At.After(now) {
			continue // outside the window: must not extend actual or feed the delta
		}
		if s.PlayersLive && s.Players > 0 {
			playersConfirmed = true
		}
		switch {
		case s.TickCountLive:
			counterSamples = append(counterSamples, s)
		case s.TPSSource == TPSSourceCore:
			if coreFirst == nil {
				coreFirst = s
			}
			coreLast = s
			coreSum += s.TPS
			coreN++
		}
	}

	if len(counterSamples) >= 2 {
		return counterRate(counterSamples, playersConfirmed, cutoff)
	}

	if coreN >= 2 {
		span := coreLast.At.Sub(coreFirst.At)
		if span <= 0 {
			return 0, 0, false
		}
		return coreSum / float64(coreN), span, true
	}

	return 0, 0, false
}
