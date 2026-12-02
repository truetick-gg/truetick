package registry

import (
	"context"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// gateStateStore holds SetServerState until release is closed, so a test can
// act inside the window between SetState's cache update and its store write.
type gateStateStore struct {
	memStore
	entered chan struct{}
	release chan struct{}
}

func (s *gateStateStore) SetServerState(ctx context.Context, id, st string) (store.Server, error) {
	close(s.entered)
	<-s.release
	return s.memStore.SetServerState(ctx, id, st)
}

// putState waits for the next "put" event for id and returns the state it
// carries to the node.
func putState(t *testing.T, ch <-chan CacheEvent, id string) lifecycle.State {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Kind == "put" && ev.ID == id {
				return ev.Backend.State
			}
		case <-deadline:
			t.Fatalf("no put event for %s within 1s", id)
		}
	}
}

// repushSpec re-reads the server's row for its fresh spec — ports, mods — and
// used to copy the row's STATE back into the cache with it. The cache runs
// ahead of the row on purpose: SetState updates it before the store write and
// keeps it when that write fails, because reverting would under-count running
// servers and let a concurrent admit over-commit the node (anti-oversell). A
// repush landing in either window undid that, and every catalog add or remove
// now repushes (tri-02), so the window is no longer a rare one.
func TestRepushKeepsTheCachesState(t *testing.T) {
	ctx := context.Background()
	row := func() map[string]store.Server {
		return map[string]store.Server{"s1": {ID: "s1", Hostname: "a.host", Container: "mc_s1", NodeID: "eu-1", State: "hibernated", RamMB: 4096}}
	}

	// A mods add lands between SetState's cache update and its store write:
	// the row still says hibernated while the node is already starting.
	t.Run("inside SetState", func(t *testing.T) {
		ms := &gateStateStore{memStore: memStore{m: row()}, entered: make(chan struct{}), release: make(chan struct{})}
		c, err := New(ctx, ms)
		if err != nil {
			t.Fatal(err)
		}
		ch, cancel := c.Subscribe("eu-1")
		defer cancel()
		done := make(chan struct{})
		go func() { c.SetState("s1", lifecycle.StateStarting); close(done) }()
		<-ms.entered
		c.RepushServerSpecs(ctx, []string{"s1"})
		if got := putState(t, ch, "s1"); got != lifecycle.StateStarting {
			t.Errorf("repush sent the node %v, want the cache's starting", got)
		}
		close(ms.release)
		<-done
		if r, _ := c.Get("s1"); r.State != lifecycle.StateStarting {
			t.Fatalf("cache state = %v after the repush, want starting", r.State)
		}
		if n, ram := c.RunningAllocation(); n != 1 || ram != 4096 {
			t.Fatalf("RunningAllocation = %d/%d, want 1/4096 — the start's reservation was dropped", n, ram)
		}
	})

	// The store write failed: the cache keeps starting and NeedsPersist; a
	// later repush must not settle the question in the row's favour.
	t.Run("after a failed state write", func(t *testing.T) {
		ms := &failStateStore{memStore{m: row()}}
		c, err := New(ctx, ms)
		if err != nil {
			t.Fatal(err)
		}
		ch, cancel := c.Subscribe("eu-1")
		defer cancel()
		c.SetState("s1", lifecycle.StateStarting)
		c.RepushServerSpecs(ctx, []string{"s1"})
		if got := putState(t, ch, "s1"); got != lifecycle.StateStarting {
			t.Errorf("repush sent the node %v, want the cache's starting", got)
		}
		if r, _ := c.Get("s1"); r.State != lifecycle.StateStarting {
			t.Fatalf("cache state = %v after the repush, want starting", r.State)
		}
		if n, ram := c.RunningAllocation(); n != 1 || ram != 4096 {
			t.Fatalf("RunningAllocation = %d/%d, want 1/4096 — the start's reservation was dropped", n, ram)
		}
		if !c.NeedsPersist("s1") {
			t.Error("NeedsPersist cleared by a repush; the row is still behind")
		}
	})

	// Everything else still comes from the row: that is what a repush is for.
	t.Run("the spec is still the row's", func(t *testing.T) {
		ms := &memStore{m: row()}
		c, err := New(ctx, ms)
		if err != nil {
			t.Fatal(err)
		}
		v := ms.m["s1"]
		v.RamMB = 8192
		ms.m["s1"] = v
		c.RepushServerSpecs(ctx, []string{"s1"})
		if r, _ := c.Get("s1"); r.RamMB != 8192 || r.State != lifecycle.StateHibernated {
			t.Fatalf("after repush: ram %d state %v, want the row's 8192 and the unchanged hibernated", r.RamMB, r.State)
		}
	})
}
