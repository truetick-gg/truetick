package diagnose

import (
	"context"
	"fmt"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
)

// StatsFunc reads a point-in-time container resource snapshot. It is the
// same shape as the engine's stats reader (Task 2) so a probe can be wired
// directly to it in production and swapped for a fixture in tests.
type StatsFunc func(ctx context.Context, container string) (lifecycle.ContainerStats, error)

// GCFunc reads the cumulative JVM GC totals from a container's exporter
// endpoint. This is diagnose's own named type — structurally identical to
// serverstats.GCFunc (Task 3), but a distinct type, so wiring one into a
// PlatformProbe at the call site needs an explicit conversion:
// diagnose.GCFunc(serverstats.HTTPGCSource(timeout)).
type GCFunc func(ctx context.Context, url string) (serverstats.GCReading, error)

// HeapFunc reads the JVM heap gauges (used, max, in bytes) from a
// container's exporter endpoint — the same :9404 endpoint GCFunc reads, per
// serverstats.HTTPGCSource's own doc comment. Same shape as
// serverstats.HeapFunc (Task 3) but, like GCFunc above, a distinct named
// type: wiring serverstats.HTTPHeapSource in at the call site needs an
// explicit conversion, diagnose.HeapFunc(serverstats.HTTPHeapSource(timeout)).
//
// Unlike CPU throttling and GC, heap usage is a live gauge, not a
// cumulative counter — Measure takes one reading of it, not a delta of two.
type HeapFunc func(ctx context.Context, url string) (usedBytes, maxBytes uint64, err error)

// PlatformProbe measures the "is this us" block for one server: CPU
// throttling and JVM GC pauses, both diffed over the probe's own window
// rather than read as lifetime cumulative counters (see package doc), plus
// a live JVM heap reading.
type PlatformProbe struct {
	stats  StatsFunc
	gc     GCFunc
	heap   HeapFunc
	window time.Duration
	now    func() time.Time
}

// NewPlatformProbe builds a PlatformProbe. window is how long the probe
// waits between its two readings; now is the clock it uses both to time
// that wait and to stamp the result (tests pass window=0 and time.Now so
// the probe returns immediately).
func NewPlatformProbe(stats StatsFunc, gc GCFunc, heap HeapFunc, window time.Duration, now func() time.Time) *PlatformProbe {
	return &PlatformProbe{stats: stats, gc: gc, heap: heap, window: window, now: now}
}

// Measure takes two readings of container and heapURL, window apart, and
// reports the delta between them: throttled periods, total periods, and GC
// seconds, all over the actual elapsed time (not the requested window,
// which is nominal). quotaCores is carried through unchanged — it comes
// from provisioning config, not from a reading.
//
// A failed stats read is fatal to the whole block: Measure returns an
// absent Platform naming the reason. A failed (or incomplete) GC read is
// not fatal — the GC portion of the block is simply left at zero with its
// ok-gate closed, same as an unmeasured throttle reading.
func (p *PlatformProbe) Measure(ctx context.Context, container, heapURL string, quotaCores float64) Platform {
	start := p.now()

	first, err := p.stats(ctx, container)
	if err != nil {
		return Platform{Block: Block{Absent: fmt.Sprintf("could not read container stats: %v", err)}}
	}
	firstGC, firstGCErr := p.gc(ctx, heapURL)

	if p.window > 0 {
		select {
		case <-ctx.Done():
			return Platform{Block: Block{Absent: fmt.Sprintf("could not read container stats: %v", ctx.Err())}}
		case <-time.After(p.window):
		}
	}

	second, err := p.stats(ctx, container)
	if err != nil {
		return Platform{Block: Block{Absent: fmt.Sprintf("could not read container stats: %v", err)}}
	}
	secondGC, secondGCErr := p.gc(ctx, heapURL)
	// Heap is a live gauge, not a cumulative counter: one reading, taken
	// alongside the second stats/GC reads since that is temporally closest
	// to MeasuredAt, not diffed against a first reading.
	heapUsed, heapMax, heapErr := p.heap(ctx, heapURL)

	now := p.now()

	plat := Platform{
		Block:         Block{MeasuredAt: now},
		WindowSeconds: now.Sub(start).Seconds(),
		CPUQuotaCores: quotaCores,
	}

	// Known=false on either side means that reading carried no periods at
	// all (an unmeasured alibi, not a clean one) — leave the delta at its
	// zero value so ThrottledPct's Periods==0 gate closes it, rather than
	// diffing numbers that don't both describe the same quota state.
	//
	// The second pair of comparisons guards against a counter reset between
	// the two reads (e.g. the container restarted mid-window): both fields
	// are unsigned, so second-first would underflow into a huge value
	// instead of erroring, and Periods would almost certainly end up
	// nonzero — ThrottledPct would then report ok=true with a fabricated,
	// meaningless percentage instead of closing.
	if first.Throttle.Known && second.Throttle.Known &&
		second.Throttle.Periods >= first.Throttle.Periods &&
		second.Throttle.ThrottledPeriods >= first.Throttle.ThrottledPeriods {
		plat.ThrottledPeriods = second.Throttle.ThrottledPeriods - first.Throttle.ThrottledPeriods
		plat.Periods = second.Throttle.Periods - first.Throttle.Periods
	}

	// The same two-part gate the throttle delta above gets, for the OTHER
	// cumulative counter in this block. jvm_gc_collection_seconds_{sum,count}
	// count for the lifetime of the JVM, so a container restart inside the
	// probe's own window resets them — and both reads can still succeed with
	// Ok=true, one on each side of the restart. Seconds is a float, so it
	// does not underflow the way the unsigned throttle counters do; it just
	// goes NEGATIVE, which is worse, because gcOk would still be true and
	// GCWallPct would hand a caller a confidently wrong percentage. The
	// panel renders that verbatim: "GC pause -24000.0% of wall time (JVM GC
	// exporter, over 5s, ...)".
	//
	// Requiring BOTH counters to be monotonic, not just Seconds: the
	// collection count going backwards is its own proof that the two
	// readings do not describe the same JVM, and it can move backwards while
	// the seconds sum happens to read higher. Either tell closes the gate —
	// same as an unmeasured reading, never a fabricated one.
	if firstGCErr == nil && secondGCErr == nil && firstGC.Ok && secondGC.Ok &&
		secondGC.Seconds >= firstGC.Seconds && secondGC.Count >= firstGC.Count {
		plat.GCSeconds = secondGC.Seconds - firstGC.Seconds
		plat.gcOk = true
	}

	if heapErr == nil {
		plat.HeapUsedBytes = heapUsed
		plat.HeapMaxBytes = heapMax
		plat.heapOk = true
	}

	return plat
}
