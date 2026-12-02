package metrics

import (
	"testing"
	"time"
)

func TestSuccessRateMixedOutcomes(t *testing.T) {
	r := New()
	r.RecordWake("s1", 100*time.Millisecond, OutcomeJoined)
	r.RecordWake("s1", 200*time.Millisecond, OutcomeJoined)
	r.RecordWake("s1", 0, OutcomeClientTimeout)
	r.RecordWake("s1", 0, OutcomeStartFail)
	if got := r.SuccessRate(); got != 0.5 {
		t.Fatalf("success rate = %v, want 0.5", got)
	}
}

func TestPercentiles(t *testing.T) {
	r := New()
	for _, ms := range []int{100, 200, 300, 400, 500, 600, 700, 800, 900, 1000} {
		r.RecordWake("s1", time.Duration(ms)*time.Millisecond, OutcomeJoined)
	}
	p50, p95 := r.Percentiles()
	if p50 < 500*time.Millisecond || p50 > 600*time.Millisecond {
		t.Fatalf("p50 out of range: %v", p50)
	}
	if p95 < 900*time.Millisecond {
		t.Fatalf("p95 too low: %v", p95)
	}
	if r.SuccessRate() != 1.0 {
		t.Fatalf("success rate = %v", r.SuccessRate())
	}
}
