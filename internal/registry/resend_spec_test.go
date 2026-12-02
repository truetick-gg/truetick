package registry

import (
	"context"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// A mods add or remove changes nothing on Backend: the mods list lives in the
// spec, and WatchServers reads the whole spec from the store when it sends a
// "put" (clustersvc toSliceEvent). So the re-send after one is built from the
// cache entry as it is — no row read, and nothing written back into the cache.
// The row-reloading repush used before replaced every Backend field with a
// read taken before the lock: a node flip, a plan change or the quota sweep
// landing inside that window was reverted in the cache, and a reverted NodeID
// sends routing and the next spec PUT back to the old node.
func TestResendServerSpecsSendsTheCachedEntry(t *testing.T) {
	ctx := context.Background()
	ms := &memStore{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", NodeID: "eu-2", State: "hibernated", RamMB: 4096, Plan: "flat"},
	}}
	c, err := New(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	c.SetState("s1", lifecycle.StateStarting)
	// From here the row is what a stale read would return: the old node and
	// plan. Any read of it would also fail — a re-send must not need one.
	v := ms.m["s1"]
	v.NodeID, v.Plan, v.RamMB = "eu-1", "metered", 8192
	ms.m["s1"] = v
	ms.failGetServer = true

	eu2, cancel2 := c.Subscribe("eu-2")
	defer cancel2()
	eu1, cancel1 := c.Subscribe("eu-1")
	defer cancel1()

	c.ResendServerSpecs([]string{"s1", "gone"})

	select {
	case ev := <-eu2:
		if ev.Kind != "put" || ev.ID != "s1" || !ev.SpecOnly {
			t.Fatalf("event = %+v, want a spec-only put for s1", ev)
		}
		if ev.Backend.NodeID != "eu-2" || ev.Backend.State != lifecycle.StateStarting || ev.Backend.Plan != "flat" {
			t.Errorf("event backend = %+v, want the cache's entry (eu-2, starting, flat)", ev.Backend)
		}
	case <-time.After(time.Second):
		t.Fatal("no put reached the node that owns s1")
	}
	select {
	case ev := <-eu1:
		t.Fatalf("the stale row's node got an event: %+v", ev)
	case ev := <-eu2:
		t.Fatalf("a second event for eu-2 (an id not in the cache?): %+v", ev)
	default:
	}
	r, ok := c.Get("s1")
	if !ok || r.NodeID != "eu-2" || r.Plan != "flat" || r.RamMB != 4096 || r.State != lifecycle.StateStarting {
		t.Fatalf("cache entry after the re-send = %+v, want it untouched", r)
	}
}
