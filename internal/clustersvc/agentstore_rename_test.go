package clustersvc

import (
	"testing"

	"mchost/internal/store"
)

func TestAgentStoreRekeyKeepsAddrAndTombstonesOldID(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "maple", Container: "mc_maple", Hostname: "maple.truetick.gg", Addr: "127.0.0.1:25707"})
	a.SetAddr("maple", "127.0.0.1:25707")

	if !a.Rekey("maple", "quince") {
		t.Fatal("Rekey reported nothing to move")
	}
	rec, ok := a.Get("quince")
	if !ok || rec.Addr != "127.0.0.1:25707" || rec.Container != "mc_quince" {
		t.Fatalf("rekeyed entry = %+v ok=%v — the runtime addr must survive (a new addr is a new port)", rec, ok)
	}
	if _, ok := a.Get("maple"); ok {
		t.Fatal("old id still present")
	}

	// A late snapshot PUT for the old id must not resurrect it.
	a.Put(store.Server{ID: "maple", Container: "mc_maple", Hostname: "maple.truetick.gg"})
	if _, ok := a.Get("maple"); ok {
		t.Fatal("tombstoned id came back through Put — reconcile would reprovision it on a fresh port")
	}

	// The control plane's REMOVE(old) means it committed: the tombstone lifts.
	a.Remove("maple")
	a.Put(store.Server{ID: "maple", Container: "mc_maple"})
	if _, ok := a.Get("maple"); !ok {
		t.Fatal("after REMOVE the id must be usable again")
	}
}

func TestAgentStoreRekeyIsIdempotentAndReversible(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "a", Container: "mc_a"})
	a.SetAddr("a", "127.0.0.1:25700")
	if !a.Rekey("a", "b") || !a.Rekey("a", "b") {
		t.Fatal("a repeated Rekey must report success (already done)")
	}
	if !a.Rekey("b", "a") {
		t.Fatal("reverse Rekey failed")
	}
	if rec, ok := a.Get("a"); !ok || rec.Addr != "127.0.0.1:25700" {
		t.Fatalf("after reverse: %+v ok=%v", rec, ok)
	}
	a.Put(store.Server{ID: "a", Container: "mc_a", Hostname: "fresh"}) // must be accepted: a is live again
	if rec, _ := a.Get("a"); rec.Addr != "127.0.0.1:25700" {
		t.Fatalf("Put on the restored id lost the addr: %+v", rec)
	}
}

// I3 (fix round 1, reviewer-confirmed probe): the idempotent branch (oldID
// absent, newID already present) must NOT plant a tombstone on oldID. A
// retried/duplicate RenameServer RPC for an ALREADY-COMPLETED rename lands
// here after the control plane already sent REMOVE(oldID) and lifted the
// first tombstone — nothing will ever call Remove(oldID) again, so a fresh
// tombstone here would never lift.
func TestAgentStoreRekeyIdempotentRetryAfterRemoveDoesNotReplantTombstone(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "a", Container: "mc_a"})
	a.SetAddr("a", "127.0.0.1:25705")

	if !a.Rekey("a", "b") {
		t.Fatal("forward Rekey failed")
	}
	// The control plane committed and sent REMOVE(a): lifts the tombstone.
	a.Remove("a")
	if len(a.renamedAway) != 0 {
		t.Fatalf("renamedAway after Remove = %v, want empty", a.renamedAway)
	}

	// A retried/duplicate RPC for the SAME already-completed rename arrives
	// late: oldID absent, newID present → idempotent success, must not
	// replant a tombstone.
	if !a.Rekey("a", "b") {
		t.Fatal("idempotent retry must report success")
	}
	if len(a.renamedAway) != 0 {
		t.Fatalf("renamedAway after idempotent retry = %v, want still empty — nothing will ever REMOVE(a) again", a.renamedAway)
	}
	a.Put(store.Server{ID: "a", Container: "mc_a"})
	if _, ok := a.Get("a"); !ok {
		t.Fatal("Put(a) after the idempotent retry must be accepted — no tombstone")
	}
}

// I3, reverse-detection: a full forward-then-reverse round-trip must leave NO
// tombstone anywhere — not on the id it started at (already covered by
// TestAgentStoreRekeyIsIdempotentAndReversible) and not on the id it briefly
// occupied. The pre-fix code unconditionally tombstoned the reverse call's
// oldID too, planting one on "b" that nothing would ever lift (the rename
// was undone, not committed — the control plane never sends REMOVE(b) for a
// rename it never committed).
func TestAgentStoreRekeyForwardThenReverseLeavesNoTombstoneAnywhere(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "a", Container: "mc_a"})
	a.SetAddr("a", "127.0.0.1:25706")

	if !a.Rekey("a", "b") {
		t.Fatal("forward Rekey failed")
	}
	if !a.Rekey("b", "a") {
		t.Fatal("reverse Rekey failed")
	}
	if rec, ok := a.Get("a"); !ok || rec.Addr != "127.0.0.1:25706" {
		t.Fatalf("a must be live after reverse: %+v ok=%v", rec, ok)
	}
	if len(a.renamedAway) != 0 {
		t.Fatalf("renamedAway after forward+reverse = %v, want empty", a.renamedAway)
	}
	// Put(b) accepted: no tombstone left pointing at (or from) b.
	a.Put(store.Server{ID: "b", Container: "mc_b"})
	if _, ok := a.Get("b"); !ok {
		t.Fatal("Put(b) after forward+reverse must be accepted — no tombstone on b")
	}
}

// I3: a forward call that never actually moved anything (refused because
// both ids were already live) followed by a "reverse" attempt must not
// tombstone either id — there was nothing to undo.
func TestAgentStoreRekeyFailedForwardThenReverseTombstonesNeither(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "a", Container: "mc_a"})
	a.Put(store.Server{ID: "b", Container: "mc_b"})

	if a.Rekey("a", "b") {
		t.Fatal("forward must refuse: both ids are live")
	}
	if a.Rekey("b", "a") {
		t.Fatal("reverse must also refuse: both ids are live")
	}
	if len(a.renamedAway) != 0 {
		t.Fatalf("renamedAway = %v, want empty — nothing was ever moved", a.renamedAway)
	}
	a.Put(store.Server{ID: "b", Container: "mc_b", Hostname: "b2"})
	if rec, ok := a.Get("b"); !ok || rec.Container != "mc_b" {
		t.Fatalf("Put(b) after the failed forward+reverse must be accepted: %+v ok=%v", rec, ok)
	}
}

// Controller ruling 3 (task-13, binding addendum): registry.Cache.emit drops
// events on a full subscriber channel, so the control plane's REMOVE(old)
// signal can be lost and oldID's tombstone would then never lift through
// Remove. A PUT for the NEW id proves the control plane committed the rename
// and re-keyed its own cache, so Put must independently lift any tombstone
// whose TARGET is the id just PUT — Rekey(a,b) then Put(spec b) then
// Put(spec a) must be accepted, not swallowed by the stale a->b tombstone.
func TestAgentStorePutForNewIDLiftsTombstoneOnOldID(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "a", Container: "mc_a"})
	a.SetAddr("a", "127.0.0.1:25703")

	if !a.Rekey("a", "b") {
		t.Fatal("Rekey reported nothing to move")
	}

	// The PUT for the new id (b) is the control plane's proof it committed —
	// this must lift the a->b tombstone even though Remove("a") never came.
	a.Put(store.Server{ID: "b", Container: "mc_b", Hostname: "b.truetick.gg"})

	a.Put(store.Server{ID: "a", Container: "mc_a"})
	if _, ok := a.Get("a"); !ok {
		t.Fatal("Put(a) must be accepted — Put(b) should have lifted the a->b tombstone, but a is still not present")
	}
}

// Controller ruling (binding addendum to the brief): Rekey must refuse — not
// silently overwrite — when BOTH old and new already have live entries. The
// brief's original algorithm would clobber newID's entry in this case.
func TestAgentStoreRekeyRefusesWhenBothIDsHaveEntries(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "x", Container: "mc_x"})
	a.SetAddr("x", "127.0.0.1:25701")
	a.Put(store.Server{ID: "y", Container: "mc_y"})
	a.SetAddr("y", "127.0.0.1:25702")

	if a.Rekey("x", "y") {
		t.Fatal("Rekey must refuse when both ids already have entries")
	}

	xRec, xOK := a.Get("x")
	if !xOK || xRec.Addr != "127.0.0.1:25701" || xRec.Container != "mc_x" {
		t.Fatalf("x entry must be untouched: %+v ok=%v", xRec, xOK)
	}
	yRec, yOK := a.Get("y")
	if !yOK || yRec.Addr != "127.0.0.1:25702" || yRec.Container != "mc_y" {
		t.Fatalf("y entry must be untouched: %+v ok=%v", yRec, yOK)
	}
}
