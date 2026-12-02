package clustersvc

import (
	"sync"
	"time"

	"mchost/internal/serverstats"
)

// StatsCache is a thread-safe push-cache for TPS samples received from remote
// agent nodes via ReportStats. It mirrors the ring + staleness semantics of
// serverstats.Collector so a composite Metrics can transparently serve both
// local and remote server metrics.
//
// StatsCache satisfies the api Metrics interface shape:
//   - Latest(id string) (serverstats.Sample, bool)
//   - Series(id string) []serverstats.Sample
type StatsCache struct {
	mu        sync.RWMutex
	latest    map[string]serverstats.Sample
	series    map[string][]serverstats.Sample
	ringSize  int
	staleness time.Duration
}

// NewStatsCache builds a StatsCache. ringSize is the maximum number of samples
// kept per server; staleness is how old a sample may be before Latest returns
// false (same contract as serverstats.Collector).
func NewStatsCache(ringSize int, staleness time.Duration) *StatsCache {
	return &StatsCache{
		latest:    make(map[string]serverstats.Sample),
		series:    make(map[string][]serverstats.Sample),
		ringSize:  ringSize,
		staleness: staleness,
	}
}

// Put stores a sample for serverID. It updates the latest entry and appends to
// the ring buffer, trimming to ringSize when needed.
func (c *StatsCache) Put(serverID string, s serverstats.Sample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(serverID, s)
}

// putFresh stores s exactly as Put does and reports whether it is a new
// measurement — false when it repeats the sample already stored as latest
// for serverID (same At). An agent node pushes collector.Latest on its own
// ticker, and Latest serves one sample until it goes stale, so a scrape that
// failed (or landed just after the push) ships the previous measurement
// again. The wire carries whole seconds, and distinct scrapes are a
// statsInterval apart (5s in every shipped config), so equal At means the
// same scrape. Equal, not "not after": an agent clock stepped back must not
// silence every sample until it catches up.
func (c *StatsCache) putFresh(serverID string, s serverstats.Sample) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev, had := c.latest[serverID]
	c.putLocked(serverID, s)
	return !had || !prev.At.Equal(s.At)
}

// putLocked is Put's body; the caller holds c.mu.
func (c *StatsCache) putLocked(serverID string, s serverstats.Sample) {
	c.latest[serverID] = s
	ring := append(c.series[serverID], s)
	if len(ring) > c.ringSize {
		ring = ring[len(ring)-c.ringSize:]
	}
	c.series[serverID] = ring
}

// Latest returns the most recent sample for serverID only when it is fresh
// (within staleness). A stale or missing entry returns (zero, false) so a
// hibernated or failing remote server never shows a fabricated-live TPS.
func (c *StatsCache) Latest(id string) (serverstats.Sample, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.latest[id]
	if !ok || time.Since(s.At) > c.staleness {
		return serverstats.Sample{}, false
	}
	return s, true
}

// Series returns a defensive copy of the ring buffer for serverID. Returns nil
// (not an error) when no samples have been stored for that ID.
func (c *StatsCache) Series(id string) []serverstats.Sample {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]serverstats.Sample(nil), c.series[id]...)
}

// Delete removes all stored samples for serverID from both the latest and series
// maps. It is safe to call with an ID that was never inserted (no-op). Must be
// called after a server is deleted to prevent unbounded map growth across
// create/delete churn and to avoid serving stale series for deleted servers.
func (c *StatsCache) Delete(serverID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.latest, serverID)
	delete(c.series, serverID)
}
