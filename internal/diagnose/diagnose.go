// Package diagnose answers the first question an owner asks when their
// server lags: "is this you?" The Platform block below is the part of that
// answer that applies to the whole fleet, independent of core or version —
// CPU throttling and JVM GC pauses come from the container and the JVM, not
// from any particular server core.
package diagnose

import "time"

// Block is what every measurement block embeds. Absent != "" means the block
// carries no measurement, and says why — a probe that failed must not fall
// back to reporting zeros, because a zero reads as "measured and clean."
type Block struct {
	MeasuredAt time.Time
	Absent     string
}

// Measured reports whether this block carries a real reading. It is not
// simply "Absent is empty": the zero value of a Block (and, by extension,
// any struct that embeds one and was never populated) has an empty Absent
// too, because nothing ever set it. Requiring a non-zero MeasuredAt closes
// that gap — a Snapshot built before its Content lands must not claim to
// have measured content it never looked at.
func (b Block) Measured() bool { return !b.MeasuredAt.IsZero() && b.Absent == "" }

// Platform is the "is this us" block. Every field on it comes from the
// container runtime or the JVM — nothing here depends on which server core
// or Minecraft version is running, so it applies to the whole fleet.
type Platform struct {
	Block
	WindowSeconds    float64 // the window the deltas below were measured over
	ThrottledPeriods uint64  // delta over WindowSeconds
	Periods          uint64  // delta over WindowSeconds
	GCSeconds        float64 // delta over WindowSeconds
	CPUQuotaCores    float64
	HeapUsedBytes    uint64
	HeapMaxBytes     uint64

	// gcOk records whether GCSeconds is a real diff of two successful,
	// complete GC readings. It has to be tracked separately from GCSeconds
	// itself: a window with genuinely zero GC activity and a window whose
	// GC reads failed both leave GCSeconds at 0, and only one of those is
	// safe to report as "0% GC."
	gcOk bool

	// heapOk records whether HeapUsedBytes/HeapMaxBytes are a real exporter
	// reading. Same reasoning as gcOk: a JVM that has genuinely used 0 bytes
	// and an exporter that could not be reached both leave these fields at
	// their zero value, and Measured()==true (set once the throttle/GC
	// portion of the block succeeds) must not let that zero be read as a
	// measurement — a future caller reading HeapUsedBytes under a "measured"
	// banner would show an owner a fabricated "0 bytes used."
	heapOk bool
}

// NewMeasuredPlatform builds a MEASURED Platform block from values that
// already arrived from elsewhere — specifically, internal/cluster/remote.go's
// mapDiagnostic, reconstructing a Platform from an agent's wire response
// (Task 8b, ruling R21). It is the one sanctioned way to set gcOk/heapOk from
// outside this package: PlatformProbe.Measure remains the only path that
// DERIVES these numbers from real container/exporter readings — this
// constructor's job is narrower, carrying an already-derived measurement
// across a process boundary without losing the two gates GCWallPct/Heap
// need, which a struct literal in another package cannot set (gcOk/heapOk
// are unexported on purpose — see the Platform doc comment above).
//
// gcOk/heapOk are taken as explicit, independent bool arguments rather than
// inferred from gcSeconds/heapUsedBytes/heapMaxBytes being nonzero: the wire
// already carries the ok/not-ok distinction as separate optional fields (a
// nil pointer means "not measured"), and threading that straight through as
// bools preserves PlatformProbe.Measure's own contract — a window with
// genuinely zero GC activity and a window whose GC read failed must stay
// distinguishable, and this constructor must not quietly collapse that just
// because the caller lives in a different package.
//
// cpuQuotaCores gets NO ok-gate, unlike gcOk/heapOk: PlatformProbe.Measure
// sets Platform.CPUQuotaCores unconditionally from the quotaCores argument
// it is handed (provisioning config, not a reading) — it is known whenever
// Measure succeeded at all, so there is no "measured but unknown" state for
// this field to distinguish. Added R23 (Task 8c review): Task 8b's original
// signature omitted it entirely, so mapDiagnostic reconstructed every
// remote-node Platform with CPUQuotaCores silently 0 under a Measured()==
// true block — the third instance in this slice of a Platform field with no
// wire representation and no explicit "intentionally dropped" marker (heap
// fields Task 6, LoadedChunks Task 7). See TestPlatformFieldsAreAccountedForOnTheWire
// (diagnose_test.go) for the class-level gate this incident motivated.
//
// block.MeasuredAt must be non-zero for the result to read as measured
// (Block.Measured()) — this constructor does not set it for the caller.
func NewMeasuredPlatform(block Block, windowSeconds float64,
	throttledPeriods, periods uint64,
	gcSeconds float64, gcOk bool,
	cpuQuotaCores float64,
	heapUsedBytes, heapMaxBytes uint64, heapOk bool,
) Platform {
	return Platform{
		Block:            block,
		WindowSeconds:    windowSeconds,
		ThrottledPeriods: throttledPeriods,
		Periods:          periods,
		GCSeconds:        gcSeconds,
		gcOk:             gcOk,
		CPUQuotaCores:    cpuQuotaCores,
		HeapUsedBytes:    heapUsedBytes,
		HeapMaxBytes:     heapMaxBytes,
		heapOk:           heapOk,
	}
}

// Heap returns the heap used/max bytes gathered for this window, and
// whether that reading succeeded. ok=false means usedBytes and maxBytes are
// both the zero value because the exporter could not be read (or answered
// incompletely) — not because heap usage was actually zero. Mirrors
// ThrottledPct/GCWallPct's raw-value-plus-ok shape; heap is reported as the
// two raw gauges rather than a ratio because that is what the exporter
// gives and what a consumer (e.g. the wire snapshot) needs to distinguish
// "used" from "capacity."
func (p Platform) Heap() (usedBytes, maxBytes uint64, ok bool) {
	return p.HeapUsedBytes, p.HeapMaxBytes, p.heapOk
}

// ThrottledPct is the share of CFS periods that were throttled over the
// window. ok=false when there is nothing to divide by, or a reading was
// Known=false — an unknown throttling state must not be read as a clean 0%.
func (p Platform) ThrottledPct() (pct float64, ok bool) {
	if p.Periods == 0 {
		return 0, false
	}
	return float64(p.ThrottledPeriods) / float64(p.Periods) * 100, true
}

// GCWallPct is the share of wall time spent in GC over the window. ok=false
// when the window is zero or GC could not be read (fully) on either side.
func (p Platform) GCWallPct() (pct float64, ok bool) {
	if p.WindowSeconds == 0 || !p.gcOk {
		return 0, false
	}
	return p.GCSeconds / p.WindowSeconds * 100, true
}

// Content (the per-core-family block: entity counts, mob caps, and whatever
// else explains a lag that Platform cleared) is defined in content.go —
// Task 7's fill-in of what used to be a stub here.

// Snapshot is the full "is this us" answer for one server at one point in
// time: identity, the platform block (this task), and the content block
// (Task 7).
type Snapshot struct {
	ServerID  string
	NodeID    string
	CoreType  string
	MCVersion string

	Kind  string
	Depth string

	Platform Platform
	Content  Content
}
