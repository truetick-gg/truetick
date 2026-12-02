package lifecycle

import (
	"context"
	"sync"
	"testing"
	"time"
)

// instStore is a minimal in-memory ServerStore for these tests.
type instStore struct {
	mu   sync.Mutex
	recs map[string]ServerRecord
}

func newInstStore(recs ...ServerRecord) *instStore {
	m := map[string]ServerRecord{}
	for _, r := range recs {
		m[r.ID] = r
	}
	return &instStore{recs: m}
}
func (s *instStore) Get(id string) (ServerRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[id]
	return r, ok
}
func (s *instStore) SetState(id string, st State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recs[id]
	r.State = st
	s.recs[id] = r
}
func (s *instStore) RunningAllocation() (int, int) {
	return s.RunningAllocationForNode("")
}

// RunningAllocationForNode sums active servers on nodeID.
// nodeID == "" means all nodes (same as RunningAllocation).
func (s *instStore) RunningAllocationForNode(nodeID string) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	count, ram := 0, 0
	for _, r := range s.recs {
		if nodeID != "" && r.NodeID != nodeID {
			continue
		}
		if r.State != StateHibernated && r.State != StateInstallFailed {
			count++
			ram += r.RamMB
		}
	}
	return count, ram
}

type alwaysReady struct{}

func (alwaysReady) Ready(context.Context, string, bool) bool { return true }

func instCfg() ControllerConfig {
	return ControllerConfig{
		StartTimeout: time.Second, StartTimeoutModded: 2 * time.Second, PollInterval: time.Millisecond,
		Cap: Capacity{Cores: 8, RAMMB: 32768, HeadroomCores: 1}, CpusPerServer: 1,
	}
}

func TestReconcileOrphanedInstallParksAsFailed(t *testing.T) {
	st := newInstStore(ServerRecord{ID: "s1", Container: "mc_s1", State: StateInstalling, RamMB: 4096})
	eng := NewFakeEngine()
	cfg := instCfg()
	cfg.InstallActive = func(string) bool { return false }
	c := NewController(st, eng, alwaysReady{}, cfg)
	c.ReconcileAll(context.Background(), []ServerRecord{{ID: "s1"}}, nil)
	if r, _ := st.Get("s1"); r.State != StateInstallFailed {
		t.Fatalf("state = %v, want install_failed", r.State)
	}
}

func TestReconcileLeavesLiveInstallAlone(t *testing.T) {
	st := newInstStore(ServerRecord{ID: "s1", Container: "mc_s1", State: StateInstalling, RamMB: 4096})
	eng := NewFakeEngine()
	cfg := instCfg()
	cfg.InstallActive = func(id string) bool { return id == "s1" }
	c := NewController(st, eng, alwaysReady{}, cfg)
	c.ReconcileAll(context.Background(), []ServerRecord{{ID: "s1"}}, nil)
	if r, _ := st.Get("s1"); r.State != StateInstalling {
		t.Fatalf("state = %v, want installing (untouched)", r.State)
	}
}

func TestEnsureRunningRefusesInstallStates(t *testing.T) {
	st := newInstStore(ServerRecord{ID: "s1", Container: "mc_s1", State: StateInstalling, RamMB: 4096})
	c := NewController(st, NewFakeEngine(), alwaysReady{}, instCfg())
	if _, err := c.EnsureRunning(context.Background(), "s1"); err == nil {
		t.Fatal("EnsureRunning from installing must fail")
	}
}

func TestPreStartHookRunsAndAborts(t *testing.T) {
	st := newInstStore(ServerRecord{ID: "s1", Container: "mc_s1", State: StateHibernated, RamMB: 4096})
	eng := NewFakeEngine()
	cfg := instCfg()
	called := false
	cfg.PreStart = func(ctx context.Context, id string) error { called = true; return context.Canceled }
	c := NewController(st, eng, alwaysReady{}, cfg)
	if _, err := c.EnsureRunning(context.Background(), "s1"); err == nil {
		t.Fatal("PreStart error must abort the wake")
	}
	if !called {
		t.Fatal("PreStart was not called")
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state = %v, want hibernated after aborted wake", r.State)
	}
	if eng.Starts("mc_s1") != 0 {
		t.Fatal("container must not start when PreStart fails")
	}
}

func TestModdedStartTimeout(t *testing.T) {
	st := newInstStore(ServerRecord{ID: "s1", Container: "mc_s1", State: StateHibernated, RamMB: 4096, Modded: true})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:       50 * time.Millisecond,
		StartTimeoutModded: 150 * time.Millisecond,
		PollInterval:       5 * time.Millisecond,
		Cap:                Capacity{Cores: 8, RAMMB: 32768, HeadroomCores: 1},
		CpusPerServer:      1,
	}
	// neverReady prober
	prober := &neverReadyProber{}
	c := NewController(st, eng, prober, cfg)
	start := time.Now()
	_, err := c.EnsureRunning(context.Background(), "s1")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("modded timeout: elapsed %v < 150ms, expected to wait at least modded timeout", elapsed)
	}

	// Non-modded server should time out faster (at base timeout ~50ms)
	st2 := newInstStore(ServerRecord{ID: "s2", Container: "mc_s2", State: StateHibernated, RamMB: 4096, Modded: false})
	c2 := NewController(st2, NewFakeEngine(), prober, cfg)
	start2 := time.Now()
	_, err2 := c2.EnsureRunning(context.Background(), "s2")
	elapsed2 := time.Since(start2)
	if err2 == nil {
		t.Fatal("expected timeout error for non-modded")
	}
	if elapsed2 >= 150*time.Millisecond {
		t.Fatalf("non-modded timeout: elapsed %v >= 150ms, should have timed out at base timeout", elapsed2)
	}
}

// TestReconcileLeavesFailedAloneEvenWhenActive: InstallActive=true but the
// server already reached install_failed — reconcile must not resurrect it.
func TestReconcileLeavesFailedAloneEvenWhenActive(t *testing.T) {
	st := newInstStore(ServerRecord{ID: "s1", Container: "mc_s1", State: StateInstallFailed, RamMB: 4096})
	eng := NewFakeEngine()
	cfg := instCfg()
	cfg.InstallActive = func(id string) bool { return id == "s1" }
	c := NewController(st, eng, alwaysReady{}, cfg)
	c.ReconcileAll(context.Background(), []ServerRecord{{ID: "s1"}}, nil)
	if r, _ := st.Get("s1"); r.State != StateInstallFailed {
		t.Fatalf("state = %v, want install_failed (must not be resurrected)", r.State)
	}
}

type neverReadyProber struct{}

func (neverReadyProber) Ready(context.Context, string, bool) bool { return false }
