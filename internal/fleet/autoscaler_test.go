package fleet

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mchost/internal/store"
)

// helpers

func makeNode(id, role, state string, provisionedAt time.Time) store.Node {
	return store.Node{
		ID:            id,
		Region:        "eu",
		Role:          role,
		State:         state,
		ProvisionedAt: provisionedAt,
	}
}

// TestSweepDrainsIdleBurstNode: idle burst node older than minLifetime,
// 0 running, idle past cooldown → drained.
func TestSweepDrainsIdleBurstNode(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	nodeID := "eu-burst-1"
	nodes := []store.Node{makeNode(nodeID, "burst", "active", base)}

	drained := make(chan string, 1)
	a := NewAutoscaler(AutoscalerDeps{
		ListNodes:     func(_ context.Context) ([]store.Node, error) { return nodes, nil },
		RunningOnNode: func(id string) int { return 0 },
		Drain: func(_ context.Context, id string) error {
			drained <- id
			return nil
		},
	}, AutoscalerConfig{
		MinLifetime:  1 * time.Hour,
		IdleCooldown: 30 * time.Minute,
	}, func() time.Time { return base })

	// First sweep: seeds lastActive = ProvisionedAt (= base), but MinLifetime not met.
	a.SweepIdle(context.Background())

	// Advance past both MinLifetime and IdleCooldown.
	now2 := base.Add(2 * time.Hour)
	a.now = func() time.Time { return now2 }
	a.SweepIdle(context.Background())

	select {
	case id := <-drained:
		if id != nodeID {
			t.Fatalf("expected drain of %s, got %s", nodeID, id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout: expected drain call")
	}
}

// TestSweepSkipsActiveBurstNode: burst node with a running server → NOT drained
// and its idle clock resets.
func TestSweepSkipsActiveBurstNode(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	nodeID := "eu-burst-2"
	nodes := []store.Node{makeNode(nodeID, "burst", "active", base)}

	drained := make(chan string, 1)
	running := 1 // has a running server
	a := NewAutoscaler(AutoscalerDeps{
		ListNodes:     func(_ context.Context) ([]store.Node, error) { return nodes, nil },
		RunningOnNode: func(id string) int { return running },
		Drain: func(_ context.Context, id string) error {
			drained <- id
			return nil
		},
	}, AutoscalerConfig{
		MinLifetime:  1 * time.Hour,
		IdleCooldown: 30 * time.Minute,
	}, func() time.Time { return base })

	// Sweep 1: node is active; lastActive reset to now (base).
	a.SweepIdle(context.Background())

	// Advance past minLifetime + cooldown.
	now2 := base.Add(2 * time.Hour)
	a.now = func() time.Time { return now2 }

	// Sweep 2: node still has running server; lastActive updated to now2.
	a.SweepIdle(context.Background())

	// Now server stops, but idle clock just reset to now2 — cooldown not elapsed.
	running = 0
	a.SweepIdle(context.Background())

	select {
	case id := <-drained:
		t.Fatalf("expected no drain, got drain of %s", id)
	case <-time.After(200 * time.Millisecond):
		// good: not drained
	}
}

// TestSweepSkipsYoungBurstNode: burst node younger than minLifetime → NOT
// drained even if idle.
func TestSweepSkipsYoungBurstNode(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	nodeID := "eu-burst-3"
	nodes := []store.Node{makeNode(nodeID, "burst", "active", base)}

	drained := make(chan string, 1)
	a := NewAutoscaler(AutoscalerDeps{
		ListNodes:     func(_ context.Context) ([]store.Node, error) { return nodes, nil },
		RunningOnNode: func(id string) int { return 0 },
		Drain: func(_ context.Context, id string) error {
			drained <- id
			return nil
		},
	}, AutoscalerConfig{
		MinLifetime:  1 * time.Hour,
		IdleCooldown: 30 * time.Minute,
	}, func() time.Time { return base })

	// Sweep: node is 0 seconds old — younger than MinLifetime.
	a.SweepIdle(context.Background())

	// Advance past cooldown only (not past MinLifetime).
	now2 := base.Add(45 * time.Minute)
	a.now = func() time.Time { return now2 }
	a.SweepIdle(context.Background())

	select {
	case id := <-drained:
		t.Fatalf("expected no drain (young node), got drain of %s", id)
	case <-time.After(200 * time.Millisecond):
		// good: not drained
	}
}

// TestSweepNeverDrainsBaseline: baseline (role != "burst") idle node → NEVER drained.
func TestSweepNeverDrainsBaseline(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	nodes := []store.Node{makeNode("eu-base-1", "baseline", "active", base)}

	drained := make(chan string, 1)
	a := NewAutoscaler(AutoscalerDeps{
		ListNodes:     func(_ context.Context) ([]store.Node, error) { return nodes, nil },
		RunningOnNode: func(id string) int { return 0 },
		Drain: func(_ context.Context, id string) error {
			drained <- id
			return nil
		},
	}, AutoscalerConfig{
		MinLifetime:  1 * time.Minute,
		IdleCooldown: 1 * time.Minute,
	}, func() time.Time { return base.Add(2 * time.Hour) })

	a.SweepIdle(context.Background())

	select {
	case id := <-drained:
		t.Fatalf("expected no drain of baseline node, got drain of %s", id)
	case <-time.After(200 * time.Millisecond):
		// good
	}
}

// TestSweepDrainLockPreventsDoubleDrain: a node currently being drained is not
// re-picked by an overlapping sweep.
func TestSweepDrainLockPreventsDoubleDrain(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	nodeID := "eu-burst-5"
	nodes := []store.Node{makeNode(nodeID, "burst", "active", base)}

	// drainStarted lets the test know Drain was called.
	// drainUnblock lets the test release the drain goroutine.
	drainStarted := make(chan struct{})
	drainUnblock := make(chan struct{})
	var drainCount int
	var mu sync.Mutex

	a := NewAutoscaler(AutoscalerDeps{
		ListNodes:     func(_ context.Context) ([]store.Node, error) { return nodes, nil },
		RunningOnNode: func(id string) int { return 0 },
		Drain: func(_ context.Context, id string) error {
			mu.Lock()
			drainCount++
			mu.Unlock()
			close(drainStarted) // signal that drain was called
			<-drainUnblock      // block until test releases
			return nil
		},
	}, AutoscalerConfig{
		MinLifetime:  1 * time.Hour,
		IdleCooldown: 30 * time.Minute,
	}, func() time.Time { return base.Add(2 * time.Hour) })

	// First sweep — seeds lastActive to ProvisionedAt (base), then checks times.
	// Since now=base+2h > minLifetime and idleSince=base → idleCooldown elapsed → triggers drain.
	a.SweepIdle(context.Background())

	// Wait for drain goroutine to start.
	select {
	case <-drainStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout: drain never started")
	}

	// Second sweep while drain is still in flight — should NOT invoke Drain again.
	a.SweepIdle(context.Background())

	// Release the drain goroutine.
	close(drainUnblock)

	// Give any erroneously-spawned goroutine time to call Drain.
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	count := drainCount
	mu.Unlock()
	if count != 1 {
		t.Fatalf("expected Drain called exactly once, got %d", count)
	}
}

// TestNotifyPressureDedupsPerRegion: two NotifyPressure calls for the same
// region while the first provision is in flight → Provision invoked once.
// A different region → also invoked (separate dedup key).
func TestNotifyPressureDedupsPerRegion(t *testing.T) {
	t.Parallel()

	provStarted := make(chan string, 10)
	provUnblock := make(chan struct{})

	var provCount int
	var mu sync.Mutex

	a := NewAutoscaler(AutoscalerDeps{
		ListNodes:     func(_ context.Context) ([]store.Node, error) { return nil, nil },
		RunningOnNode: func(id string) int { return 0 },
		Drain:         func(_ context.Context, id string) error { return nil },
		Provision: func(_ context.Context, region string, d Demand) (string, error) {
			mu.Lock()
			provCount++
			mu.Unlock()
			provStarted <- region
			<-provUnblock
			return "new-node-" + region, nil
		},
	}, AutoscalerConfig{
		MinLifetime:  time.Hour,
		IdleCooldown: time.Hour,
	}, time.Now)

	d := Demand{RAMMb: 4096}

	// First call for "eu" — starts a provision goroutine.
	a.NotifyPressure("eu", d)

	// Wait until the "eu" provision is in flight.
	select {
	case <-provStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout: provision for eu never started")
	}

	// Second call for "eu" while in flight — should be deduped (no second Provision).
	a.NotifyPressure("eu", d)

	// Call for a different region — should NOT be deduped.
	a.NotifyPressure("na", d)
	select {
	case <-provStarted:
		// "na" provision started — good.
	case <-time.After(2 * time.Second):
		t.Fatal("timeout: provision for na never started")
	}

	// Release both in-flight provisions.
	close(provUnblock)

	// Give goroutines time to complete.
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	count := provCount
	mu.Unlock()

	// "eu" once + "na" once = 2. NOT 3 (second "eu" was deduped).
	if count != 2 {
		t.Fatalf("expected Provision called 2 times (eu+na), got %d", count)
	}
}

// TestSweepBacksOffAfterStall: a stalled drain (Drain returns error) backs off
// one IdleCooldown before the sweep retries, instead of re-draining every sweep.
func TestSweepBacksOffAfterStall(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	nodeID := "eu-burst-stall"
	nodes := []store.Node{makeNode(nodeID, "burst", "active", base)}

	drainCalls := make(chan string, 8)
	a := NewAutoscaler(AutoscalerDeps{
		ListNodes:     func(_ context.Context) ([]store.Node, error) { return nodes, nil },
		RunningOnNode: func(id string) int { return 0 },
		Drain: func(_ context.Context, id string) error {
			drainCalls <- id
			return errors.New("drain stalled: no same-region target") // stall
		},
	}, AutoscalerConfig{
		MinLifetime:  1 * time.Hour,
		IdleCooldown: 30 * time.Minute,
	}, func() time.Time { return base })

	// waitDrainDone blocks until the drain goroutine's defer has run (draining
	// flag cleared under the lock, after lastActive was backed off in the same
	// critical section) — so the next SweepIdle sees the updated lastActive.
	waitDrainDone := func() {
		for i := 0; i < 500; i++ {
			a.mu.Lock()
			d := a.draining[nodeID]
			a.mu.Unlock()
			if !d {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("drain goroutine did not finish")
	}

	// Sweep 1 at base: too young → no drain.
	a.SweepIdle(context.Background())

	// Sweep 2 at base+2h: eligible → first (stalling) drain attempt.
	a.now = func() time.Time { return base.Add(2 * time.Hour) }
	a.SweepIdle(context.Background())
	select {
	case <-drainCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first drain attempt")
	}
	waitDrainDone() // lastActive backed off to base+2h

	// Sweep 3 at base+2h+10m (within IdleCooldown of the stall) → NO retry.
	a.now = func() time.Time { return base.Add(2*time.Hour + 10*time.Minute) }
	a.SweepIdle(context.Background())
	select {
	case <-drainCalls:
		t.Fatal("drain retried during the backoff window")
	case <-time.After(150 * time.Millisecond):
	}

	// Sweep 4 at base+2h+40m (past IdleCooldown since the stall) → retry.
	a.now = func() time.Time { return base.Add(2*time.Hour + 40*time.Minute) }
	a.SweepIdle(context.Background())
	select {
	case <-drainCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("expected drain retry after the backoff elapsed")
	}
	waitDrainDone()
}
