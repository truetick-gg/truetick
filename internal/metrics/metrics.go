package metrics

import (
	"sort"
	"sync"
	"time"
)

// Outcome classifies the result of a wake attempt.
type Outcome string

const (
	OutcomeJoined        Outcome = "joined"
	OutcomeClientTimeout Outcome = "client_timeout"
	OutcomeStartFail     Outcome = "start_fail"
)

// Recorder collects wake-time samples and outcome counts.
// All methods are safe for concurrent use.
type Recorder struct {
	mu       sync.Mutex
	waits    []time.Duration  // durations for OutcomeJoined only
	outcomes map[Outcome]int
}

// New returns an empty Recorder.
func New() *Recorder {
	return &Recorder{outcomes: map[Outcome]int{}}
}

// RecordWake records one wake attempt. d is the time from dial to first byte
// back from the backend; it is only stored when o == OutcomeJoined.
func (r *Recorder) RecordWake(_ string, d time.Duration, o Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if o == OutcomeJoined {
		r.waits = append(r.waits, d)
	}
	r.outcomes[o]++
}

// Percentiles returns the p50 and p95 wake durations across all successful
// (OutcomeJoined) samples. Returns (0, 0) when no samples exist.
func (r *Recorder) Percentiles() (p50, p95 time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.waits) == 0 {
		return 0, 0
	}
	s := append([]time.Duration(nil), r.waits...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	n := len(s)
	return s[(50*(n-1))/100], s[(95*(n-1))/100]
}

// SuccessRate returns the fraction of recorded attempts that resulted in
// OutcomeJoined. Returns 0 when no attempts have been recorded.
func (r *Recorder) SuccessRate() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := 0
	for _, c := range r.outcomes {
		total += c
	}
	if total == 0 {
		return 0
	}
	return float64(r.outcomes[OutcomeJoined]) / float64(total)
}
