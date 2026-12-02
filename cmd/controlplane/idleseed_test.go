package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"mchost/internal/idle"
	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
)

type fakeHib struct {
	mu    sync.Mutex
	slept map[string]bool
}

func newFakeHib() *fakeHib { return &fakeHib{slept: map[string]bool{}} }

func (f *fakeHib) Hibernate(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slept[id] = true
	return nil
}

func (f *fakeHib) has(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.slept[id]
}

// waitFor polls cond until it returns true or the deadline passes.
func waitFor(t *testing.T, d time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

// A RUNNING metered server seeded after the monitor is already live (the
// panel-start case) must idle-hibernate once the global timeout elapses.
// Regression: the agent never re-seeded post-startup, so panel-started
// servers on agent nodes ran (and billed) forever.
func TestSeedIdleMonitorHibernatesRunningServer(t *testing.T) {
	hib := newFakeHib()
	mon := idle.New(hib, 100*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mon.Run(ctx, 20*time.Millisecond)

	seedIdleMonitor(mon, []lifecycle.ServerRecord{
		{ID: "panelstart", State: lifecycle.StateRunning, Plan: "metered"},
		{ID: "asleep", State: lifecycle.StateHibernated, Plan: "metered"},
	}, "")

	if !waitFor(t, 5*time.Second, func() bool { return hib.has("panelstart") }) {
		t.Fatal("running metered server was never idle-hibernated after seeding")
	}
	if hib.has("asleep") {
		t.Error("hibernated server must not be seeded/hibernated again")
	}
}

// Flat-plan (24/7) servers are exempt from idle hibernation.
func TestSeedIdleMonitorFlatExempt(t *testing.T) {
	hib := newFakeHib()
	mon := idle.New(hib, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mon.Run(ctx, 20*time.Millisecond)

	seedIdleMonitor(mon, []lifecycle.ServerRecord{
		{ID: "flat24", State: lifecycle.StateRunning, Plan: "flat"},
		{ID: "canary", State: lifecycle.StateRunning, Plan: "metered"},
	}, "")

	// canary confirms the monitor is ticking past the timeout...
	if !waitFor(t, 5*time.Second, func() bool { return hib.has("canary") }) {
		t.Fatal("canary metered server never hibernated; monitor not ticking")
	}
	// ...so flat still awake is a real exemption, not a slow clock.
	if hib.has("flat24") {
		t.Error("flat-plan server must never idle-hibernate")
	}
}

// nodeID filter: the control node must not seed servers owned by other nodes
// (their agent owns their lifecycle).
func TestSeedIdleMonitorSkipsRemoteNodeServers(t *testing.T) {
	hib := newFakeHib()
	mon := idle.New(hib, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mon.Run(ctx, 20*time.Millisecond)

	seedIdleMonitor(mon, []lifecycle.ServerRecord{
		{ID: "local", State: lifecycle.StateRunning, Plan: "metered", NodeID: "na-1"},
		{ID: "remote", State: lifecycle.StateRunning, Plan: "metered", NodeID: "eu-1"},
	}, "na-1")

	if !waitFor(t, 5*time.Second, func() bool { return hib.has("local") }) {
		t.Fatal("local running server never hibernated")
	}
	if hib.has("remote") {
		t.Error("remote-node server must not be seeded on this node")
	}
}

// Per-server idle timeout must reach the monitor: a server with a long
// override outlives the global timeout window.
func TestSeedIdleMonitorPropagatesPerServerTimeout(t *testing.T) {
	hib := newFakeHib()
	mon := idle.New(hib, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mon.Run(ctx, 20*time.Millisecond)

	seedIdleMonitor(mon, []lifecycle.ServerRecord{
		{ID: "longidle", State: lifecycle.StateRunning, Plan: "metered", IdleTimeoutMinutes: 60},
		{ID: "canary", State: lifecycle.StateRunning, Plan: "metered"},
	}, "")

	if !waitFor(t, 5*time.Second, func() bool { return hib.has("canary") }) {
		t.Fatal("canary (global timeout) never hibernated; monitor not ticking")
	}
	if hib.has("longidle") {
		t.Error("per-server 60m timeout ignored: server hibernated on the global timeout")
	}
}

// A server hibernated outside the idle monitor (bake warm-up, manual stop,
// billing enforcement) must not keep accruing idle time in a stale entry:
// the reseed forgets entries of hibernated servers, so (a) no phantom
// Hibernate fires while the server sleeps and (b) a later start gets the full
// timeout again instead of a shortened/instant hibernate. Made visible by the
// 2026-07-12 EU bake churn: bake-created entries kept ticking after
// "hibernated warm".
func TestSeedIdleMonitorForgetsExternallyHibernated(t *testing.T) {
	hib := newFakeHib()
	mon := idle.New(hib, 400*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mon.Run(ctx, 20*time.Millisecond)

	running := []lifecycle.ServerRecord{{ID: "s", State: lifecycle.StateRunning, Plan: "metered"}}
	hibernated := []lifecycle.ServerRecord{{ID: "s", State: lifecycle.StateHibernated, Plan: "metered"}}

	// Accrue over half the timeout, then the server is hibernated externally.
	seedIdleMonitor(mon, running, "")
	time.Sleep(250 * time.Millisecond)
	seedIdleMonitor(mon, hibernated, "")

	// Long past the timeout: a stale entry would phantom-hibernate here.
	time.Sleep(500 * time.Millisecond)
	if hib.has("s") {
		t.Fatal("stale entry of an externally-hibernated server fired Hibernate")
	}

	// Server starts again: the fresh entry must get the FULL timeout.
	seedIdleMonitor(mon, running, "")
	time.Sleep(200 * time.Millisecond) // half the timeout — must still be awake
	if hib.has("s") {
		t.Fatal("restarted server hibernated early: stale idleFor survived the restart")
	}
	if !waitFor(t, 5*time.Second, func() bool { return hib.has("s") }) {
		t.Fatal("restarted server never hibernated after its full timeout")
	}
}

// The idle monitor asks "is anyone playing?" and hibernates when the answer is a
// known zero. Before ADR-0048 the wiring returned (Players, freshSample), so a
// tickless core (Vanilla/Fabric) — whose count used to be discarded and left at
// zero while Docker stats kept the sample fresh — answered "known: nobody", and
// the monitor hibernated a server with real players on it. The signal must report
// "unknown" whenever `list` did not actually answer, so the monitor falls back to
// its connection count instead.
func TestPlayerSourceForOnlyTrustsALiveList(t *testing.T) {
	samples := map[string]struct {
		s  serverstats.Sample
		ok bool
	}{
		"paper":   {serverstats.Sample{Players: 3, PlayersLive: true, TickLive: true}, true},
		"vanilla": {serverstats.Sample{Players: 5, PlayersLive: true, TickLive: false}, true},
		"empty":   {serverstats.Sample{Players: 0, PlayersLive: true, TickLive: true}, true},
		"rcondwn": {serverstats.Sample{Players: 0, PlayersLive: false, TickLive: false}, true},
		"nodata":  {serverstats.Sample{}, false},
	}
	src := playerSourceFor(func(id string) (serverstats.Sample, bool) {
		v, hit := samples[id]
		if !hit {
			return serverstats.Sample{}, false
		}
		return v.s, v.ok
	})

	for _, tc := range []struct {
		id        string
		wantN     int
		wantKnown bool
		why       string
	}{
		{"paper", 3, true, "Paper answers list and tps"},
		{"vanilla", 5, true, "a tickless core still answers list — the count is real"},
		{"empty", 0, true, "a genuinely empty server is a known zero, and must hibernate"},
		{"rcondwn", 0, false, "dead RCON is unknown, not empty — fall back to conns"},
		{"nodata", 0, false, "no fresh sample is unknown"},
	} {
		n, known := src(tc.id)
		if n != tc.wantN || known != tc.wantKnown {
			t.Errorf("%s: got (%d, %v), want (%d, %v) — %s", tc.id, n, known, tc.wantN, tc.wantKnown, tc.why)
		}
	}
}
