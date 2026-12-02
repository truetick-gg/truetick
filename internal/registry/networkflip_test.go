package registry

import (
	"context"
	"errors"
	"testing"

	"mchost/internal/store"
)

// TestSetServerNetworkFlipAppliedWhenVerifyReadFails is task-14 review
// fix-round 1's Important finding. SetServerNetwork is two store calls: the
// write, then a re-read to return the fresh row. If the WRITE succeeds and
// only the re-read fails, network_id/public_join_disabled (and network_port,
// via the store query's own CASE clause) HAVE already changed — but the old
// code returned early having updated neither the cache nor emitted any
// event, and worse, its only two callers (cmd/controlplane's
// DetachNetworkMember bindings for fleet.Manager.Drain and
// servermove.Mover.Move) treated ANY error here as "nothing happened" and
// returned before writing the audit row — an owner's backend silently
// leaving a network with zero trail, and a drain reported as "detach
// failed" over a write that had, in fact, already committed.
//
// The write-through must therefore complete from the known intent (mirrors
// TestSetServerNodeFlipAppliedWhenVerifyReadFails exactly), and the error
// must be distinguishable so a caller can tell "detach landed, unverified"
// apart from "detach never happened."
func TestSetServerNetworkFlipAppliedWhenVerifyReadFails(t *testing.T) {
	ctx := context.Background()
	const nodeID = "na-1"
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", NodeID: nodeID,
			NetworkID: "net-1", NetworkPort: 30001, PublicJoinDisabled: true},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch, cancel := c.Subscribe(nodeID)
	defer cancel()

	ms.failGetServer = true
	_, err = c.SetServerNetwork(ctx, "s1", "", false) // detach
	if err == nil {
		t.Fatal("want an error: the verification read failed")
	}
	if !errors.Is(err, ErrNetworkFlipUnverified) {
		t.Fatalf("err = %v, want errors.Is(err, ErrNetworkFlipUnverified) so callers can tell this apart from a write that never landed", err)
	}

	// The store write landed even though the verify-read didn't — the raw
	// row must show the detach.
	if row := ms.m["s1"]; row.NetworkID != "" || row.NetworkPort != 0 || row.PublicJoinDisabled {
		t.Fatalf("store write must have landed: %+v", row)
	}

	// The cache's own PublicJoinDisabled field (the only network-facing
	// field Backend carries) must agree with the known intent.
	if b, ok := c.ResolveByID("s1"); !ok || b.PublicJoinDisabled {
		t.Fatalf("cache must reflect the known detach, got %+v ok=%v", b, ok)
	}

	// A repush ("put") must still be emitted — a DB-less agent must not be
	// left believing the stale membership forever.
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("must emit put, got %+v", ev)
		}
	default:
		t.Fatal("no event emitted: the owning agent would never learn the server was detached")
	}
}

// A failed WRITE (the first of the two store calls) must leave the cache
// completely untouched — mirrors TestSetServerNodeKeepsCacheOnStoreError.
// This is the genuine "nothing happened" case ErrNetworkFlipUnverified is
// NOT: callers must be able to tell the two apart.
func TestSetServerNetworkKeepsCacheOnWriteError(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", NodeID: "na-1"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ms.failSetServerNetwork = true
	_, err = c.SetServerNetwork(ctx, "s1", "net-1", true)
	if err == nil {
		t.Fatal("want error from the store, got nil")
	}
	if errors.Is(err, ErrNetworkFlipUnverified) {
		t.Fatal("a failed WRITE must not be reported as ErrNetworkFlipUnverified — that sentinel means the write landed, and this one didn't")
	}
	if b, ok := c.ResolveByID("s1"); !ok || b.PublicJoinDisabled {
		t.Fatalf("cache must stay untouched after a failed write, got %+v", b)
	}
}
