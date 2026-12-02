package api

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"

	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
)

// capacityFanoutTimeout bounds one parallel capacity read across nodes
// (ListRegions, GetFleetStats): every node is asked at once, and the whole read
// waits at most this long for all of them.
//
// Half a second above cluster.CapacityTimeout, the per-node bound a remote read
// already carries, so a node that does not answer is normally reported by the
// router itself (ok=false, with the transport error logged) and this deadline
// is only the backstop for a read the router does not bound. Either way the
// caller waits at most this long, not once per node.
//
// A var, not a const, only so tests can shorten it (no test in this package
// runs in parallel).
var capacityFanoutTimeout = cluster.CapacityTimeout + 500*time.Millisecond

// readCapacities asks the router for every node in ids at once and waits at
// most capacityFanoutTimeout (or until ctx ends) for the lot. It returns the
// snapshots that arrived with ok=true. A node missing from the result has no
// reading — it is not wired, is down, its read failed, or it had not answered
// by the deadline — and the caller must treat it as unreachable, never as a
// node with zero capacity.
func (s *Service) readCapacities(ctx context.Context, ids []string) map[string]lifecycle.CapacitySnapshot {
	out := make(map[string]lifecycle.CapacitySnapshot, len(ids))
	if len(ids) == 0 {
		return out
	}
	type reading struct {
		id   string
		snap lifecycle.CapacitySnapshot
		ok   bool
	}
	// Buffered for every read: one that lands after the deadline still has
	// somewhere to go, so its goroutine finishes instead of leaking.
	ch := make(chan reading, len(ids))
	for _, id := range ids {
		go func(id string) {
			snap, ok := s.router.CapacityForNode(id)
			ch <- reading{id: id, snap: snap, ok: ok}
		}(id)
	}
	answered := make(map[string]bool, len(ids))
	timer := time.NewTimer(capacityFanoutTimeout)
	defer timer.Stop()
	for range ids {
		select {
		case r := <-ch:
			answered[r.id] = true
			if r.ok {
				out[r.id] = r.snap
			}
		case <-timer.C:
			log.Printf("capacity read: no answer within %v from %s — counted as unreachable", capacityFanoutTimeout, strings.Join(unanswered(ids, answered), ", "))
			return out
		case <-ctx.Done():
			return out
		}
	}
	return out
}

// unanswered lists the ids missing from answered, sorted, for the log line.
func unanswered(ids []string, answered map[string]bool) []string {
	var out []string
	for _, id := range ids {
		if !answered[id] {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}
