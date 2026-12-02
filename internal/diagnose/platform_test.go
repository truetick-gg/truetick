package diagnose

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
)

// noGC and noHeap are the fixtures used by every test below that isn't
// exercising GC or heap behavior specifically: both report "not available",
// matching how a server with no exporter wired actually answers.
func noGC(context.Context, string) (serverstats.GCReading, error) {
	return serverstats.GCReading{}, errors.New("no exporter")
}

func noHeap(context.Context, string) (uint64, uint64, error) {
	return 0, 0, errors.New("no exporter")
}

// TestPlatformMeasuresDeltaNotLifetime: nr_throttled is cumulative since the
// container started. A server up for a week that only throttled in the last
// hour reads as clean over its lifetime — so the probe must diff two readings
// over its own window, and report THAT.
func TestPlatformMeasuresDeltaNotLifetime(t *testing.T) {
	readings := []lifecycle.ContainerStats{
		{Throttle: lifecycle.Throttling{ThrottledPeriods: 1000, Periods: 100000, Known: true}},
		{Throttle: lifecycle.Throttling{ThrottledPeriods: 1050, Periods: 100100, Known: true}},
	}
	i := 0
	stats := func(context.Context, string) (lifecycle.ContainerStats, error) {
		st := readings[i]
		i++
		return st, nil
	}
	p := NewPlatformProbe(stats, noGC, noHeap, 0, time.Now).Measure(context.Background(), "mc_s1", "", 6.5)
	if !p.Measured() {
		t.Fatalf("block absent: %q", p.Absent)
	}
	pct, ok := p.ThrottledPct()
	if !ok {
		t.Fatal("ThrottledPct not ok on two good readings")
	}
	// 50 throttled of 100 periods over the window = 50%, NOT 1050/100100 = 1%.
	if math.Abs(pct-50) > 1e-9 {
		t.Fatalf("throttled = %v%%, want 50%% (the window), not the lifetime figure", pct)
	}
}

// TestPlatformUnknownThrottlingIsAbsentNotZero: a container with no CPU quota
// reports Known=false. The block must say so, not report a clean 0%.
func TestPlatformUnknownThrottlingIsAbsentNotZero(t *testing.T) {
	stats := func(context.Context, string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{Throttle: lifecycle.Throttling{Known: false}}, nil
	}
	p := NewPlatformProbe(stats, noGC, noHeap, 0, time.Now).Measure(context.Background(), "mc_s1", "", 6.5)
	if _, ok := p.ThrottledPct(); ok {
		t.Fatal("ThrottledPct ok on an unknown reading — an unmeasured alibi")
	}
}

// TestPlatformStatsErrorGivesReasonNotSilence: when the probe cannot read at
// all, the block must carry the reason the owner will be shown.
func TestPlatformStatsErrorGivesReasonNotSilence(t *testing.T) {
	stats := func(context.Context, string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{}, errors.New("no such container")
	}
	p := NewPlatformProbe(stats, noGC, noHeap, 0, time.Now).Measure(context.Background(), "mc_s1", "", 6.5)
	if p.Measured() {
		t.Fatal("block reported as measured after a failed read")
	}
	if p.Absent == "" {
		t.Fatal("absent block carries no reason — the owner would see a blank")
	}
}

// TestPlatformThrottleCounterResetIsUnknownNotFabricated: if the cgroup
// counters reset between the two reads (e.g. the container restarted
// mid-window) while both readings still say Known=true, an unguarded
// unsigned subtraction underflows into a huge value instead of erroring.
// Periods would then almost certainly be nonzero, and ThrottledPct would
// report a fabricated, meaningless percentage instead of closing. The probe
// must detect the reset (second < first) and treat it the same as an
// unknown reading.
func TestPlatformThrottleCounterResetIsUnknownNotFabricated(t *testing.T) {
	readings := []lifecycle.ContainerStats{
		{Throttle: lifecycle.Throttling{ThrottledPeriods: 1050, Periods: 100100, Known: true}},
		{Throttle: lifecycle.Throttling{ThrottledPeriods: 5, Periods: 200, Known: true}}, // counters reset mid-window
	}
	i := 0
	stats := func(context.Context, string) (lifecycle.ContainerStats, error) {
		st := readings[i]
		i++
		return st, nil
	}
	p := NewPlatformProbe(stats, noGC, noHeap, 0, time.Now).Measure(context.Background(), "mc_s1", "", 6.5)
	if !p.Measured() {
		t.Fatalf("block absent: %q", p.Absent)
	}
	if pct, ok := p.ThrottledPct(); ok {
		t.Fatalf("ThrottledPct ok after a counter reset — fabricated percentage %v%% from an underflowed subtraction", pct)
	}
}

// TestPlatformHeapPopulatedOnSuccess: a successful heap read must land in
// HeapUsedBytes/HeapMaxBytes and report ok via Heap().
func TestPlatformHeapPopulatedOnSuccess(t *testing.T) {
	stats := func(context.Context, string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{}, nil
	}
	heap := func(context.Context, string) (uint64, uint64, error) {
		return 512 << 20, 2 << 30, nil
	}
	p := NewPlatformProbe(stats, noGC, heap, 0, time.Now).Measure(context.Background(), "mc_s1", "http://x/metrics", 6.5)
	used, max, ok := p.Heap()
	if !ok {
		t.Fatal("Heap() not ok after a successful read")
	}
	if used != 512<<20 || max != 2<<30 {
		t.Fatalf("Heap() = (%d, %d), want (%d, %d)", used, max, 512<<20, 2<<30)
	}
}

// TestPlatformHeapUnavailableDoesNotFabricateZero: when the heap exporter
// cannot be read, HeapUsedBytes/HeapMaxBytes must stay at their zero value
// AND Heap()'s ok must say so — Platform.Measured() can still be true (a
// heap failure does not invalidate throttle/GC data that did succeed), so a
// caller has no way to tell "0 bytes used" from "not read" except via
// Heap()'s ok. This is the defect Important-1 named: a future caller
// reading HeapUsedBytes under a "measured" banner must not see a
// fabricated zero.
func TestPlatformHeapUnavailableDoesNotFabricateZero(t *testing.T) {
	stats := func(context.Context, string) (lifecycle.ContainerStats, error) {
		return lifecycle.ContainerStats{}, nil
	}
	p := NewPlatformProbe(stats, noGC, noHeap, 0, time.Now).Measure(context.Background(), "mc_s1", "", 6.5)
	if !p.Measured() {
		t.Fatalf("block absent: %q — a heap failure alone must not sink the whole block", p.Absent)
	}
	if p.HeapUsedBytes != 0 || p.HeapMaxBytes != 0 {
		t.Fatalf("HeapUsedBytes/HeapMaxBytes nonzero on a failed read: %d/%d", p.HeapUsedBytes, p.HeapMaxBytes)
	}
	if _, _, ok := p.Heap(); ok {
		t.Fatal("Heap() ok after a failed exporter read — an unmeasured alibi")
	}
}

// steppingClock returns a now() that answers t0 on its first call and
// advances by step on every call after — enough to give Measure a
// deterministic, nonzero WindowSeconds without a real sleep, which
// GCWallPct needs (it divides by the window).
func steppingClock(t0 time.Time, step time.Duration) func() time.Time {
	n := -1
	return func() time.Time {
		n++
		return t0.Add(time.Duration(n) * step)
	}
}

// gcPair returns a GCFunc that answers first, then second — the two ends of
// one probe window.
func gcPair(first, second serverstats.GCReading) GCFunc {
	i := 0
	return func(context.Context, string) (serverstats.GCReading, error) {
		r := first
		if i > 0 {
			r = second
		}
		i++
		return r, nil
	}
}

func okStats(context.Context, string) (lifecycle.ContainerStats, error) {
	return lifecycle.ContainerStats{}, nil
}

// TestPlatformGCDeltaMeasuresOverWindow is the positive half of the two
// tests below: two good, monotonically increasing GC readings must still
// produce a measured percentage. Without it, a guard that simply closed
// gcOk forever would pass the reset tests and break the feature.
func TestPlatformGCDeltaMeasuresOverWindow(t *testing.T) {
	gc := gcPair(
		serverstats.GCReading{Seconds: 10.00, Count: 500, Ok: true},
		serverstats.GCReading{Seconds: 10.25, Count: 505, Ok: true},
	)
	now := steppingClock(time.Date(2026, 8, 30, 15, 4, 0, 0, time.UTC), 5*time.Second)
	p := NewPlatformProbe(okStats, gc, noHeap, 0, now).Measure(context.Background(), "mc_s1", "http://x/metrics", 6.5)
	pct, ok := p.GCWallPct()
	if !ok {
		t.Fatal("GCWallPct not ok on two good, increasing readings")
	}
	// 0.25s of GC over a 5s window = 5%.
	if math.Abs(pct-5) > 1e-9 {
		t.Fatalf("GCWallPct = %v%%, want 5%%", pct)
	}
}

// TestPlatformGCCounterResetIsUnknownNotFabricated is the exact mirror of
// TestPlatformThrottleCounterResetIsUnknownNotFabricated, for the OTHER
// cumulative counter in this block. jvm_gc_collection_seconds_sum is
// cumulative for the lifetime of the JVM, so a container restart inside the
// probe's own window resets it — and both reads can still succeed and
// report Ok=true, one on each side of the restart.
//
// This combination is not exotic: the auto-snapshot fires ON a dip
// (internal/diagnose/auto.go), and a watchdog crash-loop is one of the
// dips it exists to catch — a restart mid-window is likeliest exactly when
// the probe is working. Unguarded, GCSeconds goes NEGATIVE (float, so no
// underflow — just a wrong number wearing a "measured" banner) and the
// panel renders "GC pause -24000.0% of wall time (JVM GC exporter, over
// 5s, ...)" to the owner.
func TestPlatformGCCounterResetIsUnknownNotFabricated(t *testing.T) {
	// Count deliberately goes UP across the restart while Seconds goes DOWN,
	// so ONLY the Seconds half of the guard can catch this one. That is not a
	// contrived shape: the old JVM had been up for days accumulating a few
	// hundred long old-gen pauses (1200s over 500 collections), and the fresh
	// one in a crash-loop rips through hundreds of sub-millisecond young
	// collections in seconds (4s over 600). Written the obvious way — both
	// counters reset to near-zero — this test passed with the Seconds check
	// deleted, because the Count check alone caught it: green for the wrong
	// reason, proven by mutation.
	gc := gcPair(
		serverstats.GCReading{Seconds: 1200.0, Count: 500, Ok: true},
		serverstats.GCReading{Seconds: 4.0, Count: 600, Ok: true}, // JVM restarted mid-window
	)
	now := steppingClock(time.Date(2026, 8, 30, 15, 4, 0, 0, time.UTC), 5*time.Second)
	p := NewPlatformProbe(okStats, gc, noHeap, 0, now).Measure(context.Background(), "mc_s1", "http://x/metrics", 6.5)
	if !p.Measured() {
		t.Fatalf("block absent: %q — a GC reset alone must not sink the whole block", p.Absent)
	}
	if pct, ok := p.GCWallPct(); ok {
		t.Fatalf("GCWallPct ok after a GC counter reset — fabricated %v%% from a negative delta", pct)
	}
}

// TestPlatformGCCountResetIsUnknownEvenWhenSecondsRose covers the second
// half of the guard independently: the collection COUNT going backwards is
// its own tell that the two readings do not describe the same JVM, and it
// can happen while the seconds sum still reads higher (a fresh JVM that has
// already spent more wall time in GC than the byte-identical field on the
// old one, or an exporter re-scraped against a different process). Split
// from the test above so a guard that checks only Seconds fails HERE, and
// one that checks only Count fails THERE — neither half can pass on the
// other's evidence.
func TestPlatformGCCountResetIsUnknownEvenWhenSecondsRose(t *testing.T) {
	gc := gcPair(
		serverstats.GCReading{Seconds: 10.0, Count: 500, Ok: true},
		serverstats.GCReading{Seconds: 10.25, Count: 4, Ok: true}, // seconds up, count reset
	)
	now := steppingClock(time.Date(2026, 8, 30, 15, 4, 0, 0, time.UTC), 5*time.Second)
	p := NewPlatformProbe(okStats, gc, noHeap, 0, now).Measure(context.Background(), "mc_s1", "http://x/metrics", 6.5)
	if pct, ok := p.GCWallPct(); ok {
		t.Fatalf("GCWallPct ok = true (%v%%) with the GC collection count going backwards — the two readings are not the same JVM", pct)
	}
}
