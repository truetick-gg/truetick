package diagnose

import (
	"testing"
	"time"
)

// TestNewMeasuredPlatformRoundTripsGCAndHeapOk is Task 8b's R21 regression:
// before NewMeasuredPlatform existed, a Platform reconstructed by another
// package (internal/cluster/remote.go's mapDiagnostic) could never set the
// private gcOk/heapOk gates, so GCWallPct()/Heap() always answered
// ok=false even when the caller had real measured values in hand. The
// constructor is the one sanctioned way to carry a real measurement across
// that boundary.
func TestNewMeasuredPlatformRoundTripsGCAndHeapOk(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	p := NewMeasuredPlatform(
		Block{MeasuredAt: now},
		10.0,      // windowSeconds
		125, 1000, // throttledPeriods, periods
		0.325, true, // gcSeconds, gcOk
		6.5,                                 // cpuQuotaCores
		512*1024*1024, 2048*1024*1024, true, // heapUsed, heapMax, heapOk
	)

	if !p.Measured() {
		t.Fatal("Measured() = false, want true — block.MeasuredAt was set")
	}
	if pct, ok := p.ThrottledPct(); !ok || pct != 12.5 {
		t.Fatalf("ThrottledPct = (%v, %v), want (12.5, true)", pct, ok)
	}
	pct, ok := p.GCWallPct()
	if !ok {
		t.Fatal("GCWallPct ok = false, want true — gcOk=true was passed in")
	}
	if pct != 3.25 {
		t.Fatalf("GCWallPct = %v, want 3.25", pct)
	}
	used, max, ok := p.Heap()
	if !ok {
		t.Fatal("Heap ok = false, want true — heapOk=true was passed in")
	}
	if used != 512*1024*1024 || max != 2048*1024*1024 {
		t.Fatalf("Heap = (%d, %d), want (%d, %d)", used, max, uint64(512*1024*1024), uint64(2048*1024*1024))
	}
	if p.CPUQuotaCores != 6.5 {
		t.Fatalf("CPUQuotaCores = %v, want 6.5", p.CPUQuotaCores)
	}
}

// TestNewMeasuredPlatformCPUQuotaCoresHasNoOkGate is Task 8c's R23 fix:
// CPUQuotaCores comes from provisioning config, not from a reading —
// PlatformProbe.Measure itself sets it unconditionally, with no ok-bit
// (diagnose.go's Platform doc comment). NewMeasuredPlatform must carry it
// straight through with no gate of its own, unlike gcOk/heapOk — a caller
// that successfully measured at all always knows this value.
func TestNewMeasuredPlatformCPUQuotaCoresHasNoOkGate(t *testing.T) {
	p := NewMeasuredPlatform(
		Block{MeasuredAt: time.Unix(1_700_000_000, 0)},
		10.0,
		0, 0,
		0, false, // gcOk false — must not affect CPUQuotaCores at all
		2.0, // cpuQuotaCores
		0, 0, false,
	)
	if p.CPUQuotaCores != 2.0 {
		t.Fatalf("CPUQuotaCores = %v, want 2.0 — must round-trip regardless of gcOk/heapOk", p.CPUQuotaCores)
	}
}

// TestNewMeasuredPlatformGCOkFalseGatesGCWallPct: gcOk is an explicit,
// independent argument — passing gcOk=false must close GCWallPct's (and,
// separately, heapOk=false Heap's) gate even though gcSeconds carries a
// nonzero-looking value, exactly the same "0 could mean unmeasured OR
// genuinely clean" ambiguity PlatformProbe.Measure itself guards for its
// own two readings.
func TestNewMeasuredPlatformGCOkFalseGatesGCWallPct(t *testing.T) {
	p := NewMeasuredPlatform(
		Block{MeasuredAt: time.Unix(1_700_000_000, 0)},
		10.0,
		0, 0,
		1.5, false, // gcSeconds set, but gcOk=false
		6.5, // cpuQuotaCores
		0, 0, false,
	)
	if _, ok := p.GCWallPct(); ok {
		t.Fatal("GCWallPct ok = true, want false — gcOk was explicitly false")
	}
	if _, _, ok := p.Heap(); ok {
		t.Fatal("Heap ok = true, want false — heapOk was explicitly false")
	}
}
