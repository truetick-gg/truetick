package clustersvc

import "sync"

// RenameFreeze is the agent's node-local freeze of server ids whose rename
// left this node in a state nobody confirmed (ADR-0083, Task 16 fix C1): the
// forward step may have moved something and the in-handler rollback did not
// come back clean. While an id is frozen the agent's reconciler and wake gates
// leave it alone — it is the agent's lifecycle ControllerConfig.Moving — because
// the entry can still say <old> while mc_<old> is already mc_<new>, and
// ContainerMissing → Reprovision would boot <old> into an empty world on a
// fresh port.
//
// It is scoped to PAIRS (Task 16b item 6): an id is frozen together with the
// id it was being renamed to or from, and lifting either id of a pair — a
// clean rename of it, or REMOVE — lifts both. A partner left frozen after its
// pair was settled would keep a future server of that name from ever waking
// on this node. An id frozen in two pairs stays frozen until both are lifted.
//
// It lives on the AgentStore (not the NodeServer) for two reasons: the store
// exists before the agent builds its ControllerConfig, so ctlCfg.Moving can be
// wired to it directly; and every REMOVE(id) — the WatchServers event and the
// Deprovision RPC alike — already lands in AgentStore.Remove, the one place
// that also lifts the freeze.
//
// In memory only: an agent restart clears it (accepted gap, spec §6 — the same
// as the rename tombstones).
type RenameFreeze struct {
	mu sync.Mutex
	// partners maps a frozen id to the ids it was frozen together with; an id
	// is frozen while it has at least one partner.
	partners map[string]map[string]struct{}
}

// Freeze freezes the pair oldID/newID together.
func (f *RenameFreeze) Freeze(oldID, newID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.partners == nil {
		f.partners = map[string]map[string]struct{}{}
	}
	link := func(a, b string) {
		if f.partners[a] == nil {
			f.partners[a] = map[string]struct{}{}
		}
		f.partners[a][b] = struct{}{}
	}
	link(oldID, newID)
	link(newID, oldID)
}

// Lift lifts every pair each id was frozen in: the id and its partners come
// out of the freeze, except a partner still frozen by another pair. Ids that
// were not frozen are ignored.
func (f *RenameFreeze) Lift(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		for p := range f.partners[id] {
			delete(f.partners[p], id)
			if len(f.partners[p]) == 0 {
				delete(f.partners, p)
			}
		}
		delete(f.partners, id)
	}
}

// Frozen reports whether id is frozen.
func (f *RenameFreeze) Frozen(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.partners[id]) > 0
}
