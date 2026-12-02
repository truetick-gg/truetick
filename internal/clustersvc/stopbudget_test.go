package clustersvc_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mchost/internal/cluster"
	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// stopDeadlineEngine records, for the last Stop, whether its context had a
// deadline and how much of it was left when the stop started. A stop whose
// context is already over fails the way the Docker client does.
type stopDeadlineEngine struct {
	lifecycle.Engine
	mu          sync.Mutex
	stops       int
	hasDeadline bool
	left        time.Duration
}

func (e *stopDeadlineEngine) Stop(ctx context.Context, name string) error {
	dl, ok := ctx.Deadline()
	e.mu.Lock()
	e.stops++
	e.hasDeadline = ok
	if ok {
		e.left = time.Until(dl)
	}
	e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.Engine.Stop(ctx, name)
}

func (e *stopDeadlineEngine) seen() (stops int, hasDeadline bool, left time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stops, e.hasDeadline, e.left
}

// testEngine is lifecycle's fake engine with the hooks these tests read.
type testEngine interface {
	lifecycle.Engine
	IsRunning(name string) bool
	Starts(name string) int
	SetStopErr(name string, err error)
}

// runningServer sets up s1 RUNNING on a fake engine.
func runningServer(t *testing.T) (*clustersvc.AgentStore, testEngine) {
	t.Helper()
	ctx := context.Background()
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMB: 1024, Plan: "metered"})
	eng := lifecycle.NewFakeEngine()
	if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx, "mc_s1"); err != nil {
		t.Fatal(err)
	}
	as.SetState("s1", lifecycle.StateRunning)
	return as, eng
}

func testControllerConfig() lifecycle.ControllerConfig {
	return lifecycle.ControllerConfig{
		StartTimeout:  5 * time.Second,
		PollInterval:  time.Millisecond,
		CpusPerServer: 1,
		Cap:           lifecycle.Capacity{Cores: 8, RAMMB: 16384},
	}
}

// A Hibernate RPC can queue behind the server's lifecycle lock: a boot's
// readiness loop holds it for up to the start timeout (4 min, 10 min modded),
// and an operator's account freeze stops even a booting server by waiting that
// out (internal/api admin_ops). The node's stop budget used to start on the
// RPC's arrival, so the wait ate it: the stop then ran on an expired context,
// failed at once, and the controller wrote RUNNING back — the frozen account's
// server kept running (DELTA review 2026-09-23,
// hibernate-budget-consumed-by-lock-wait). The whole budget now starts with the
// stop itself. Scaled down: the lock is held 300 ms; the stop must still see
// (nearly) all of cluster.AgentStopBudget.
func TestHibernateRPCQueuedBehindTheLockGetsItsWholeStopBudget(t *testing.T) {
	as, eng := runningServer(t)
	rec := &stopDeadlineEngine{Engine: eng}
	ctl := lifecycle.NewController(as, clustersvc.BoundStops(rec, cluster.AgentStopBudget), readyProbe{}, testControllerConfig())
	srv := clustersvc.NewNodeServer(ctl, &fakeProvisioner{}, as)

	const held = 300 * time.Millisecond
	locked := make(chan struct{})
	go func() {
		_ = ctl.WithServerLock("s1", func() error {
			close(locked)
			time.Sleep(held)
			return nil
		})
	}()
	<-locked

	// The caller gives up long before the lock frees (its deadline rides into
	// the handler); the stop must not depend on it.
	callCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := srv.Hibernate(callCtx, &clusterv1.IdRequest{Id: "s1"}); err != nil {
		t.Fatalf("Hibernate: %v — the stop that ran after the lock wait failed", err)
	}
	if r, _ := as.Get("s1"); r.State != lifecycle.StateHibernated {
		t.Fatalf("state after the stop = %v, want hibernated", r.State)
	}
	stops, hasDeadline, left := rec.seen()
	if stops != 1 {
		t.Fatalf("engine stops = %d, want 1", stops)
	}
	if !hasDeadline {
		t.Fatal("the stop ran with no deadline at all: nothing bounds a hung docker stop")
	}
	if left < cluster.AgentStopBudget-held/3 {
		t.Fatalf("the stop started with %v of its budget left, want about %v: the %v lock wait was taken out of it", left, cluster.AgentStopBudget, held)
	}
}

// BoundStops still bounds a stop that never ends (a hung dockerd): the stop
// fails at the budget, so the controller releases the server's lock instead of
// holding it forever.
func TestBoundStopsCutsAStopThatOutlastsItsBudget(t *testing.T) {
	_, eng := runningServer(t)
	bounded := clustersvc.BoundStops(slowStopEngine{Engine: eng, stopTakes: 10 * time.Second}, 50*time.Millisecond)

	start := time.Now()
	err := bounded.Stop(context.Background(), "mc_s1")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, want the budget's context.DeadlineExceeded", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("Stop took %v: the budget did not cut it", took)
	}
}
