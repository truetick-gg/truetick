package registry

import (
	"context"
	"testing"

	"mchost/internal/store"
)

// TestSetWakeOnJoinMirrorsBackendAndEmitsPut verifies Cache.SetWakeOnJoin
// writes through to the store, mirrors the flag on the cached Backend (the
// edge join gate reads ResolveByID), and emits a "put" cache event so
// WatchServers pushes the fresh spec to the owning agent immediately —
// without the put event the EU agent's spec store would stay stale until
// reconnect (mirrors TestCacheSetServerSftpRepushes / TestAddDeleteServerPortEmitsPut).
func TestSetWakeOnJoinMirrorsBackendAndEmitsPut(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", Container: "mc_s1", State: "hibernated", WakeOnJoin: true},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// fromStore load path: the preset WakeOnJoin=true must be hydrated onto the
	// cached Backend at New()-time, before any setter runs (mirrors the preset
	// motd assert in TestSetServerMotdWritesThrough) — otherwise a deleted
	// fromStore mapping would go unnoticed (cache starts false, is set false).
	if b, ok := c.ResolveByID("s1"); !ok || !b.WakeOnJoin {
		t.Fatalf("fromStore must hydrate WakeOnJoin=true, got %+v ok=%v", b, ok)
	}

	ch, cancel := c.Subscribe("") // all nodes
	defer cancel()

	if _, err := c.SetWakeOnJoin(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	b, ok := c.ResolveByID("s1")
	if !ok || b.WakeOnJoin {
		t.Fatal("cache Backend must mirror WakeOnJoin=false")
	}
	select {
	case ev := <-ch:
		if ev.Kind != "put" || ev.ID != "s1" {
			t.Fatalf("want put event for s1, got %+v", ev)
		}
	default:
		t.Fatal("SetWakeOnJoin must emit a put event (agent spec sync)")
	}
}
