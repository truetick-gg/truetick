package diagnose

import "testing"

// TestZeroBlockNotMeasured is R2's own regression test: the zero value of a
// Block has an empty Absent (nothing ever set it) as well as a zero
// MeasuredAt. Measured() must be false — a single-condition
// `Absent == ""` form would report the zero value as measured.
func TestZeroBlockNotMeasured(t *testing.T) {
	var b Block
	if b.Measured() {
		t.Fatal("zero-value Block reports Measured()==true")
	}
}

// TestZeroPlatformNotMeasured: a Platform built before Measure ever ran
// (e.g. a struct literal, or a slice element never assigned) must not claim
// to have measured throttling/GC/heap it never looked at.
func TestZeroPlatformNotMeasured(t *testing.T) {
	var p Platform
	if p.Measured() {
		t.Fatal("zero-value Platform reports Measured()==true")
	}
}

// TestZeroContentNotMeasured: the exact scenario R2 was written to close —
// a Snapshot built before ContentProbe.Measure (Task 7) fills in its
// Content must not report a fabricated entity/mob-cap census. Content{}'s
// Absent is empty for the same reason Block{}'s is: nothing ever set it.
func TestZeroContentNotMeasured(t *testing.T) {
	var c Content
	if c.Measured() {
		t.Fatal("zero-value Content reports Measured()==true — this is exactly what R2 exists to prevent")
	}
}
