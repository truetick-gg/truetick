package serverstats

import "sync"

// DipEvent is what one Observe call decided about a server's tick health.
type DipEvent int

const (
	DipNone      DipEvent = iota // state unchanged
	DipDown                      // just entered the dip state
	DipRecovered                 // just left it
)

// DipDetector owns the "is this server in a tick dip" state machine that used
// to live inside Alerter. It was moved out for one reason: Alerter.Observe
// returns early when webhookURL is empty, so every consumer downstream of it
// silently only served customers with Discord configured. The state machine
// itself is unchanged — one copy, two consumers (the Discord post and the
// auto-snapshot), because two copies of a threshold drift apart in silence.
type DipDetector struct {
	mu            sync.Mutex
	state         map[string]*dipState
	thresholdDown float64
	thresholdUp   float64
	needed        int
}

type dipState struct {
	low     int
	dipping bool
}

func NewDipDetector() *DipDetector {
	return &DipDetector{
		state:         map[string]*dipState{},
		thresholdDown: TPSAlarmThreshold,
		thresholdUp:   19,
		needed:        3,
	}
}

// Observe feeds one stored sample and reports what changed.
func (d *DipDetector) Observe(serverID string, s Sample) DipEvent {
	// TPSSourceUnspecified is the honest zero an agent node sends when it never
	// took a reading. Acting on it would diagnose a server that is fine.
	if s.TPSSource == TPSSourceUnspecified {
		return DipNone
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st, ok := d.state[serverID]
	if !ok {
		st = &dipState{}
		d.state[serverID] = st
	}
	if d.Low(s) {
		st.low++
		if st.low >= d.needed && !st.dipping {
			st.dipping = true
			st.low = 0
			return DipDown
		}
		return DipNone
	}
	st.low = 0
	// Reaching this branch already proves the core is not saying "lagging" —
	// that is half of "low" above. So recovery enforces both conditions with
	// one combined check, exactly as the Alerter does.
	if st.dipping && s.TPS >= d.thresholdUp {
		st.dipping = false
		return DipRecovered
	}
	return DipNone
}

// Low reports whether ONE sample counts as "not keeping up". Two independent
// tells, either sufficient: our own number crossing the threshold, or the
// core's own tick loop saying it cannot keep up. A server can hold 18.5 TPS
// and still print "lagging".
//
// Exported so a consumer can ask "is the sample in front of me low?" without
// keeping its own copy of the thresholds — which is the entire reason this
// type exists. Alerter needs exactly that for its cooldown re-post leg: the
// dipping flag alone says the server has not RECOVERED, which is a weaker
// claim than "this sample is bad", and posting the weaker one as the
// stronger one is what regressed when detection moved out of Alerter.
//
// TPSSourceUnspecified is never low: it is the honest zero an agent node
// sends when it never took a reading, and the TPS that rides along with it
// is 0 by construction. Observe has its own copy of this guard because it
// must return before touching any state at all, not merely score the sample
// as not-low.
func (d *DipDetector) Low(s Sample) bool {
	if s.TPSSource == TPSSourceUnspecified {
		return false
	}
	return s.TPS < d.thresholdDown || s.TickStatus == "lagging"
}

// Dipping reports whether serverID is currently inside a dip — i.e. it went
// down and has not since met the recovery condition. This is the latch
// Observe keeps so a persisting outage does not emit DipDown over and over;
// a consumer that wants to act while the latch is set (rather than only on
// the transition) reads it here instead of mirroring it.
func (d *DipDetector) Dipping(serverID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, ok := d.state[serverID]
	return ok && st.dipping
}

// Evict drops state for servers no longer running, mirroring the collector's
// metric eviction: a slept server starts a fresh streak on wake instead of
// completing a stale one across the gap.
func (d *DipDetector) Evict(running map[string]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id := range d.state {
		if !running[id] {
			delete(d.state, id)
		}
	}
}
