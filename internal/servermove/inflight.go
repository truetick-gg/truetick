// Package servermove tracks servers that are currently being moved between
// nodes (their data copied source -> destination) and, in a later task, will
// host the move pipeline itself. Inflight is the single source of truth both
// wake gates (lifecycle.admit on the source node, clustersvc.AuthorizeWake on
// the control node) consult before waking a server: while a move is in
// flight, waking the server on the source would make the destination's copy
// stale.
package servermove

import "sync"

// Inflight tracks which server IDs are currently mid-move. One process-wide
// instance is shared by every gate that needs to answer "is this server
// moving right now" (see task-5-brief resolution #2) — two separate
// instances would each see only half the picture and defeat the gate.
type Inflight struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

// NewInflight returns an empty tracker.
func NewInflight() *Inflight {
	return &Inflight{ids: map[string]struct{}{}}
}

// Begin marks serverID as moving. It returns true if this call won (the
// server was not already moving) and false if another move is already in
// flight for the same server — two concurrent moves of one server would race
// on its data, so only one may proceed.
//
// Begin fails CLOSED on a nil receiver — the opposite of Moving's fail-open
// contract below. This is deliberate, not an inconsistency: Moving is a
// read-only permission check consulted by every wake gate, where fail-open
// (nil = "no gate wired yet" = don't block legitimate traffic) is the right
// default, matching every other nil-able gate in this codebase. Begin is
// different — it is the exclusivity latch itself, the ONE thing standing
// between two concurrent Move calls racing on the same server's data. A nil
// *Inflight has no map to arbitrate with, so "always wins" would let two
// racing movers both proceed unguarded — exactly the data race the latch
// exists to prevent (task-6-brief review finding 1). Refusing instead is
// safe: a misconfigured (nil) Mover simply cannot move anything, rather than
// silently moving things unsafely.
//
// A non-nil receiver with a nil ids map (the zero value &Inflight{}, as
// opposed to NewInflight()) is handled too: Begin lazily initializes the map
// under the lock instead of panicking on the write below.
func (i *Inflight) Begin(serverID string) bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, ok := i.ids[serverID]; ok {
		return false
	}
	if i.ids == nil {
		i.ids = map[string]struct{}{}
	}
	i.ids[serverID] = struct{}{}
	return true
}

// End clears serverID's in-flight mark. Safe to call even if serverID was
// never marked (no-op), and safe to call on a nil receiver (no-op).
func (i *Inflight) End(serverID string) {
	if i == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.ids, serverID)
}

// Moving reports whether serverID currently has a move in flight. A nil
// receiver reports false (see Begin's doc — "no gate" fail-open contract).
func (i *Inflight) Moving(serverID string) bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	_, ok := i.ids[serverID]
	return ok
}
