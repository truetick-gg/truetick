package clustersvc_test

import (
	"testing"

	"mchost/internal/clustersvc"
	"mchost/internal/store"
)

// Put reports whether it created the entry, because only then may a PUT's
// state apply (cmd/controlplane applyWatchEvent): for an id this node already
// holds, its own runtime state is the fresher copy (DELTA review 2026-09-23,
// snapshot-state-rollback). A spec ignored as renamed away created nothing.
func TestAgentStorePutReportsWhetherItCreatedTheEntry(t *testing.T) {
	a := clustersvc.NewAgentStore()

	if !a.Put(store.Server{ID: "a", Container: "mc_a"}) {
		t.Fatal("Put of an id the store does not hold = false, want true (created)")
	}
	if a.Put(store.Server{ID: "a", Container: "mc_a", RamMB: 4096}) {
		t.Fatal("Put of an id the store holds = true, want false (updated, not created)")
	}

	// A rename moved a's entry to b and tombstoned a: a stale PUT(a) is
	// ignored, and it created nothing.
	if !a.Rekey("a", "b") {
		t.Fatal("Rekey(a, b) refused")
	}
	if a.Put(store.Server{ID: "a", Container: "mc_a"}) {
		t.Fatal("Put of a renamed-away id = true, want false (ignored)")
	}
	if _, ok := a.Get("a"); ok {
		t.Fatal("the ignored PUT(a) created an entry")
	}
	// b holds a's entry already: the control plane's PUT(b) after its commit
	// updates it.
	if a.Put(store.Server{ID: "b", Container: "mc_b"}) {
		t.Fatal("Put of the rename's new id, which the store already holds = true, want false")
	}

	// After REMOVE(a) the id is free again: a PUT for it creates.
	a.Remove("a")
	if !a.Put(store.Server{ID: "a", Container: "mc_a"}) {
		t.Fatal("Put after Remove = false, want true (created)")
	}
}
