package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type readyOnceProber struct{ calls int32 }

// stopFailEngine starts fine but always fails to stop.
type stopFailEngine struct{ *fakeEngine }

func (e *stopFailEngine) Stop(context.Context, string) error { return errors.New("boom") }

func TestHibernateStopErrorResetsToRunning(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateRunning})
	c := NewController(st, &stopFailEngine{NewFakeEngine()}, &readyOnceProber{},
		ControllerConfig{StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})
	if err := c.Hibernate(context.Background(), "s1"); err == nil {
		t.Fatal("expected error from failing Stop")
	}
	if r, _ := st.Get("s1"); r.State != StateRunning {
		t.Fatalf("state after failed stop = %v, want RUNNING", r.State)
	}
}

// gatedStopEngine blocks Stop until release is closed — models the 30s
// ContainerStop grace so tests can observe the intermediate STOPPING state.
type gatedStopEngine struct {
	Engine
	release chan struct{}
}

func (e *gatedStopEngine) Stop(ctx context.Context, c string) error {
	<-e.release
	return e.Engine.Stop(ctx, c)
}

// waitState polls until the server reaches want or the deadline passes.
func waitState(t *testing.T, st *fakeStore, id string, want State) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if r, _ := st.Get(id); r.State == want {
			return
		}
		if time.Now().After(deadline) {
			r, _ := st.Get(id)
			t.Fatalf("state=%v, want %v", r.State, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHibernateAsyncReturnsBeforeStopCompletes(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateRunning})
	eng := &gatedStopEngine{Engine: NewFakeEngine(), release: make(chan struct{})}
	c := NewController(st, eng, alwaysReadyProbe{},
		ControllerConfig{StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})

	if err := c.HibernateAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("HibernateAsync: %v", err)
	}
	// Submit returned while Stop is still gated: state must already be STOPPING.
	if r, _ := st.Get("s1"); r.State != StateStopping {
		t.Fatalf("state right after submit = %v, want STOPPING", r.State)
	}
	close(eng.release)
	waitState(t, st, "s1", StateHibernated)
}

func TestHibernateAsyncStopErrorResetsToRunning(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateRunning})
	c := NewController(st, &stopFailEngine{NewFakeEngine()}, &readyOnceProber{},
		ControllerConfig{StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})
	if err := c.HibernateAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("HibernateAsync: %v", err)
	}
	waitState(t, st, "s1", StateRunning)
}

func TestHibernateAsyncUnknownServer(t *testing.T) {
	st := newFakeStore()
	c := NewController(st, NewFakeEngine(), alwaysReadyProbe{},
		ControllerConfig{StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})
	if err := c.HibernateAsync(context.Background(), "nope"); err == nil {
		t.Fatal("expected error for unknown server")
	}
}

func TestHibernateAsyncDoesNotBlockOnHeldLock(t *testing.T) {
	c, _, st := newTestController()
	// newTestController seeds s1 hibernated (see its doc); give it a running
	// state here so the queued stop below has real work to transition through.
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateRunning})
	// Hold the per-server lock like an in-flight readyLoop would.
	l := c.lockFor("s1")
	l.Lock()
	done := make(chan error, 1)
	go func() { done <- c.HibernateAsync(context.Background(), "s1") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("HibernateAsync: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HibernateAsync blocked on a held per-server lock")
	}
	// Release: the queued goroutine now runs the stop to completion.
	l.Unlock()
	waitState(t, st, "s1", StateHibernated)
}

func TestRestartAsyncHappyPath(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateRunning, RamMB: 2048})
	eng := &gatedStopEngine{Engine: NewFakeEngine(), release: make(chan struct{})}
	// Container must exist so the start phase can engine-start it again.
	_ = eng.Engine.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	c := NewController(st, eng, alwaysReadyProbe{},
		ControllerConfig{StartTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})

	if err := c.RestartAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("RestartAsync: %v", err)
	}
	if r, _ := st.Get("s1"); r.State != StateStopping {
		t.Fatalf("state right after submit = %v, want STOPPING", r.State)
	}
	close(eng.release)
	waitState(t, st, "s1", StateRunning) // stop -> hibernated -> starting -> running
}

func TestRestartAsyncRequiresRunning(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated})
	c := NewController(st, NewFakeEngine(), alwaysReadyProbe{},
		ControllerConfig{StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})
	if err := c.RestartAsync(context.Background(), "s1"); err == nil {
		t.Fatal("expected error: restart needs a running server")
	}
}

func TestRestartAsyncBackgroundGateFailureRecorded(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateRunning, RamMB: 2048, AccountID: "a1"})
	var mu sync.Mutex
	recorded := map[string]string{}
	c := NewController(st, NewFakeEngine(), alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1,
		BalanceOK: func(string) bool { return false }, // start gate refuses after the stop
		RecordStartError: func(id, msg string) {
			mu.Lock()
			recorded[id] = msg
			mu.Unlock()
		},
	})
	if err := c.RestartAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("RestartAsync submit: %v", err)
	}
	waitState(t, st, "s1", StateHibernated)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		msg, ok := recorded["s1"]
		mu.Unlock()
		if ok && msg != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("start-gate failure was not recorded: %q", msg)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (p *readyOnceProber) Ready(_ context.Context, _ string, _ bool) bool {
	return atomic.AddInt32(&p.calls, 1) > 1
}

// alwaysReadyProbe reports the server as ready on the first poll.
type alwaysReadyProbe struct{}

func (alwaysReadyProbe) Ready(_ context.Context, _ string, _ bool) bool { return true }

// neverReadyProbe never reports ready (simulates a server that fails to boot).
type neverReadyProbe struct{}

func (neverReadyProbe) Ready(_ context.Context, _ string, _ bool) bool { return false }

// toggleProbe reports not-ready until SetReady(true) is called. Thread-safe so a
// test goroutine can flip it while the controller's background readiness loop reads it.
type toggleProbe struct {
	mu    sync.Mutex
	ready bool
}

func (p *toggleProbe) SetReady(v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ready = v
}

func (p *toggleProbe) Ready(_ context.Context, _ string, _ bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ready
}

// waitForState polls the store until id reaches want or the timeout elapses.
func waitForState(t *testing.T, st *fakeStore, id string, want State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if r, ok := st.Get(id); ok && r.State == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	r, _ := st.Get(id)
	t.Fatalf("state for %q = %v, want %v within %s", id, r.State, want, timeout)
}

// TestStartAsyncReturnsBeforeReady proves StartAsync is non-blocking: it returns
// while the prober is still not-ready, with the server marked Starting; the
// background goroutine then drives it to Running once the prober flips ready.
func TestStartAsyncReturnsBeforeReady(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	probe := &toggleProbe{} // not-ready until flipped
	c := NewController(st, eng, probe, ControllerConfig{
		StartTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})

	if err := c.StartAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("StartAsync err = %v, want nil", err)
	}
	// Returned before ready: state must be Starting (NOT running) right now.
	if r, _ := st.Get("s1"); r.State != StateStarting {
		t.Fatalf("state right after StartAsync = %v, want STARTING", r.State)
	}
	if !eng.IsRunning("mc_s1") {
		t.Fatal("container should be started (admit ran synchronously)")
	}

	// Flip ready; the background goroutine must drive the server to Running.
	probe.SetReady(true)
	waitForState(t, st, "s1", StateRunning, 2*time.Second)
}

// TestStartAsyncGateFailsSynchronously verifies a start gate (over-quota) returns
// its error to the caller synchronously and starts NO background goroutine.
func TestStartAsyncGateFailsSynchronously(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, QuotaExceeded: true})
	eng := NewFakeEngine()
	c := NewController(st, eng, &toggleProbe{}, ControllerConfig{
		StartTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})

	err := c.StartAsync(context.Background(), "s1")
	if !errors.Is(err, ErrOverQuota) {
		t.Fatalf("err = %v, want ErrOverQuota", err)
	}
	if r, _ := st.Get("s1"); r.State == StateStarting {
		t.Fatalf("state = %v; gate failure must not leave server STARTING", r.State)
	}
	if eng.IsRunning("mc_s1") {
		t.Fatal("container started despite over-quota gate")
	}
}

// When a started container never becomes ready, EnsureRunning must STOP it (not
// leave it running while marking the server hibernated — that orphan would hold
// a core against the capacity invariant).
func TestEnsureRunningStopsContainerOnReadinessTimeout(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	c := NewController(st, eng, neverReadyProbe{},
		ControllerConfig{StartTimeout: 20 * time.Millisecond, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})

	if _, err := c.EnsureRunning(context.Background(), "s1"); err == nil {
		t.Fatal("expected not-ready error")
	}
	if eng.IsRunning("mc_s1") {
		t.Fatal("container left running after failed start — orphan / capacity over-commit")
	}
	if rec, _ := st.Get("s1"); rec.State != StateHibernated {
		t.Fatalf("state = %v, want hibernated", rec.State)
	}
}

// crashOnStartEngine starts the container but then always reports it exited
// (Status=Stopped) — simulating a server that crashes during boot.
type crashOnStartEngine struct{ *fakeEngine }

func (*crashOnStartEngine) Status(context.Context, string) (ContainerStatus, error) {
	return ContainerStopped, nil
}

// TestEnsureRunningFailsFastWhenContainerExitsDuringStartup proves the readiness
// loop bails out as soon as the container is observed exited, instead of polling a
// dead container for the entire StartTimeout (up to 10m on modded servers). The
// timeout is generous (1s) but the loop must return within a single poll's time.
func TestEnsureRunningFailsFastWhenContainerExitsDuringStartup(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := &crashOnStartEngine{NewFakeEngine()}
	c := NewController(st, eng, neverReadyProbe{},
		ControllerConfig{StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1})

	start := time.Now()
	_, err := c.EnsureRunning(context.Background(), "s1")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("EnsureRunning should fail when the container exits during startup")
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("took %v — did not fail fast (StartTimeout was 1s); polled a dead container", elapsed)
	}
	if eng.IsRunning("mc_s1") {
		t.Fatal("container left running after failed start")
	}
	if rec, _ := st.Get("s1"); rec.State != StateHibernated {
		t.Fatalf("state = %v, want hibernated", rec.State)
	}
}

// fakeStore is an in-memory ServerStore for controller tests. It holds multiple
// records keyed by id and tracks active (non-hibernated) allocation.
type fakeStore struct {
	mu   sync.Mutex
	recs map[string]ServerRecord
}

func newFakeStore() *fakeStore { return &fakeStore{recs: map[string]ServerRecord{}} }

// add registers a server record (hibernated by default).
func (f *fakeStore) add(id, container, addr string, ramMB int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs[id] = ServerRecord{ID: id, Container: container, Addr: addr, State: StateHibernated, RamMB: ramMB}
}

// addRec registers a record with an explicit state.
func (f *fakeStore) addRec(r ServerRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs[r.ID] = r
}

// generousCap is capacity large enough that the existing tests always admit.
var generousCap = Capacity{Cores: 1024, RAMMB: 1 << 20, HeadroomCores: 0}

func (f *fakeStore) Get(id string) (ServerRecord, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.recs[id]
	return r, ok
}
func (f *fakeStore) SetState(id string, s State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.recs[id]; ok {
		r.State = s
		f.recs[id] = r
	}
}

// RunningAllocation sums active (non-hibernated) servers and their RAM.
func (f *fakeStore) RunningAllocation() (count int, ramMB int) {
	return f.RunningAllocationForNode("")
}

// RunningAllocationForNode sums active (non-hibernated) servers on nodeID.
// nodeID == "" means all nodes (same as RunningAllocation).
func (f *fakeStore) RunningAllocationForNode(nodeID string) (count int, ramMB int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.recs {
		if nodeID != "" && r.NodeID != nodeID {
			continue
		}
		if r.State != StateHibernated && r.State != StateInstallFailed && r.State != StateStartFailed {
			count++
			ramMB += r.RamMB
		}
	}
	return
}

// RunningCPUs satisfies the optional cpuSummer interface for tiered admission tests.
func (f *fakeStore) RunningCPUs(cpusForRAM func(int) float64) float64 {
	return f.RunningCPUsForNode("", cpusForRAM)
}

// RunningCPUsForNode sums guaranteed CPUs of active servers on nodeID.
// nodeID == "" means all nodes (same as RunningCPUs).
func (f *fakeStore) RunningCPUsForNode(nodeID string, cpusForRAM func(int) float64) float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sum float64
	for _, r := range f.recs {
		if nodeID != "" && r.NodeID != nodeID {
			continue
		}
		if r.State != StateHibernated && r.State != StateInstallFailed && r.State != StateStartFailed {
			sum += cpusForRAM(r.RamMB)
		}
	}
	return sum
}

// RunningCPUsForNodePlan sums guaranteed CPUs of active servers on nodeID
// scoped to a single plan tier: free=true sums only Plan=="free" records,
// free=false sums everything else (paid). Satisfies the cpuSummer capability
// so free-pool admission tests exercise the real plan-scoped branch instead of
// the count×CpusPerServer fallback.
func (f *fakeStore) RunningCPUsForNodePlan(nodeID string, free bool, cpusForRAM func(int) float64) float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sum float64
	for _, r := range f.recs {
		if nodeID != "" && r.NodeID != nodeID {
			continue
		}
		if (r.Plan == "free") != free {
			continue
		}
		if r.State != StateHibernated && r.State != StateInstallFailed && r.State != StateStartFailed {
			sum += cpusForRAM(r.RamMB)
		}
	}
	return sum
}

// State is a convenience accessor for tests that only need the current state.
func (f *fakeStore) State(id string) State {
	r, _ := f.Get(id)
	return r.State
}

func newTestController() (*controller, *fakeEngine, *fakeStore) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated})
	eng := NewFakeEngine()
	c := NewController(st, eng, &readyOnceProber{}, ControllerConfig{
		StartTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})
	return c, eng, st
}

func TestEnsureRunningStartsAndReturnsAddr(t *testing.T) {
	c, eng, st := newTestController()
	addr, err := c.EnsureRunning(context.Background(), "s1")
	if err != nil || addr != "127.0.0.1:25575" {
		t.Fatalf("addr=%q err=%v", addr, err)
	}
	if !eng.IsRunning("mc_s1") {
		t.Fatal("container not started")
	}
	if r, _ := st.Get("s1"); r.State != StateRunning {
		t.Fatalf("state=%v want RUNNING", r.State)
	}
}

func TestEnsureRunningSingleFlight(t *testing.T) {
	c, eng, _ := newTestController()
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = c.EnsureRunning(context.Background(), "s1") }()
	}
	wg.Wait()
	if got := eng.Starts("mc_s1"); got != 1 {
		t.Fatalf("expected exactly 1 start, got %d", got)
	}
}

func TestHibernateWaitsForInflightStart(t *testing.T) {
	c, eng, st := newTestController()
	// Kick off a start and a concurrent hibernate; the per-server lock must serialize them.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = c.EnsureRunning(context.Background(), "s1") }()
	go func() { defer wg.Done(); _ = c.Hibernate(context.Background(), "s1") }()
	wg.Wait()
	// Final state must be a terminal one (running or hibernated), never an illegal interleave.
	r, _ := st.Get("s1")
	if r.State != StateRunning && r.State != StateHibernated {
		t.Fatalf("illegal final state %v", r.State)
	}
	_ = eng
}

func TestCapacitySnapshot(t *testing.T) {
	st := newFakeStore()
	// Two active (non-hibernated) servers summing 4096 MB so RunningAllocation()
	// reports (2, 4096); hibernated records would not count.
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	st.addRec(ServerRecord{ID: "s2", Container: "mc_s2", Addr: "127.0.0.1:25601", State: StateRunning, RamMB: 2048})
	c := NewController(st, NewFakeEngine(), alwaysReadyProbe{}, ControllerConfig{
		Cap:           Capacity{Cores: 14, RAMMB: 112640, HeadroomCores: 1},
		CpusPerServer: 1,
	})
	s := c.CapacitySnapshot()
	if s.CoresUsable != 13 || s.CoresUsed != 2 || s.RAMUsableMB != 112640 || s.RAMUsedMB != 4096 || s.ActiveServers != 2 || s.CpusPerServer != 1 {
		t.Fatalf("snapshot = %+v", s)
	}
}

// TestCapacitySnapshotSplitsFreeAndPaidButTotalsBoth is the C1 fix: CoresUsed
// must be the TOTAL guaranteed cpu across every active server regardless of
// plan (the honest /status transparency number — restoring the pre-free-tier
// meaning), while PaidCoresUsed/FreeCoresUsed expose the underlying split and
// FreePoolCores mirrors the configured budget. Admission itself does not use
// this total (it uses the split sums directly — see admit()).
func TestCapacitySnapshotSplitsFreeAndPaidButTotalsBoth(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "free-1", Container: "mc_free_1", Addr: "127.0.0.1:25700", State: StateRunning, RamMB: 2048, Plan: "free"})
	st.addRec(ServerRecord{ID: "paid-1", Container: "mc_paid_1", Addr: "127.0.0.1:25701", State: StateRunning, RamMB: 4096, Plan: "metered"})
	tiers := CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 4096, CPUs: 1.0}}.Sorted()
	c := NewController(st, NewFakeEngine(), alwaysReadyProbe{}, ControllerConfig{
		Cap:           Capacity{Cores: 8, RAMMB: 1 << 20, HeadroomCores: 1, FreePoolCores: 2},
		CpusPerServer: 1,
		CPUTiers:      tiers,
	})
	s := c.CapacitySnapshot()
	if s.PaidCoresUsed != 1.0 {
		t.Fatalf("PaidCoresUsed = %v, want 1.0", s.PaidCoresUsed)
	}
	if s.FreeCoresUsed != 0.5 {
		t.Fatalf("FreeCoresUsed = %v, want 0.5", s.FreeCoresUsed)
	}
	if s.CoresUsed != 1.5 {
		t.Fatalf("CoresUsed = %v, want 1.5 (total paid+free — the transparency number)", s.CoresUsed)
	}
	if s.FreePoolCores != 2 {
		t.Fatalf("FreePoolCores = %v, want 2", s.FreePoolCores)
	}
	if s.CoresUsable != 7 {
		t.Fatalf("CoresUsable = %v, want 7 (Cores-Headroom; the subtractive paid ceiling is admit()'s concern, not this transparency field)", s.CoresUsable)
	}
}

func TestEnsureRunningRefusesWhenLowOnDisk(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		MinFreeDiskMB: 2048,
		DataRoot:      "/data",
		FreeDiskMB:    func(string) (int64, error) { return 1024, nil }, // below floor
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "s1"); err != ErrNodeLowOnDisk {
		t.Fatalf("err = %v, want ErrNodeLowOnDisk", err)
	}
	if eng.IsRunning("mc_s1") {
		t.Fatal("container started despite low disk")
	}
}

func TestEnsureRunningRefusesWhenOverQuota(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, QuotaExceeded: true})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "s1"); err != ErrOverQuota {
		t.Fatalf("err = %v, want ErrOverQuota", err)
	}
	if eng.IsRunning("mc_s1") {
		t.Fatal("container started despite over-quota flag")
	}
}

// Переезжающий сервер не будит НИ один путь: контейнер, стартовавший на
// источнике посреди копирования, делает копию протухшей.
func TestAdmitRefusesWhileMoving(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		Moving: func(id string) bool { return id == "s1" },
	})
	l := c.lockFor("s1")
	l.Lock()
	_, _, _, err := c.admit(context.Background(), "s1", l, true)
	if !errors.Is(err, ErrServerMoving) {
		t.Fatalf("want ErrServerMoving, got %v", err)
	}
	// The actual property this gate exists for (review finding 9, mirrors
	// TestEnsureRunningRefusesWhenOverQuota above): the container must never
	// have been started — that's the honesty-of-copy guarantee, not just the
	// error value.
	if eng.IsRunning("mc_s1") {
		t.Fatal("container started despite the in-flight move")
	}
}

// A nil Moving closure must not gate anything — agents and pre-existing
// tests never set it.
func TestAdmitAllowsWhenMovingUnset(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	c := NewController(st, NewFakeEngine(), alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})
	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("EnsureRunning: %v", err)
	}
}

func TestEnsureRunningProceedsWhenDiskAboveFloor(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		MinFreeDiskMB: 2048,
		DataRoot:      "/data",
		FreeDiskMB:    func(string) (int64, error) { return 8192, nil }, // above floor
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if !eng.IsRunning("mc_s1") {
		t.Fatal("container not started")
	}
}

// A statfs error must fail open — a transient disk-stat failure shouldn't block starts.
func TestEnsureRunningFailsOpenOnDiskStatError(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		MinFreeDiskMB: 2048,
		DataRoot:      "/data",
		FreeDiskMB:    func(string) (int64, error) { return 0, errors.New("statfs boom") },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("err = %v, want nil (fail-open)", err)
	}
}

func TestEnsureRunningRefusesOverCapacity(t *testing.T) {
	// capacity: 2 cores - 1 headroom = 1 usable; cpusPerServer 1 => 1 active server max.
	store := newFakeStore() // helper in this test file; supports Get/SetState/RunningAllocation
	store.add("s1", "mc_s1", "127.0.0.1:25600", 4096)
	store.add("s2", "mc_s2", "127.0.0.1:25601", 4096)
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: Capacity{Cores: 2, RAMMB: 8192, HeadroomCores: 1}, CpusPerServer: 1,
	}
	c := NewController(store, eng, alwaysReadyProbe{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("s1 should start: %v", err)
	}
	// s1 now active (1 usable core consumed) -> s2 must be refused.
	if _, err := c.EnsureRunning(context.Background(), "s2"); err != ErrNodeAtCapacity {
		t.Fatalf("s2 err = %v, want ErrNodeAtCapacity", err)
	}
}

// --- Free-pool moat (spec §5a): free-tier CPU admission must be accounted in
// a wholly separate budget (Cap.FreePoolCores) from the paid capacity
// guarantee (Cap.Cores - Cap.HeadroomCores). Neither pool may see the other's
// usage, so a bug or overload in one can never erode the other's guarantee.

// TestFreeWakeRefusedWhenFreePoolBusyButPaidStillAdmits: a free-pool that is
// already full refuses a new free wake with ErrFreePoolBusy, while a paid
// server with plenty of paid headroom admits normally — the two pools are
// independent.
func TestFreeWakeRefusedWhenFreePoolBusyButPaidStillAdmits(t *testing.T) {
	st := newFakeStore()
	// Free server already using the entire free pool (0.5 cores == FreePoolCores).
	st.addRec(ServerRecord{ID: "free-run", Container: "mc_free_run", Addr: "127.0.0.1:25700", State: StateRunning, RamMB: 2048, Plan: "free"})
	// New free candidate would push free usage over the pool.
	st.addRec(ServerRecord{ID: "free-new", Container: "mc_free_new", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 2048, Plan: "free"})
	// Paid candidate with plenty of paid headroom (Cores=8, Headroom=0).
	st.addRec(ServerRecord{ID: "paid-new", Container: "mc_paid_new", Addr: "127.0.0.1:25702", State: StateHibernated, RamMB: 4096, Plan: "metered"})
	eng := NewFakeEngine()
	tiers := CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 8192, CPUs: 1.0}}.Sorted()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap:           Capacity{Cores: 8, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 0.5},
		CpusPerServer: 1.0,
		CPUTiers:      tiers,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "free-new"); err != ErrFreePoolBusy {
		t.Fatalf("free-new err = %v, want ErrFreePoolBusy", err)
	}
	if eng.IsRunning("mc_free_new") {
		t.Fatal("free server started despite full free pool")
	}
	if _, err := c.EnsureRunning(context.Background(), "paid-new"); err != nil {
		t.Fatalf("paid-new should admit despite the free pool being full: %v", err)
	}
}

// TestFreeWakeCountersTrackAttemptsAndBusy (scale-up spec §3.4): the controller
// counts every free-plan admission that reaches the capacity gate
// (FreeWakeAttempts) and every ErrFreePoolBusy refusal (FreeWakeBusy) — the
// collision-rate inputs for the operator's K<->5% rule. One successful free
// wake (free-a, which fills the 0.5-core pool) followed by one busy refusal
// (free-b) must land at attempts=2, busy=1; a subsequent paid wake must not
// move either counter.
func TestFreeWakeCountersTrackAttemptsAndBusy(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "free-a", Container: "mc_free_a", Addr: "127.0.0.1:25700", State: StateHibernated, RamMB: 2048, Plan: "free"})
	st.addRec(ServerRecord{ID: "free-b", Container: "mc_free_b", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 2048, Plan: "free"})
	st.addRec(ServerRecord{ID: "paid-new", Container: "mc_paid_new", Addr: "127.0.0.1:25702", State: StateHibernated, RamMB: 4096, Plan: "metered"})
	eng := NewFakeEngine()
	tiers := CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 8192, CPUs: 1.0}}.Sorted()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap:           Capacity{Cores: 8, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 0.5},
		CpusPerServer: 1.0,
		CPUTiers:      tiers,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "free-a"); err != nil {
		t.Fatalf("free-a should admit (fills the free pool exactly): %v", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "free-b"); err != ErrFreePoolBusy {
		t.Fatalf("free-b err = %v, want ErrFreePoolBusy", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "paid-new"); err != nil {
		t.Fatalf("paid-new should admit against the untouched paid budget: %v", err)
	}

	snap := c.CapacitySnapshot()
	if snap.FreeWakeAttempts != 2 {
		t.Fatalf("FreeWakeAttempts = %d, want 2", snap.FreeWakeAttempts)
	}
	if snap.FreeWakeBusy != 1 {
		t.Fatalf("FreeWakeBusy = %d, want 1", snap.FreeWakeBusy)
	}
}

// Spec §2.6: paid wake-pressure counters — the operator's thermometer for
// peak-time ErrNodeAtCapacity refusals (a sleeping server is pinned to its
// node's disk, so a full node honestly refuses its wake even when a sibling
// node idles; the counter says when that starts happening). One successful
// paid wake + one cores-refused + one RAM-refused -> attempts=3, busy=2.
// Free wakes touch neither counter (and vice versa).
func TestPaidWakeCountersTrackAttemptsAndBusy(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "paid-a", Container: "mc_paid_a", Addr: "127.0.0.1:25710", State: StateHibernated, RamMB: 2048, Plan: "metered"})
	st.addRec(ServerRecord{ID: "paid-b", Container: "mc_paid_b", Addr: "127.0.0.1:25711", State: StateHibernated, RamMB: 8192, Plan: "metered"})
	st.addRec(ServerRecord{ID: "paid-c", Container: "mc_paid_c", Addr: "127.0.0.1:25712", State: StateHibernated, RamMB: 16384, Plan: "metered"})
	st.addRec(ServerRecord{ID: "free-x", Container: "mc_free_x", Addr: "127.0.0.1:25713", State: StateHibernated, RamMB: 512, Plan: "free"})
	eng := NewFakeEngine()
	tiers := CPUTiers{{RamMB: 2048, CPUs: 1.0}, {RamMB: 8192, CPUs: 2.0}}.Sorted()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		// Paid ceiling = Cores-Headroom-FreePoolCores = 2-0-0 = 2.0 cores.
		// RAMMB=10240 admits paid-a (2048) + paid-b (8192) together, so
		// paid-b's refusal below is purely cores-driven, not RAM-driven.
		Cap:           Capacity{Cores: 2, RAMMB: 10240, HeadroomCores: 0, FreePoolCores: 0},
		CpusPerServer: 1.0,
		CPUTiers:      tiers,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "paid-a"); err != nil {
		t.Fatalf("paid-a should admit (1.0 of 2.0 paid cores): %v", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "paid-b"); err != ErrNodeAtCapacity {
		t.Fatalf("paid-b err = %v, want ErrNodeAtCapacity (cores-refused: 1.0+2.0 > 2.0 ceiling)", err)
	}
	// paid-c's RAM alone (16384) exceeds the remaining RAM budget (10240 -
	// already-running paid-a's 2048 = 8192 left), so it is refused on the
	// RAM path regardless of its cores.
	if _, err := c.EnsureRunning(context.Background(), "paid-c"); err != ErrNodeAtCapacity {
		t.Fatalf("paid-c err = %v, want ErrNodeAtCapacity (RAM-refused)", err)
	}
	// Free wake must not move either paid counter (and vice versa, verified
	// by TestFreeWakeCountersTrackAttemptsAndBusy above).
	if _, err := c.EnsureRunning(context.Background(), "free-x"); err != ErrFreePoolBusy {
		t.Fatalf("free-x err = %v, want ErrFreePoolBusy (FreePoolCores=0)", err)
	}

	snap := c.CapacitySnapshot()
	if snap.PaidWakeAttempts != 3 {
		t.Fatalf("PaidWakeAttempts = %d, want 3", snap.PaidWakeAttempts)
	}
	if snap.PaidWakeBusy != 2 {
		t.Fatalf("PaidWakeBusy = %d, want 2", snap.PaidWakeBusy)
	}
}

// Spec §2.6 follow-up: the counter says a paying wake was refused, it does not
// say WHOSE. RecentPaidRefusals carries the identity of each refusal alongside
// the counter, because on an agent node nothing else does: the whole refusal
// (edge join -> agent EdgeService -> this admit) happens without the control
// plane ever seeing the server id. Same fixture as the counters test above:
// paid-b is cores-refused, paid-c is RAM-refused, free-x must leave no trace.
func TestPaidRefusalsRecordWhichServerWasRefused(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "paid-a", Container: "mc_paid_a", Addr: "127.0.0.1:25710", State: StateHibernated, RamMB: 2048, Plan: "metered"})
	st.addRec(ServerRecord{ID: "paid-b", Container: "mc_paid_b", Addr: "127.0.0.1:25711", State: StateHibernated, RamMB: 8192, Plan: "metered"})
	st.addRec(ServerRecord{ID: "paid-c", Container: "mc_paid_c", Addr: "127.0.0.1:25712", State: StateHibernated, RamMB: 16384, Plan: "metered"})
	st.addRec(ServerRecord{ID: "free-x", Container: "mc_free_x", Addr: "127.0.0.1:25713", State: StateHibernated, RamMB: 512, Plan: "free"})
	eng := NewFakeEngine()
	tiers := CPUTiers{{RamMB: 2048, CPUs: 1.0}, {RamMB: 8192, CPUs: 2.0}}.Sorted()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap:           Capacity{Cores: 2, RAMMB: 10240, HeadroomCores: 0, FreePoolCores: 0},
		CpusPerServer: 1.0,
		CPUTiers:      tiers,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "paid-a"); err != nil {
		t.Fatalf("paid-a should admit: %v", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "paid-b"); err != ErrNodeAtCapacity {
		t.Fatalf("paid-b err = %v, want ErrNodeAtCapacity (cores)", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "paid-c"); err != ErrNodeAtCapacity {
		t.Fatalf("paid-c err = %v, want ErrNodeAtCapacity (RAM)", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "free-x"); err != ErrFreePoolBusy {
		t.Fatalf("free-x err = %v, want ErrFreePoolBusy", err)
	}

	got := c.CapacitySnapshot().RecentPaidRefusals
	if len(got) != 2 {
		t.Fatalf("RecentPaidRefusals = %+v, want 2 entries (paid-b cores, paid-c ram; free-x is a different pool)", got)
	}
	if got[0].ServerID != "paid-b" || got[0].Reason != RefusalReasonCores {
		t.Fatalf("entry[0] = %+v, want paid-b refused on cores", got[0])
	}
	if got[0].RamMB != 8192 || got[0].CPUs != 2.0 || got[0].Plan != "metered" {
		t.Fatalf("entry[0] = %+v, want the ask that was refused (8192 MB / 2.0 cores / metered)", got[0])
	}
	if got[1].ServerID != "paid-c" || got[1].Reason != RefusalReasonRAM {
		t.Fatalf("entry[1] = %+v, want paid-c refused on ram", got[1])
	}
	// Seq must equal the counter value at the moment of each refusal: the
	// control side consumes entries by "seq > last seq I saw on this node",
	// so a seq that doesn't track PaidWakeBusy would replay or skip refusals.
	if got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("seqs = %d,%d, want 1,2 (must track PaidWakeBusy)", got[0].Seq, got[1].Seq)
	}
	if got[0].At.IsZero() || got[1].At.IsZero() {
		t.Fatalf("refusal timestamps must be set: %+v", got)
	}
}

// The ring is a bounded diagnostic tail, not a log: a node under sustained
// pressure must not grow it without limit, and the entries it keeps must be
// the NEWEST ones (an operator alerted now cares about what just failed).
func TestPaidRefusalRingKeepsNewestAndIsBounded(t *testing.T) {
	st := newFakeStore()
	eng := NewFakeEngine()
	// Zero paid ceiling: every paid wake is refused on the cores path.
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap:           Capacity{Cores: 0, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 0},
		CpusPerServer: 1.0,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	total := paidRefusalRingSize + 5
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("paid-%02d", i)
		st.addRec(ServerRecord{ID: id, Container: "mc_" + id, Addr: "127.0.0.1:25800", State: StateHibernated, RamMB: 2048, Plan: "metered"})
		if _, err := c.EnsureRunning(context.Background(), id); err != ErrNodeAtCapacity {
			t.Fatalf("%s err = %v, want ErrNodeAtCapacity", id, err)
		}
	}

	got := c.CapacitySnapshot().RecentPaidRefusals
	if len(got) != paidRefusalRingSize {
		t.Fatalf("len = %d, want %d (bounded ring)", len(got), paidRefusalRingSize)
	}
	wantFirst := fmt.Sprintf("paid-%02d", total-paidRefusalRingSize)
	if got[0].ServerID != wantFirst {
		t.Fatalf("oldest kept = %q, want %q (ring must drop the oldest, not the newest)", got[0].ServerID, wantFirst)
	}
	if got[len(got)-1].ServerID != fmt.Sprintf("paid-%02d", total-1) {
		t.Fatalf("newest kept = %q, want the last refusal", got[len(got)-1].ServerID)
	}
	// Snapshot must hand out a copy: a caller ranging over the slice while the
	// node keeps refusing must not observe the ring mutating under it.
	got[0].ServerID = "tampered"
	if again := c.CapacitySnapshot().RecentPaidRefusals; again[0].ServerID == "tampered" {
		t.Fatal("CapacitySnapshot must return a copy of the ring, not the ring itself")
	}
}

// TestPaidAdmissionExcludesFreeServerCPUs verifies a free server's guaranteed
// CPU never counts toward the PAID SUM (as opposed to the paid CEILING, which
// is deliberately reduced by FreePoolCores — I4): with Cores=4/Headroom=0/
// FreePoolCores=3 (paid ceiling = 4-0-3 = 1.0) and an already-running free
// server consuming 1.0 CPU out of its generous 3-core free pool, a new paid
// server that itself costs exactly 1.0 CPU must still admit at the paid
// ceiling — proof the paid sum excludes the free server (if it didn't, the
// paid sum would already be 1.0 before paid-new is even counted, and it would
// be refused).
func TestPaidAdmissionExcludesFreeServerCPUs(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "free-run", Container: "mc_free_run", Addr: "127.0.0.1:25700", State: StateRunning, RamMB: 8192, Plan: "free"})
	st.addRec(ServerRecord{ID: "paid-new", Container: "mc_paid_new", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 8192, Plan: "metered"})
	eng := NewFakeEngine()
	tiers := CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 8192, CPUs: 1.0}}.Sorted()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		// Free pool is generous (3 cores, only 1.0 used by free-run) and carved
		// out of a 4-core node, leaving exactly 1.0 paid core (I4 subtractive
		// ceiling: Cores-Headroom-FreePoolCores = 4-0-3 = 1).
		Cap:           Capacity{Cores: 4, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 3},
		CpusPerServer: 1.0,
		CPUTiers:      tiers,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "paid-new"); err != nil {
		t.Fatalf("paid-new should admit at the boundary (free server's CPU must not count against paid budget): %v", err)
	}
}

// TestFreePoolZeroRefusesEveryFreeWake verifies FreePoolCores=0 (free tier
// disabled on this node) refuses every free wake, even a tiny one.
func TestFreePoolZeroRefusesEveryFreeWake(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "free-new", Container: "mc_free_new", Addr: "127.0.0.1:25700", State: StateHibernated, RamMB: 512, Plan: "free"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap:           Capacity{Cores: 8, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 0},
		CpusPerServer: 1.0,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "free-new"); err != ErrFreePoolBusy {
		t.Fatalf("err = %v, want ErrFreePoolBusy", err)
	}
	if eng.IsRunning("mc_free_new") {
		t.Fatal("free server started despite FreePoolCores=0")
	}
}

// TestFreeAdmitDoesNotConsumePaidBudget verifies a successful free admission
// leaves the paid budget fully intact: after free-new wakes (into the free
// pool), a paid server that itself needs the entire REDUCED paid ceiling
// (Cores-Headroom-FreePoolCores = 2-0-1 = 1, I4's subtractive ceiling) must
// still admit — proof free usage was never ADDITIONALLY counted against the
// (already-reduced) paid sum.
func TestFreeAdmitDoesNotConsumePaidBudget(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "free-new", Container: "mc_free_new", Addr: "127.0.0.1:25700", State: StateHibernated, RamMB: 2048, Plan: "free"})
	st.addRec(ServerRecord{ID: "paid-new", Container: "mc_paid_new", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 2048, Plan: "metered"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap:           Capacity{Cores: 2, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1},
		CpusPerServer: 1.0, // no tiers → 1.0 cpu/server; paid ceiling (2-0-1=1) fits exactly 1 server
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "free-new"); err != nil {
		t.Fatalf("free-new should admit (free pool has room): %v", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "paid-new"); err != nil {
		t.Fatalf("paid-new should admit at the boundary (free admission must not consume paid budget): %v", err)
	}
}

// TestPaidRefusedAtOldBoundaryWhenFreePoolCarvesItOut is the I4 regression
// test: before the subtractive fix, Cores=1/Headroom=0/FreePoolCores=1 let a
// paid server admit at the full 1.0-core paid ceiling (FreePoolCores rode on
// top, uncounted) — 2.0 cores of combined guaranteed load possible on a
// 1-core node. After I4 the paid ceiling is Cores-Headroom-FreePoolCores = 0,
// so the exact same paid server, at the exact same old boundary, must now be
// refused.
func TestPaidRefusedAtOldBoundaryWhenFreePoolCarvesItOut(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "paid-new", Container: "mc_paid_new", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 2048, Plan: "metered"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap:           Capacity{Cores: 1, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1},
		CpusPerServer: 1.0,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "paid-new"); err != ErrNodeAtCapacity {
		t.Fatalf("paid-new err = %v, want ErrNodeAtCapacity (paid ceiling is now Cores-Headroom-FreePoolCores = 0)", err)
	}
	if eng.IsRunning("mc_paid_new") {
		t.Fatal("paid server started despite the free pool having carved out the entire paid ceiling")
	}
}

// TestCombinedFreeAndPaidNeverExceedsCoresMinusHeadroom proves the I4 design
// intent directly: with a free server fully occupying the free pool and a
// paid server admitted up to the (reduced) paid ceiling, the combined
// guaranteed load equals exactly Cores-HeadroomCores — never more — and one
// more paid server is refused.
func TestCombinedFreeAndPaidNeverExceedsCoresMinusHeadroom(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "free-run", Container: "mc_free_run", Addr: "127.0.0.1:25700", State: StateRunning, RamMB: 2048, Plan: "free"})
	st.addRec(ServerRecord{ID: "paid-1", Container: "mc_paid_1", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 2048, Plan: "metered"})
	st.addRec(ServerRecord{ID: "paid-2", Container: "mc_paid_2", Addr: "127.0.0.1:25702", State: StateHibernated, RamMB: 2048, Plan: "metered"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		// Cores=2, Headroom=0, FreePoolCores=1: free-run fills the whole free
		// pool (1.0 cpu); the paid ceiling is 2-0-1=1, room for exactly one
		// paid server — combined max = 2 = Cores-Headroom, never more.
		Cap:           Capacity{Cores: 2, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1},
		CpusPerServer: 1.0,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "paid-1"); err != nil {
		t.Fatalf("paid-1 should admit up to the reduced ceiling: %v", err)
	}
	if _, err := c.EnsureRunning(context.Background(), "paid-2"); err != ErrNodeAtCapacity {
		t.Fatalf("paid-2 err = %v, want ErrNodeAtCapacity (combined free+paid must not exceed Cores-Headroom)", err)
	}
	if eng.IsRunning("mc_paid_2") {
		t.Fatal("paid-2 started despite combined load already at Cores-Headroom")
	}
}

// TestEnsureRunningReportsAndClearsStartup verifies that during EnsureRunning:
//   - ReportStartup is called each probe tick with the container's logs and modded flag.
//   - ClearStartup is called once the server becomes ready.
//
// readyOnceProber returns false on the first call and true on the second, so
// ReportStartup must fire at least once before ready.
func TestEnsureRunningReportsAndClearsStartup(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{
		ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575",
		State: StateHibernated, Modded: false,
	})
	eng := NewFakeEngine()
	eng.SetLogs("mc_s1", "Preparing spawn area: 50%")

	var (
		mu       sync.Mutex
		reported []string
		cleared  bool
	)
	cfg := ControllerConfig{
		StartTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		ReportStartup: func(id, logs string, modded bool) {
			mu.Lock()
			defer mu.Unlock()
			reported = append(reported, logs)
		},
		ClearStartup: func(id string) {
			mu.Lock()
			defer mu.Unlock()
			cleared = true
		},
	}
	c := NewController(st, eng, &readyOnceProber{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reported) == 0 || reported[0] != "Preparing spawn area: 50%" {
		t.Fatalf("ReportStartup not called with expected logs: %v", reported)
	}
	if !cleared {
		t.Fatal("ClearStartup must run once ready")
	}
}

// A start that never becomes ready must still clear cached startup progress (the
// failStart path), so a stuck-then-hibernated server can't leak a stale phase.
func TestEnsureRunningClearsStartupOnFailedStart(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	cleared := false
	cfg := ControllerConfig{
		StartTimeout: 20 * time.Millisecond, PollInterval: 5 * time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		ClearStartup: func(id string) { cleared = true },
	}
	c := NewController(st, eng, neverReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err == nil {
		t.Fatal("expected not-ready error")
	}
	if !cleared {
		t.Fatal("ClearStartup must run on failed start")
	}
}

func TestHibernateCallsPreStopBeforeStop(t *testing.T) {
	st := newFakeStore()
	st.add("s1", "c1", "127.0.0.1:25600", 1024)
	st.SetState("s1", StateRunning)
	eng := NewFakeEngine()
	_ = eng.Start(context.Background(), "c1")

	var order []string
	preStopSawRunning := false
	c := NewController(st, eng, &readyOnceProber{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1,
		PreStop: func(_ context.Context, id string) error {
			order = append(order, "prestop:"+id)
			preStopSawRunning = eng.IsRunning("c1") // proves PreStop runs BEFORE eng.Stop
			return nil
		},
	})
	if err := c.Hibernate(context.Background(), "s1"); err != nil {
		t.Fatalf("Hibernate: %v", err)
	}
	if len(order) != 1 || order[0] != "prestop:s1" {
		t.Fatalf("PreStop not called once for s1: %v", order)
	}
	if !preStopSawRunning {
		t.Fatal("PreStop ran AFTER the container was stopped — must run before eng.Stop")
	}
	if eng.IsRunning("c1") {
		t.Fatal("container still running after Hibernate")
	}
}

func TestHibernatePreStopErrorDoesNotBlockStop(t *testing.T) {
	st := newFakeStore()
	st.add("s1", "c1", "127.0.0.1:25600", 1024)
	st.SetState("s1", StateRunning)
	eng := NewFakeEngine()
	_ = eng.Start(context.Background(), "c1")

	c := NewController(st, eng, &readyOnceProber{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: 5 * time.Millisecond, Cap: generousCap, CpusPerServer: 1,
		PreStop: func(_ context.Context, _ string) error { return errors.New("rcon down") },
	})
	if err := c.Hibernate(context.Background(), "s1"); err != nil {
		t.Fatalf("Hibernate must ignore PreStop error, got %v", err)
	}
	rec, _ := st.Get("s1")
	if rec.State != StateHibernated {
		t.Fatalf("state = %v, want hibernated", rec.State)
	}
	if eng.IsRunning("c1") {
		t.Fatal("container still running after Hibernate")
	}
}

// TestAdmitScopesCapacityToNode verifies that the controller's admission counts
// only servers on its own node (NodeID). A saturated remote node (eu-1) must not
// block a start on the local node (na-1) that still has capacity.
func TestAdmitScopesCapacityToNode(t *testing.T) {
	store := newFakeStore()
	store.addRec(ServerRecord{ID: "eu-busy", NodeID: "eu-1", State: StateRunning, RamMB: 100000})
	store.addRec(ServerRecord{ID: "na-new", NodeID: "na-1", State: StateHibernated, RamMB: 2048})
	c := NewController(store, NewFakeEngine(), alwaysReadyProbe{}, ControllerConfig{
		NodeID: "na-1", Cap: Capacity{Cores: 4, RAMMB: 8192}, CpusPerServer: 1,
		StartTimeout: time.Second, PollInterval: time.Millisecond,
	})
	if _, err := c.EnsureRunning(context.Background(), "na-new"); err != nil {
		t.Fatalf("EnsureRunning na-new: %v (eu-1 load must not block na-1)", err)
	}
}

// TestAdmissionSumsTieredCPUs verifies that capacity admission uses per-tier cpus
// (summed via cpuSummer) rather than count×CpusPerServer (the flat legacy path).
//
// Setup: node has 2 usable cores. Two 2GB servers are already running → each costs
// 0.5 CPUs (tier) → 1.0 core used. A new 2GB server costs another 0.5 → total 1.5,
// which fits within the 2-core budget. Admission must NOT return ErrNodeAtCapacity.
func TestAdmissionSumsTieredCPUs(t *testing.T) {
	tiers := CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 8192, CPUs: 1.0}}.Sorted()

	st := newFakeStore()
	// Two running 2GB servers already consuming 0.5+0.5 = 1.0 core.
	st.addRec(ServerRecord{ID: "run1", Container: "mc_run1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	st.addRec(ServerRecord{ID: "run2", Container: "mc_run2", Addr: "127.0.0.1:25601", State: StateRunning, RamMB: 2048})
	// Hibernated target: adding 0.5 more → 1.5 ≤ 2 (fits).
	st.addRec(ServerRecord{ID: "new2gb", Container: "mc_new2gb", Addr: "127.0.0.1:25602", State: StateHibernated, RamMB: 2048})

	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  time.Millisecond,
		Cap:           Capacity{Cores: 2, RAMMB: 1 << 20, HeadroomCores: 0},
		CpusPerServer: 1.0,
		CPUTiers:      tiers,
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "new2gb"); err != nil {
		t.Fatalf("tiered admission should admit 3rd 2GB server (1.5 cores ≤ 2): %v", err)
	}

	// Sanity: with flat 1.0 cpus/server the old formula would see (2+1)*1.0 = 3 > 2
	// and reject — confirm the tiered path is what made it pass.
	stFlat := newFakeStore()
	stFlat.addRec(ServerRecord{ID: "run1", Container: "mc_run1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	stFlat.addRec(ServerRecord{ID: "run2", Container: "mc_run2", Addr: "127.0.0.1:25601", State: StateRunning, RamMB: 2048})
	stFlat.addRec(ServerRecord{ID: "new2gb", Container: "mc_flat_new2gb", Addr: "127.0.0.1:25602", State: StateHibernated, RamMB: 2048})
	cfgFlat := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  time.Millisecond,
		Cap:           Capacity{Cores: 2, RAMMB: 1 << 20, HeadroomCores: 0},
		CpusPerServer: 1.0, // no CPUTiers → flat fallback
	}
	cFlat := NewController(stFlat, NewFakeEngine(), alwaysReadyProbe{}, cfgFlat)
	if _, err := cFlat.EnsureRunning(context.Background(), "new2gb"); err != ErrNodeAtCapacity {
		t.Fatalf("flat fallback should reject (3×1.0=3 > 2), got: %v", err)
	}
}

// newFakeEngineThatExits builds a crashOnStartEngine (Status always=Stopped,
// simulating a container that crashes during boot) with a canned log tail.
// Container name is hardcoded to "mc_s1" to match the test record.
func newFakeEngineThatExits(logTail string) *crashOnStartEngine {
	eng := &crashOnStartEngine{NewFakeEngine()}
	eng.SetLogs("mc_s1", logTail)
	return eng
}

// TestStartFailureCapturesAndLatches verifies the three-strike latch:
//   - RecordStartError is called on every crash (with the log tail)
//   - OnStartFailed fires exactly once, on the Nth consecutive failure (threshold=3)
//   - Failures 1 and 2 revert to HIBERNATED; failure 3 latches into START_FAILED
//
// newFakeEngineThatBecomesReady returns a normal fakeEngine (Start succeeds,
// Status reports running) so the readiness loop can drive the server to RUNNING.
// The probe used alongside this must return true (e.g. alwaysReadyProbe{}).
func newFakeEngineThatBecomesReady() *fakeEngine {
	return NewFakeEngine()
}

// readyProbe is an alias kept for test-readability; functionally identical to alwaysReadyProbe.
type readyProbe struct{}

func (readyProbe) Ready(_ context.Context, _ string, _ bool) bool { return true }

func TestLatchedServerRejectsAutoWake(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:1", State: StateStartFailed})
	c := NewController(st, newFakeEngineThatExits(""), neverReadyProbe{}, ControllerConfig{Cap: Capacity{Cores: 10, RAMMB: 100000}})
	_, err := c.EnsureRunning(context.Background(), "s1") // auto path
	if !errors.Is(err, ErrStartFailedLatched) {
		t.Fatalf("auto wake on start_failed = %v, want ErrStartFailedLatched", err)
	}
}

func TestManualStartClearsLatch(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:1", State: StateStartFailed})
	cleared := false
	c := NewController(st, newFakeEngineThatBecomesReady(), readyProbe{}, ControllerConfig{
		Cap: Capacity{Cores: 10, RAMMB: 100000},
		RecordStartError: func(_, msg string) {
			if msg == "" {
				cleared = true
			}
		},
	})
	if err := c.StartAsync(context.Background(), "s1"); err != nil { // manual path
		t.Fatalf("manual start on start_failed: %v", err)
	}
	// manual path resets the latch + clears start_error before the attempt.
	if !cleared {
		t.Fatalf("manual start did not clear start_error")
	}
}

func TestCooldownRejectsRapidAutoRetry(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:1", State: StateHibernated})
	c := NewController(st, newFakeEngineThatExits("boom"), neverReadyProbe{}, ControllerConfig{
		Cap: Capacity{Cores: 10, RAMMB: 100000}, StartFailLatchThreshold: 5, StartFailCooldown: time.Hour,
		StartTimeout: time.Second, PollInterval: 10 * time.Millisecond,
	})
	// One auto failure seeds the cooldown (count=1, last=now).
	_, _ = c.EnsureRunning(context.Background(), "s1")
	// Immediate second auto wake is within cooldown -> rejected.
	_, err := c.EnsureRunning(context.Background(), "s1")
	if !errors.Is(err, ErrStartCoolingDown) {
		t.Fatalf("rapid auto retry = %v, want ErrStartCoolingDown", err)
	}
}

// TestSuccessfulStartClearsStaleStartError proves that RecordStartError("") is
// called on every successful start, even when no in-memory failure counter is
// present (count==0). The control-plane's in-memory counter is reset on restart,
// so after a reboot the count is always 0 even if a prior session persisted a
// start_error. Without this fix the panel would keep showing the old error tail
// for a server that actually started fine.
func TestSuccessfulStartClearsStaleStartError(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{
		ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25575",
		State: StateHibernated, RamMB: 2048,
	})
	eng := NewFakeEngine()

	var mu sync.Mutex
	var clearCalls []string // records each msg passed to RecordStartError
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		RecordStartError: func(id, msg string) {
			mu.Lock()
			defer mu.Unlock()
			clearCalls = append(clearCalls, msg)
		},
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	// No prior in-memory failures: startFailInfo returns (0, zero-Time).
	// EnsureRunning is the auto path (manual=false).
	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("EnsureRunning failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	// After a successful start with no prior in-memory failures, RecordStartError
	// must still be called with "" to wipe any persisted start_error that survived
	// a control-plane restart (which reset the in-memory counter to 0).
	if len(clearCalls) == 0 {
		t.Fatal("RecordStartError was never called: stale start_error not cleared on success")
	}
	if clearCalls[len(clearCalls)-1] != "" {
		t.Fatalf(`RecordStartError last call = %q, want "" (clear)`, clearCalls[len(clearCalls)-1])
	}
}

func TestStartFailureCapturesAndLatches(t *testing.T) {
	eng := newFakeEngineThatExits("boom: requires fabric-api, which is missing!")

	var mu sync.Mutex
	var recorded []string
	var latched int

	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:1", State: StateHibernated})

	cfg := ControllerConfig{
		StartTimeout:            2 * time.Second,
		PollInterval:            10 * time.Millisecond,
		Cap:                     generousCap,
		StartFailLatchThreshold: 3,
		// Short cooldown so explicit sleeps below can advance past it. This test
		// targets latch-threshold behaviour, not the cooldown window — we just need
		// the cooldown gate out of the way between retries.
		StartFailCooldown: time.Millisecond,
		RecordStartError: func(_, msg string) {
			mu.Lock()
			defer mu.Unlock()
			recorded = append(recorded, msg)
		},
		OnStartFailed: func(_ string) {
			mu.Lock()
			defer mu.Unlock()
			latched++
		},
	}
	c := NewController(st, eng, neverReadyProbe{}, cfg)

	// First two failures: server reverts to HIBERNATED (not latched), error recorded.
	// Sleep > cooldown between each retry so the cooldown gate does not block them.
	for i := 0; i < 2; i++ {
		_, _ = c.EnsureRunning(context.Background(), "s1")
		if got := st.State("s1"); got != StateHibernated {
			t.Fatalf("after fail %d state = %v, want HIBERNATED", i+1, got)
		}
		time.Sleep(2 * time.Millisecond) // clear the 1ms cooldown before next retry
	}
	mu.Lock()
	latchedSoFar := latched
	mu.Unlock()
	if latchedSoFar != 0 {
		t.Fatalf("latched too early: %d", latchedSoFar)
	}

	// Third failure: latches into START_FAILED + OnStartFailed fires once.
	_, _ = c.EnsureRunning(context.Background(), "s1")
	if got := st.State("s1"); got != StateStartFailed {
		t.Fatalf("after 3rd fail state = %v, want START_FAILED", got)
	}

	mu.Lock()
	latchedFinal := latched
	recordedFinal := make([]string, len(recorded))
	copy(recordedFinal, recorded)
	mu.Unlock()

	if latchedFinal != 1 {
		t.Fatalf("OnStartFailed fired %d times, want 1", latchedFinal)
	}
	if len(recordedFinal) != 3 || recordedFinal[0] == "" {
		t.Fatalf("RecordStartError calls = %#v", recordedFinal)
	}
	if !strings.Contains(recordedFinal[0], "boom") {
		t.Fatalf("recorded tail missing log: %q", recordedFinal[0])
	}
}

// TestCapacitySnapshotCarriesContention pins the contention reading onto the
// snapshot exactly as ControllerConfig.Contention reported it (spec
// 2026-09-09 §3.1.3). Three things must survive unchanged:
//   - a MaxThrottlePct of -1 ("CPU measured on this node, but no container
//     reported a throttle figure" — serverstats.Collector.Contention) is a
//     real reading and must NOT be clamped to 0, which would read as
//     "measured 0% throttle";
//   - ok=false means NO READING, not "idle": the snapshot then carries zeros
//     and, decisively, a zero ContentionAt — the field every consumer keys on;
//   - a nil hook (edge-only processes, tests) behaves like ok=false.
func TestCapacitySnapshotCarriesContention(t *testing.T) {
	at := time.Unix(1700000000, 0)
	newCtl := func(hook func() (float64, float64, time.Time, bool)) *controller {
		return NewController(newFakeStore(), NewFakeEngine(), alwaysReadyProbe{}, ControllerConfig{
			NodeID:        "n1",
			Cap:           Capacity{Cores: 8, RAMMB: 59488, HeadroomCores: 1.5},
			CpusPerServer: 1,
			Contention:    hook,
		})
	}

	c := newCtl(func() (float64, float64, time.Time, bool) { return 3.25, 7.5, at, true })
	snap := c.CapacitySnapshot()
	if snap.BusyCores != 3.25 || snap.MaxThrottlePct != 7.5 || !snap.ContentionAt.Equal(at) {
		t.Fatalf("snapshot contention = %+v", snap)
	}

	cNeg := newCtl(func() (float64, float64, time.Time, bool) { return 1.5, -1, at, true })
	if s := cNeg.CapacitySnapshot(); s.MaxThrottlePct != -1 || s.BusyCores != 1.5 || !s.ContentionAt.Equal(at) {
		t.Fatalf("-1 throttle must travel unclamped: %+v", s)
	}

	cNo := newCtl(func() (float64, float64, time.Time, bool) { return 9, 9, at, false })
	if s := cNo.CapacitySnapshot(); s.BusyCores != 0 || s.MaxThrottlePct != 0 || !s.ContentionAt.IsZero() {
		t.Fatalf("ok=false must leave contention zero (no reading, not idle): %+v", s)
	}

	c2 := newCtl(nil)
	if s := c2.CapacitySnapshot(); s.BusyCores != 0 || s.MaxThrottlePct != 0 || !s.ContentionAt.IsZero() {
		t.Fatalf("nil hook must leave contention zero: %+v", s)
	}
}

// TestCapacitySnapshotReportsCurseForgeCapability proves the node reports its
// OWN CurseForge capability (ADR-0079): a control plane choosing a move target
// must not guess from an operator-typed column whether the target can provision
// a CurseForge spec — provision.BuildEnv refuses one without CF_API_KEY
// (internal/provision/env.go:178), and in the move pipeline Provision runs
// AFTER the node flip, so a wrong guess strands the server without a container.
func TestCapacitySnapshotReportsCurseForgeCapability(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{"key configured", true},
		{"no key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewController(newFakeStore(), NewFakeEngine(), alwaysReadyProbe{}, ControllerConfig{
				StartTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond,
				Cap: generousCap, CpusPerServer: 1, CurseForgeEnabled: tc.enabled,
			})
			if got := c.CapacitySnapshot().CurseForgeEnabled; got != tc.enabled {
				t.Fatalf("CurseForgeEnabled = %v, want %v", got, tc.enabled)
			}
		})
	}
}

// TestErrServerMovingTextsCoverARename is M5 (Task 17, ADR-0083): a rename
// latches an id on the SAME shared Inflight a move does (main.go's
// moveInflight, handed to both SetMoveWatcher and SetRenameLatch), so a
// wake/write refusal driven by these constants fires for a rename exactly as
// it does for a move. Before this fix both texts named only "moving to
// another node", which is a false statement about what is actually
// happening to a server stuck mid-rename.
func TestErrServerMovingTextsCoverARename(t *testing.T) {
	for _, msg := range []string{ErrServerMovingText, ErrServerMovingBusyText} {
		if strings.Contains(msg, "to another node") {
			t.Errorf("%q still names only a move, not a rename", msg)
		}
		if !strings.Contains(msg, "being moved or renamed") {
			t.Errorf("%q does not cover a rename", msg)
		}
	}
	// The "no duration" rule (ADR-0083 task 5 review finding 4) still holds:
	// nothing in this codebase measures move OR rename transfer progress.
	for _, msg := range []string{ErrServerMovingText, ErrServerMovingBusyText} {
		for _, eta := range []string{"minute", "second", "hour", "ETA"} {
			if strings.Contains(strings.ToLower(msg), strings.ToLower(eta)) {
				t.Errorf("%q names a duration (%q) — neither a move nor a rename has one", msg, eta)
			}
		}
	}
}
