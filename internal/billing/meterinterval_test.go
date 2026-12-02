package billing

import (
	"testing"
	"time"
)

// cost() converts the interval to whole seconds with integer division, so any
// interval under a second truncates to zero and every charge becomes zero: the
// sweep then takes the "nothing to charge" branch, logs nothing, and keeps
// pinging its dead-man-switch. 100% of metered revenue would vanish with every
// signal saying the biller is healthy (audit 2026-08-27).
//
// The config validator only required > 0, so "500ms" passed.
func TestCostIsZeroForSubSecondInterval(t *testing.T) {
	m := &Meter{cfg: MeterConfig{Interval: 500 * time.Millisecond, RateMicrosPerGBHour: 12_000}}
	if got := m.cost(4096); got != 0 {
		t.Fatalf("cost = %d; this test documents the truncation that makes the config gate necessary", got)
	}
}

// A non-multiple silently discards the remainder — "90500ms" bills 90 seconds.
func TestCostTruncatesNonMultipleInterval(t *testing.T) {
	whole := &Meter{cfg: MeterConfig{Interval: 90 * time.Second, RateMicrosPerGBHour: 12_000}}
	ragged := &Meter{cfg: MeterConfig{Interval: 90*time.Second + 500*time.Millisecond, RateMicrosPerGBHour: 12_000}}
	if whole.cost(4096) != ragged.cost(4096) {
		t.Fatalf("expected the fractional part to be discarded; whole=%d ragged=%d",
			whole.cost(4096), ragged.cost(4096))
	}
}

// The production interval must keep producing the documented per-tick charge.
// 4096 MB for 60s at 12000 µ$/GB·h = 4 GB * (1/60) h * 12000 = 800 µ$.
func TestCostAtProductionInterval(t *testing.T) {
	m := &Meter{cfg: MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: 12_000}}
	if got := m.cost(4096); got != 800 {
		t.Fatalf("cost = %d µ$, want 800", got)
	}
}
