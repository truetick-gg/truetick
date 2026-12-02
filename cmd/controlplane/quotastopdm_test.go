package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
	"time"

	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
	"mchost/internal/registry"
	"mchost/internal/store"
)

// thisNodeQuota is the control node's own NodeClient as the quota sweep uses
// it: s1 measures over its cap, and a stop goes to this node's lifecycle
// controller, as localNode.HibernateID does. Each stop is reported on stopped
// once it has returned.
type thisNodeQuota struct {
	cluster.NodeClient
	ctrl    lifecycle.Controller
	sizeMB  int64
	stopped chan string
}

func (n *thisNodeQuota) DirSizeMB(context.Context, string) (int64, bool, error) {
	return n.sizeMB, true, nil
}

func (n *thisNodeQuota) HibernateID(ctx context.Context, id string) error {
	err := n.ctrl.Hibernate(ctx, id)
	n.stopped <- id
	return err
}

// A quota stop of a server on the control node must not send the owner the
// idle-sleep DM, "went to sleep (scale-to-zero — it wakes on the next join)":
// while the quota flag stands the wake gate refuses every join (ErrOverQuota).
// The sweep stops through billingStops, the marker the billers' stops already
// carry, so the lifecycle hook records the forensic state.hibernated and no
// server_slept (final review 2026-09-23, B10-B11). Driven through
// newQuotaWorker, the production binding, and a real lifecycle controller
// whose OnTransition is the transition notices sharing that marker.
func TestQuotaStopSendsNoSleepDM(t *testing.T) {
	ctx := context.Background()
	o := &transitionOutbox{}
	stops := &billingStops{}
	tn, run := testTransitions(o, stops)
	ls := &lifeStore{recs: map[string]lifecycle.ServerRecord{
		"s1": {ID: "s1", Container: "mc_s1", State: lifecycle.StateRunning},
	}}
	ctrl := lifecycle.NewController(ls, lifecycle.NewFakeEngine(), nil, lifecycle.ControllerConfig{OnTransition: tn.hook})

	// The sweep's view: s1 on this node, running, 8 GB (default tier cap
	// 25600 MB) with 26000 MB on disk.
	cache, err := registry.New(ctx, &quotaWiringStore{rows: map[string]store.Server{
		"s1": {ID: "s1", NodeID: "na-1", State: "running", RamMB: 8192, Hostname: "survival-1", AccountID: "acc1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	node := &thisNodeQuota{ctrl: ctrl, sizeMB: 26_000, stopped: make(chan string, 1)}
	router := cluster.NewRouter(
		func(id string) (string, bool) {
			b, ok := cache.ResolveByID(id)
			return b.NodeID, ok
		},
		routerSpecOf(ctx, cache),
		map[string]cluster.NodeClient{"na-1": node},
	)
	var cfg config
	cfg.NodeID = "na-1"
	cfg.DataPlane.MaxServerDiskMB = 10240
	cfg.QuotaSweepInterval.Duration = time.Hour // one sweep: Run's first
	w := newQuotaWorker(cache, router, stops, cfg)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.Run(runCtx) }()
	select {
	case <-node.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("s1 is over its cap but the sweep never stopped it")
	}
	cancel()
	<-done
	run()
	if len(o.rows) != 0 {
		t.Fatalf("quota stop: outbox rows = %+v, want no server_slept — joins cannot wake a server over its disk quota", o.rows)
	}
	if len(o.events) != 1 || o.events[0].Kind != "state.hibernated" || o.events[0].ServerID != "s1" {
		t.Fatalf("quota stop: events = %+v, want the forensic state.hibernated for s1 still recorded", o.events)
	}

	// The contrast: the same server's idle stop, which the sweep did not
	// make, still tells the owner it sleeps until the next join.
	ls.SetState("s1", lifecycle.StateRunning)
	if err := ctrl.Hibernate(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	run()
	if len(o.rows) != 1 || o.rows[0].Kind != "server_slept" {
		t.Fatalf("idle stop: outbox rows = %+v, want one server_slept", o.rows)
	}
}

// main passes the quota sweep the same billingStops its transition notices
// read (TestMainStopsBillersThroughBillingStops pins that half): a fresh
// marker, or none, brings back the sleep DM after a quota stop. main is not
// unit-testable, so this pins the call on its source.
func TestMainStopsQuotaThroughBillingStops(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var calls []*ast.CallExpr
	ast.Inspect(f, func(n ast.Node) bool {
		if callOf("", "newQuotaWorker")(n) {
			calls = append(calls, n.(*ast.CallExpr))
		}
		return true
	})
	if len(calls) != 1 {
		t.Fatalf("newQuotaWorker calls in main.go = %d, want exactly one", len(calls))
	}
	sawStops := false
	for _, a := range calls[0].Args {
		if id, ok := a.(*ast.Ident); ok && id.Name == "billStops" {
			sawStops = true
		}
	}
	if !sawStops {
		t.Fatal("main.go's newQuotaWorker call must pass billStops, the marker its transitionNotices read")
	}
}
