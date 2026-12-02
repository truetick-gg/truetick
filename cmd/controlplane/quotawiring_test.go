package main

import (
	"context"
	"testing"
	"time"

	"mchost/internal/cluster"
	"mchost/internal/registry"
	"mchost/internal/store"
)

// quotaNode is a cluster.NodeClient that answers the two calls the quota
// sweep routes to a node, DirSizeMB and HibernateID, and reports every stop
// on a channel (the sweep runs on its own goroutine). Any other NodeClient
// method panics on the nil embedded interface: the sweep has no business
// calling them.
type quotaNode struct {
	cluster.NodeClient
	sizeMB int64
	stops  chan string
}

func newQuotaNode(sizeMB int64) *quotaNode {
	return &quotaNode{sizeMB: sizeMB, stops: make(chan string, 8)}
}

func (n *quotaNode) DirSizeMB(context.Context, string) (int64, bool, error) {
	return n.sizeMB, true, nil
}

func (n *quotaNode) HibernateID(_ context.Context, id string) error {
	n.stops <- id
	return nil
}

// quotaWiringStore is the registry store behind the cache: the server rows
// plus the two write-throughs the sweep performs.
type quotaWiringStore struct {
	registry.ServerStore
	rows map[string]store.Server
}

func (s *quotaWiringStore) ListServers(context.Context) ([]store.Server, error) {
	out := make([]store.Server, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, r)
	}
	return out, nil
}

func (s *quotaWiringStore) SetQuotaExceeded(_ context.Context, id string, exceeded bool) error {
	r := s.rows[id]
	r.QuotaExceeded = exceeded
	s.rows[id] = r
	return nil
}

func (s *quotaWiringStore) SetServerDiskUsage(context.Context, string, int64) error { return nil }

// TestQuotaWorkerStopsThroughTheOwningNode pins the production binding of the
// quota sweep's stop. Before, it was the control node's own lifecycle
// controller while the measurement already went through the router. For a
// server on an agent node the sweep measured it on the right node, flagged
// it, and then asked na-1's Docker to stop a container that lives on eu-4.
// The stop failed and the server kept running. This is the moss-smp incident
// (eu-4, 2026-09-13).
func TestQuotaWorkerStopsThroughTheOwningNode(t *testing.T) {
	ctx := context.Background()
	st := &quotaWiringStore{rows: map[string]store.Server{
		// 8 GB RAM: the default disk tier caps it at 25600 MB.
		"moss-smp": {ID: "moss-smp", NodeID: "eu-4", State: "running", RamMB: 8192, Hostname: "moss-smp.example.gg"},
	}}
	cache, err := registry.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	control := newQuotaNode(0)    // na-1: the control node, holds none of moss-smp's bytes
	agent := newQuotaNode(26_000) // eu-4: where moss-smp's data dir and container live
	router := cluster.NewRouter(
		func(id string) (string, bool) {
			b, ok := cache.ResolveByID(id)
			return b.NodeID, ok
		},
		routerSpecOf(ctx, cache),
		map[string]cluster.NodeClient{"na-1": control, "eu-4": agent},
	)

	var cfg config
	cfg.NodeID = "na-1"
	cfg.DataPlane.MaxServerDiskMB = 10240
	cfg.QuotaSweepInterval.Duration = time.Hour // one sweep (Run's first) inside this test
	w := newQuotaWorker(cache, router, &billingStops{}, cfg)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.Run(runCtx) }()
	defer func() { cancel(); <-done }()

	select {
	case id := <-agent.stops:
		if id != "moss-smp" {
			t.Fatalf("eu-4 was asked to stop %q, want moss-smp", id)
		}
	case id := <-control.stops:
		t.Fatalf("the stop for %q went to the control node, which does not run it — the sweep must stop a server on the node that owns it", id)
	case <-time.After(5 * time.Second):
		t.Fatal("moss-smp is over its cap (26000 > 25600 MB) on eu-4 but the sweep never stopped it there")
	}
	if rec, ok := cache.Get("moss-smp"); !ok || !rec.QuotaExceeded {
		t.Fatalf("the start gate reads the cache, which must carry the quota flag: %+v", rec)
	}
}
