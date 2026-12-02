package clustersvc

import (
	"sync"
	"time"

	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// Liveness is the real NodeLiveness implementation that records when each
// remote agent last sent a Heartbeat. It replaces noopNodeLiveness once the
// cluster transport is active.
//
// Thread-safe: all mutations and reads are protected by mu.
type Liveness struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// newLiveness returns a ready Liveness registry. Package-private alias used by
// tests that manipulate l.seen directly (same package).
func newLiveness() *Liveness {
	return &Liveness{seen: make(map[string]time.Time)}
}

// NewLiveness returns a ready Liveness registry for use by the control-plane
// main entry point and any external consumers.
func NewLiveness() *Liveness {
	return newLiveness()
}

// MarkAlive records time.Now() for nodeID. snap and containers are accepted by
// the NodeLiveness interface contract but are unused here — the Heartbeat-
// backstop reconciler in ControlServer.Heartbeat already handles them.
func (l *Liveness) MarkAlive(nodeID string, _ *clusterv1.CapacitySnapshot, _ []*clusterv1.ContainerState) {
	l.mu.Lock()
	l.seen[nodeID] = time.Now()
	l.mu.Unlock()
}

// Alive reports whether nodeID was heard from within the last timeout duration.
// Returns false for a node that has never been seen.
func (l *Liveness) Alive(nodeID string, timeout time.Duration) bool {
	l.mu.Lock()
	t, ok := l.seen[nodeID]
	l.mu.Unlock()
	return ok && time.Since(t) <= timeout
}

// DownNodes returns the IDs of nodes whose last heartbeat was more than
// timeout ago (or who have never sent one). The caller is responsible for
// deciding which nodes matter (e.g. skipping the local node).
func (l *Liveness) DownNodes(timeout time.Duration) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for id, t := range l.seen {
		if time.Since(t) > timeout {
			out = append(out, id)
		}
	}
	return out
}
