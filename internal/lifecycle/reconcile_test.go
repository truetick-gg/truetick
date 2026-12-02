package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// fakeReprov records Reprovision calls and optionally fails them.
type fakeReprov struct {
	calls []string
	err   error
}

func (f *fakeReprov) Reprovision(_ context.Context, id string) error {
	f.calls = append(f.calls, id)
	return f.err
}

func newReconcileController(st *fakeStore, eng Engine) *controller {
	return NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})
}

// recs builds the ReconcileAll input from the fake store's current records.
func recs(st *fakeStore, ids ...string) []ServerRecord {
	out := []ServerRecord{}
	for _, id := range ids {
		if r, ok := st.Get(id); ok {
			out = append(out, r)
		}
	}
	return out
}

// Stuck STARTING with a live container (control-plane died mid-start, the
// container finished booting): must stop the container and force hibernated.
func TestReconcileStuckStartingWithLiveContainer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateStarting, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	_ = eng.Start(context.Background(), "mc_s1")
	rp := &fakeReprov{}

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), rp)

	if eng.IsRunning("mc_s1") {
		t.Fatal("container left running")
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated", r.State)
	}
	if len(rp.calls) != 0 {
		t.Fatalf("unexpected reprovision calls: %v", rp.calls)
	}
}

// Stuck STOPPING with a live container: finish the stop.
func TestReconcileStuckStoppingWithLiveContainer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateStopping, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	_ = eng.Start(context.Background(), "mc_s1")

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})

	if eng.IsRunning("mc_s1") {
		t.Fatal("container left running")
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated", r.State)
	}
}

// RUNNING in DB but the container is dead (OOM/manual stop): force hibernated
// so the meter stops billing a dead server.
func TestReconcileRunningWithDeadContainer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"}) // exists but not running

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})

	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated", r.State)
	}
}

// HIBERNATED in DB but the container runs (rogue): stop it, state unchanged.
func TestReconcileRogueContainer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	_ = eng.Start(context.Background(), "mc_s1")

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})

	if eng.IsRunning("mc_s1") {
		t.Fatal("rogue container left running")
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated (unchanged)", r.State)
	}
}

// Missing container (DB row without a container, the qa-survival case):
// reprovision and force hibernated.
func TestReconcileMissingContainerReprovisions(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	eng := NewFakeEngine() // mc_s1 never created -> missing
	rp := &fakeReprov{}

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), rp)

	if len(rp.calls) != 1 || rp.calls[0] != "s1" {
		t.Fatalf("reprovision calls = %v, want [s1]", rp.calls)
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated", r.State)
	}
}

// Reprovision failure: log-and-retry-next-tick — state must NOT change.
func TestReconcileReprovisionErrorKeepsState(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateStarting, RamMB: 2048})
	eng := NewFakeEngine()
	rp := &fakeReprov{err: errors.New("no free port")}

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), rp)

	if r, _ := st.Get("s1"); r.State != StateStarting {
		t.Fatalf("state=%v, want starting (unchanged)", r.State)
	}
}

// Consistent pairs (running+running, hibernated+stopped) must be untouched.
func TestReconcileConsistentStatesUntouched(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "run", Container: "mc_run", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	st.addRec(ServerRecord{ID: "hib", Container: "mc_hib", Addr: "127.0.0.1:25601", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_run"})
	_ = eng.Start(context.Background(), "mc_run")
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_hib"})
	rp := &fakeReprov{}

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "run", "hib"), rp)

	if !eng.IsRunning("mc_run") {
		t.Fatal("running container was stopped")
	}
	if r, _ := st.Get("run"); r.State != StateRunning {
		t.Fatalf("run state=%v, want running", r.State)
	}
	if r, _ := st.Get("hib"); r.State != StateHibernated {
		t.Fatalf("hib state=%v, want hibernated", r.State)
	}
	if len(rp.calls) != 0 {
		t.Fatalf("unexpected reprovision calls: %v", rp.calls)
	}
}

// A held per-server lock means a transition is in flight — skip the server.
func TestReconcileSkipsLockedServer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateStarting, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	_ = eng.Start(context.Background(), "mc_s1")
	c := newReconcileController(st, eng)

	l := c.lockFor("s1")
	l.Lock()
	defer l.Unlock()
	c.ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})

	if !eng.IsRunning("mc_s1") {
		t.Fatal("locked server's container was touched")
	}
	if r, _ := st.Get("s1"); r.State != StateStarting {
		t.Fatalf("state=%v, want starting (untouched)", r.State)
	}
}

// A Status error on one server must not stop the loop for the others.
func TestReconcileStatusErrorSkipsServerOnly(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "bad", Container: "mc_bad", Addr: "127.0.0.1:25600", State: StateStarting, RamMB: 2048})
	st.addRec(ServerRecord{ID: "ok", Container: "mc_ok", Addr: "127.0.0.1:25601", State: StateStarting, RamMB: 2048})
	eng := NewFakeEngine()
	eng.SetStatusErr("mc_bad", errors.New("docker hiccup"))
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_ok"})
	_ = eng.Start(context.Background(), "mc_ok")

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "bad", "ok"), &fakeReprov{})

	if r, _ := st.Get("bad"); r.State != StateStarting {
		t.Fatalf("bad state=%v, want starting (untouched on error)", r.State)
	}
	if r, _ := st.Get("ok"); r.State != StateHibernated {
		t.Fatalf("ok state=%v, want hibernated", r.State)
	}
}

// Stop failure in the force-hibernated branch must leave state unchanged —
// flipping to hibernated while the container may still run would create the
// exact db=hibernated/container=running corruption reconcile exists to fix.
func TestReconcileStopErrorKeepsState(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateStarting, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	_ = eng.Start(context.Background(), "mc_s1")
	eng.SetStopErr("mc_s1", errors.New("docker stop failed"))

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})

	if r, _ := st.Get("s1"); r.State != StateStarting {
		t.Fatalf("state=%v, want starting (unchanged while container may run)", r.State)
	}
}

// A latched id (a node move or a held rename — ADR-0083, Task 16 fix C1) is
// owned by that operation: a held rename leaves mc_<old> missing on purpose
// (the node already renamed it), and ContainerMissing → Reprovision here would
// boot the old id on a fresh port into an empty world. The reviewer's probe
// shape: Moving("s1") true, mc_s1 missing — no Reprovision, no state change.
func TestReconcileSkipsALatchedServer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine() // mc_s1 missing: the node step renamed it to mc_<new>
	rp := &fakeReprov{}
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		Moving: func(id string) bool { return id == "s1" },
	})

	c.ReconcileAll(context.Background(), recs(st, "s1"), rp)

	if len(rp.calls) != 0 {
		t.Fatalf("reprovision calls = %v — a latched id must not be reprovisioned", rp.calls)
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated (untouched)", r.State)
	}
}

// Hibernated server whose container was removed (docker rm): reprovision,
// state stays hibernated.
func TestReconcileHibernatedMissingContainerReprovisions(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine() // never created -> missing
	rp := &fakeReprov{}

	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), rp)

	if len(rp.calls) != 1 || rp.calls[0] != "s1" {
		t.Fatalf("reprovision calls = %v, want [s1]", rp.calls)
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated", r.State)
	}
}

// Orphaned INSTALLING (control-plane died, no in-process installer): flip to
// install_failed AND remove the leaked SETUP_ONLY container — otherwise it
// lingers holding a CPU/RAM slot that capacity accounting (which excludes
// install_failed) believes is free, violating the anti-oversell invariant.
func TestReconcileRemovesOrphanedInstallContainer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateInstalling, RamMB: 4096})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})

	// Default config has InstallActive nil -> no live install -> orphaned.
	newReconcileController(st, eng).ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})

	if r, _ := st.Get("s1"); r.State != StateInstallFailed {
		t.Fatalf("state=%v, want install_failed", r.State)
	}
	if !eng.Removed("mc_s1") {
		t.Fatal("orphaned installer container was not removed (slot leak)")
	}
}

// WithServerLock must hold the same per-server lock the reconciler honors:
// while fn runs, reconcile skips the server; after release it heals normally.
func TestWithServerLockSerializesReconcile(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateStarting, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	_ = eng.Start(context.Background(), "mc_s1")
	c := newReconcileController(st, eng)

	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- c.WithServerLock("s1", func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered

	c.ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})
	if r, _ := st.Get("s1"); r.State != StateStarting {
		t.Fatalf("state=%v, want starting (untouched while locked)", r.State)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("WithServerLock err = %v", err)
	}
	c.ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated after release", r.State)
	}
}

// WithServerLock must return fn's error unchanged (the API layer passes
// gRPC status errors through it).
func TestWithServerLockReturnsFnError(t *testing.T) {
	c, _, _ := newTestController()
	want := errors.New("boom")
	if got := c.WithServerLock("s1", func() error { return want }); got != want {
		t.Fatalf("err = %v, want %v", got, want)
	}
}

// TestReconcileReportsCrash verifies that a container which died while the
// store still says RUNNING fires OnCrashDetected once, with the container's
// exit code and log tail, and that the repair itself still lands.
func TestReconcileReportsCrash(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"}) // created, never started → ContainerStopped
	eng.SetWaitResult("mc_s1", 255, nil)
	eng.SetLogs("mc_s1", "java: killed")

	var calls []string
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		OnCrashDetected: func(id string, code int64, tail string) {
			calls = append(calls, fmt.Sprintf("%s|%d|%s", id, code, tail))
		},
	})

	c.ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})

	if len(calls) != 1 || calls[0] != "s1|255|java: killed" {
		t.Fatalf("OnCrashDetected calls = %v, want one s1/255", calls)
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state = %v, want hibernated", r.State)
	}

	// Second pass: store and container now agree — no repeat alert.
	c.ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})
	if len(calls) != 1 {
		t.Fatalf("second reconcile re-alerted: %v", calls)
	}
}

// blockingWaitEngine wraps an Engine and makes Wait block until ctx is done,
// returning ctx.Err() — the shared fakeEngine ignores ctx entirely, so this
// test-only wrapper is the only way to simulate a Wait call that actually
// respects cancellation/timeout the way the real dockerEngine does. All other
// methods forward unchanged to the wrapped Engine.
type blockingWaitEngine struct {
	Engine
}

func (b *blockingWaitEngine) Wait(ctx context.Context, _ string) (int64, error) {
	<-ctx.Done()
	return -1, ctx.Err()
}

// TestReconcileCrashWaitIsBounded locks in that the crash-detection Wait call
// in reconcileOne is bounded by its own timeout, independent of the ctx the
// caller passed to ReconcileAll. Production threads context.Background() with
// no deadline all the way from main.go, so an unbounded Wait on a container
// that never becomes not-running (e.g. an operator ran `docker start` on it
// again between the reconciler's Status snapshot and the Wait call) would
// block forever — wedging the non-reentrant per-server lock, which stalls
// reconciliation for every server on the node and blocks any later
// wake-on-join or panel Start for this server.
func TestReconcileCrashWaitIsBounded(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	inner := NewFakeEngine()
	_ = inner.Create(context.Background(), ContainerSpec{Name: "mc_s1"}) // created, never started → ContainerStopped
	inner.SetLogs("mc_s1", "java: killed")
	eng := &blockingWaitEngine{Engine: inner}

	var calls []string
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		OnCrashDetected: func(id string, code int64, tail string) {
			calls = append(calls, fmt.Sprintf("%s|%d|%s", id, code, tail))
		},
	})

	done := make(chan struct{})
	go func() {
		c.ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(7 * time.Second):
		t.Fatal("ReconcileAll did not return within 7s: crash-detection Wait is unbounded and is holding the per-server lock forever")
	}

	if len(calls) != 1 || calls[0] != "s1|-1|java: killed" {
		t.Fatalf("OnCrashDetected calls = %v, want one s1 with the unknown (-1) code", calls)
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state = %v, want hibernated", r.State)
	}
}

// blockingLogsEngine wraps an Engine and makes Logs block until ctx is done,
// returning ctx.Err() — mirrors blockingWaitEngine but for the Logs call made
// just below Wait in the crash-detection branch. The real dockerEngine.Logs
// calls ContainerLogs then stdcopy.StdCopy to EOF with no ctx.Done() arm, so a
// wedged dockerd blocks it forever; this test-only wrapper is the only way to
// simulate that against the fake engine, which ignores ctx entirely.
type blockingLogsEngine struct {
	Engine
}

func (b *blockingLogsEngine) Logs(ctx context.Context, _ string, _ int) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// TestReconcileCrashLogsIsBounded locks in that the crash-detection Logs call
// in reconcileOne is bounded by its own timeout, independent of the ctx the
// caller passed to ReconcileAll (production threads context.Background() with
// no deadline all the way from main.go). An unbounded Logs call against a
// wedged dockerd would block forever — wedging the non-reentrant per-server
// lock, which stalls reconciliation for every server on the node (and the
// seedIdleMonitor/BakeNext goroutine that shares it) and blocks any later
// wake-on-join or panel Start for this server.
func TestReconcileCrashLogsIsBounded(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	inner := NewFakeEngine()
	_ = inner.Create(context.Background(), ContainerSpec{Name: "mc_s1"}) // created, never started → ContainerStopped
	inner.SetWaitResult("mc_s1", 137, nil)
	eng := &blockingLogsEngine{Engine: inner}

	var calls []string
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		OnCrashDetected: func(id string, code int64, tail string) {
			calls = append(calls, fmt.Sprintf("%s|%d|%s", id, code, tail))
		},
	})

	done := make(chan struct{})
	go func() {
		c.ReconcileAll(context.Background(), recs(st, "s1"), &fakeReprov{})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(7 * time.Second):
		t.Fatal("ReconcileAll did not return within 7s: crash-detection Logs is unbounded and is holding the per-server lock forever")
	}

	if len(calls) != 1 || calls[0] != "s1|137|" {
		t.Fatalf("OnCrashDetected calls = %v, want one s1/137 with an empty (timed-out) tail", calls)
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state = %v, want hibernated", r.State)
	}
}

// TestReconcileSkipsOtherNodes ensures that a server assigned to a different
// node (eu-1) is never touched by a controller scoped to the local node (na-1),
// even if the container is running (rogue from local node's perspective).
// This is the QA-B1 blocker: control's reconciler must not kill a remote-node
// agent's container.
func TestReconcileSkipsOtherNodes(t *testing.T) {
	st := newFakeStore()
	// eu-x is on eu-1, DB=hibernated but engine has a running container —
	// without the node filter the reconciler would stop it as "rogue".
	st.addRec(ServerRecord{ID: "eu-x", Container: "mc_eu-x", NodeID: "eu-1", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_eu-x"})
	_ = eng.Start(context.Background(), "mc_eu-x")

	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		NodeID: "na-1", StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})
	c.ReconcileAll(context.Background(), recs(st, "eu-x"), &fakeReprov{})

	if !eng.IsRunning("mc_eu-x") {
		t.Fatal("reconciler must not stop a server on another node (eu-1 != na-1)")
	}
}
