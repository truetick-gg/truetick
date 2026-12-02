package sftp

import (
	"sync"
	"time"
)

// failLimiter blocks an IP after too many auth failures within a sliding window.
type failLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	fails  map[string][]time.Time
}

func newFailLimiter(max int, window time.Duration) *failLimiter {
	return &failLimiter{max: max, window: window, fails: map[string][]time.Time{}}
}

// allow reports whether ip may attempt auth now (fewer than max recent failures).
func (l *failLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(ip)) < l.max
}

// fail records a failed attempt for ip.
func (l *failLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fails[ip] = append(l.recent(ip), time.Now())
}

// recent returns ip's failures inside the window, pruning older ones. Caller holds mu.
func (l *failLimiter) recent(ip string) []time.Time {
	cutoff := time.Now().Add(-l.window)
	kept := l.fails[ip][:0]
	for _, t := range l.fails[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.fails, ip)
	} else {
		l.fails[ip] = kept
	}
	return kept
}

// checkSlots bounds password checks in flight node-wide. It never queues: a
// queued check would hold its connection (and the memory of the verify it is
// waiting for) just the same, so over the cap tryAcquire fails at once.
type checkSlots chan struct{}

func newCheckSlots(max int) checkSlots { return make(checkSlots, max) }

// tryAcquire takes a slot if one is free; it never waits.
func (c checkSlots) tryAcquire() bool {
	select {
	case c <- struct{}{}:
		return true
	default:
		return false
	}
}

// release returns a slot taken by tryAcquire.
func (c checkSlots) release() { <-c }

// sessionCap bounds concurrent holders per key: SFTP sessions per server, and
// connections that have not authenticated yet per source IP.
type sessionCap struct {
	mu    sync.Mutex
	max   int
	count map[string]int
}

func newSessionCap(max int) *sessionCap {
	return &sessionCap{max: max, count: map[string]int{}}
}

func (c *sessionCap) acquire(serverID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.count[serverID] >= c.max {
		return false
	}
	c.count[serverID]++
	return true
}

func (c *sessionCap) release(serverID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.count[serverID] > 0 {
		c.count[serverID]--
	}
	if c.count[serverID] == 0 {
		delete(c.count, serverID)
	}
}
