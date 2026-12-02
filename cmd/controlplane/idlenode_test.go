package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mchost/internal/cluster"
	"mchost/internal/edgesvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/idle"
	"mchost/internal/lifecycle"
	"mchost/internal/registry"
	"mchost/internal/store"
)

// idleNodeStore is the registry store behind these tests: "local" on this
// node (na-1) and "remote" on eu-1, plus every state write the cache makes
// through to the store.
type idleNodeStore struct {
	registry.ServerStore
	mu     sync.Mutex
	rows   map[string]store.Server
	writes map[string][]string // id -> states written, in order
}

func newIdleNodeCache(t *testing.T, state string) (*registry.Cache, *idleNodeStore) {
	t.Helper()
	st := &idleNodeStore{rows: map[string]store.Server{
		"local":  {ID: "local", NodeID: "na-1", Container: "mc_local", Hostname: "local.example.gg", AccountID: "acc-l", State: state, Plan: "metered"},
		"remote": {ID: "remote", NodeID: "eu-1", Container: "mc_remote", Hostname: "remote.example.gg", AccountID: "acc-r", State: state, Plan: "metered"},
	}, writes: map[string][]string{}}
	cache, err := registry.New(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	return cache, st
}

func (s *idleNodeStore) ListServers(context.Context) ([]store.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.Server, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, r)
	}
	return out, nil
}

func (s *idleNodeStore) GetServer(_ context.Context, id string) (store.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok {
		return store.Server{}, errors.New("no rows")
	}
	return r, nil
}

func (s *idleNodeStore) SetServerState(_ context.Context, id, st string) (store.Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	r.State = st
	s.rows[id] = r
	s.writes[id] = append(s.writes[id], st)
	return r, nil
}

func (s *idleNodeStore) stateWrites(id string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes[id]...)
}

// Only the node that runs a server idles it (wake-edge F1, final review
// 2026-09-23). The control node's monitor stops through the control node's
// own lifecycle controller, which cannot stop a container on an agent node:
// for another node's server it flips the shared state to stopping, fails the
// docker stop, flips it back to running, and retries every 10 s — and the
// owning agent's reconciler, landing in a "stopping" window, stops the live
// server with players on it.

// An entry for another node's server that got into this node's monitor — a
// join for its hostname reaching this node's edge (stale DNS after a move, a
// client aimed at this node's IP), or a session count for it — is dropped by
// the next reseed, long before its countdown can run out. Before, seeding
// skipped other nodes' servers in both directions, so nothing ever removed it.
func TestSeedIdleMonitorForgetsOtherNodesEntries(t *testing.T) {
	hib := newFakeHib()
	mon := idle.New(hib, 100*time.Millisecond)
	mon.Wake("remote") // what the edge's cold-join path did for it

	seedIdleMonitor(mon, []lifecycle.ServerRecord{
		{ID: "local", State: lifecycle.StateRunning, Plan: "metered", NodeID: "na-1"},
		{ID: "remote", State: lifecycle.StateRunning, Plan: "metered", NodeID: "eu-1"},
	}, "na-1")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mon.Run(ctx, 20*time.Millisecond)

	if !waitFor(t, 5*time.Second, func() bool { return hib.has("local") }) {
		t.Fatal("the local server never idled out: the monitor is not ticking")
	}
	// Both countdowns started together; give a leftover entry three more
	// ticks to fire before calling it gone.
	time.Sleep(60 * time.Millisecond)
	if hib.has("remote") {
		t.Fatal("this node idle-stopped eu-1's server: the reseed left its entry in place")
	}
}

// A join for another node's sleeping server that reaches this node's edge
// takes EdgeService.EnsureRunning's cold path. The router refuses the start
// (ErrRemoteEnsureUnsupported), but the Wake before it used to give the server
// an idle entry here, whose countdown then "hibernated" it through this node's
// controller about nine minutes later. The same join for this node's own
// server still gets its wake grace.
func TestEdgeColdJoinForAnotherNodesServerLeavesNoIdleEntry(t *testing.T) {
	ctx := context.Background()
	cache, _ := newIdleNodeCache(t, "hibernated")
	hib := newFakeHib()
	mon := idle.New(hib, 100*time.Millisecond)
	edge := edgesvc.NewServer(
		edgeResolverFuncs{
			resolveID: func(id string) (edgesvc.Resolved, bool) {
				b, ok := cache.ResolveByID(id)
				return edgesvc.Resolved{ID: b.ID, Running: b.State == lifecycle.StateRunning}, ok
			},
		},
		edgeWakerFuncs{
			ensure: func(_ context.Context, id string) (string, error) {
				if b, _ := cache.ResolveByID(id); b.NodeID != "na-1" {
					return "", cluster.ErrRemoteEnsureUnsupported // what control's router answers
				}
				return "127.0.0.1:25565", nil
			},
			wake: localIdleWake(cache.ResolveByID, "na-1", mon.Wake),
		},
		mon,
	)

	if _, err := edge.EnsureRunning(ctx, &clusterv1.EnsureRequest{ServerId: "remote"}); err == nil {
		t.Fatal("the join for eu-1's server was not refused on na-1")
	}
	if _, err := edge.EnsureRunning(ctx, &clusterv1.EnsureRequest{ServerId: "local"}); err != nil {
		t.Fatalf("the join for na-1's own server: %v", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go mon.Run(runCtx, 20*time.Millisecond)
	if !waitFor(t, 5*time.Second, func() bool { return hib.has("local") }) {
		t.Fatal("the local server woken by the join never idled out: its entry is missing or the monitor is not ticking")
	}
	time.Sleep(60 * time.Millisecond) // three more ticks for a leftover entry
	if hib.has("remote") {
		t.Fatal("na-1 idle-stopped eu-1's server: the refused join left it an idle entry here")
	}
}

// idleEvents records the forensic events the idle path writes.
type idleEvents struct {
	mu     sync.Mutex
	events []store.ServerEvent
}

func (l *idleEvents) RecordServerEvent(_ context.Context, e store.ServerEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
	return nil
}

func (l *idleEvents) kinds(id string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, e := range l.events {
		if e.ServerID == id {
			out = append(out, e.Kind)
		}
	}
	return out
}

// However an entry for another node's server gets into this node's monitor,
// its countdown must never reach this node's controller: that controller
// writes "stopping" into the shared state (which reaches the owning agent),
// fails the docker stop because the container is on another box, writes
// "running" back, and the monitor retries on every tick, recording a false
// idle.stop each time. Driven through the production constructor with a real
// lifecycle controller over the registry cache.
func TestIdleMonitorNeverStopsAnotherNodesServer(t *testing.T) {
	cache, st := newIdleNodeCache(t, "running")
	eng := lifecycle.NewFakeEngine()
	eng.SetStopErr("mc_remote", errors.New("Error response from daemon: No such container: mc_remote"))
	ctl := lifecycle.NewController(cache, eng, nil, lifecycle.ControllerConfig{})
	events := &idleEvents{}
	mon := newIdleMonitor(ctl, events, cache, "na-1", 100*time.Millisecond)
	// Entries for both, however they got there (a stray join's Wake, the
	// edge's session counts).
	mon.Wake("remote")
	mon.Wake("local")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mon.Run(ctx, 20*time.Millisecond)

	if !waitFor(t, 5*time.Second, func() bool {
		w := st.stateWrites("local")
		return len(w) == 2 && w[1] == "hibernated"
	}) {
		t.Fatalf("the local server's idle stop: state writes %v, want [stopping hibernated]", st.stateWrites("local"))
	}
	if !waitFor(t, 5*time.Second, func() bool { return len(events.kinds("local")) == 1 }) {
		t.Fatalf("the local server's idle stop recorded %v, want one idle.stop", events.kinds("local"))
	}
	time.Sleep(100 * time.Millisecond) // five more ticks for the remote entry's retries
	if w := st.stateWrites("remote"); len(w) != 0 {
		t.Fatalf("na-1's idle monitor wrote eu-1's server state %v through na-1's controller; want no write at all", w)
	}
	if rec, _ := cache.Get("remote"); rec.State != lifecycle.StateRunning {
		t.Fatalf("eu-1's server is %v in the cache, want running untouched", rec.State)
	}
	if k := events.kinds("remote"); len(k) != 0 {
		t.Fatalf("na-1 recorded %v for eu-1's server; it never stopped it", k)
	}
}

// The refusal drops the entry, so the monitor holds nothing for a server this
// node cannot stop; an id the cache does not know at all (a deleted or
// renamed server) is dropped the same way instead of failing "unknown server"
// on every tick. A server of this node still goes to the controller.
func TestHibernateRecorderDropsWhatThisNodeCannotStop(t *testing.T) {
	cache, _ := newIdleNodeCache(t, "running")
	inner := newFakeHib()
	var forgot []string
	rec := &hibernateRecorder{inner: inner, events: &idleEvents{}, cache: cache, nodeID: "na-1",
		forget: func(id string) { forgot = append(forgot, id) }}

	for _, id := range []string{"remote", "ghost"} {
		if err := rec.Hibernate(context.Background(), id); err != nil {
			t.Fatalf("Hibernate(%s) = %v, want nil: an error makes the monitor retry", id, err)
		}
		if inner.has(id) {
			t.Fatalf("Hibernate(%s) reached this node's controller", id)
		}
	}
	if len(forgot) != 2 || forgot[0] != "remote" || forgot[1] != "ghost" {
		t.Fatalf("forgotten = %v, want [remote ghost]", forgot)
	}
	if err := rec.Hibernate(context.Background(), "local"); err != nil || !inner.has("local") {
		t.Fatalf("Hibernate(local) = %v, reached the controller = %v; want this node's own server stopped", err, inner.has("local"))
	}
	if len(forgot) != 2 {
		t.Fatalf("forgotten = %v after a local stop, want it untouched", forgot)
	}
}
