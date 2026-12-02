package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

func TestGetFleetStatsAggregatesCapacity(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", Label: "", State: "active"},
		{ID: "eu-1", Region: "eu", Label: "", State: "active"},
	}
	snaps := map[string]lifecycle.CapacitySnapshot{
		"na-1": {CoresUsable: 7, CoresUsed: 1, CpusPerServer: 1},
		"eu-1": {CoresUsable: 7, CoresUsed: 2, CpusPerServer: 1},
	}
	svc := newRegionSvc(nodes, snaps) // empty cache → ActiveServers 0; we assert capacity only
	r, err := svc.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
	if err != nil {
		t.Fatalf("GetFleetStats: %v", err)
	}
	if r.CoresUsable != 14 {
		t.Errorf("CoresUsable = %v, want 14 (7+7 summed)", r.CoresUsable)
	}
	if r.CoresUsed != 3 {
		t.Errorf("CoresUsed = %v, want 3 (1+2)", r.CoresUsed)
	}
}

// TestFleetStatsExcludesUnreachable: the public status page sums capacity over
// the nodes that actually answered. A node whose read failed, or that has not
// answered by the shared deadline, is left out of both totals — its cores are
// not usable right now — and the page does not wait on it: nodes are read in
// parallel under one deadline (capacityFanoutTimeout). The reads used to run
// one after another with no deadline, so one silent agent held the public
// status page.
func TestFleetStatsExcludesUnreachable(t *testing.T) {
	withCapacityFanoutTimeout(t, 250*time.Millisecond)
	nodes := []store.Node{
		{ID: "eu-1", Region: "eu", State: "active"}, // never answers
		{ID: "eu-2", Region: "eu", State: "down"},   // answers with no reading (ok=false)
		{ID: "na-1", Region: "na", State: "active"}, // answers
	}
	rr := newSlowCapacityRouter(t, map[string]lifecycle.CapacitySnapshot{
		"na-1": {CoresUsable: 7, CoresUsed: 1, CpusPerServer: 1},
	}, "eu-1")
	svc := regionSvcWithRouter(rr, nodes)

	type result struct {
		resp *pb.FleetStatsResponse
		err  error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		resp, err := svc.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
		done <- result{resp, err}
	}()
	var got result
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("GetFleetStats is still waiting on a node that never answers after 5s — there is no shared deadline")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("GetFleetStats took %v under a 250ms capacity deadline", took)
	}
	if got.err != nil {
		t.Fatalf("GetFleetStats: %v", got.err)
	}
	if got.resp.CoresUsable != 7 || got.resp.CoresUsed != 1 {
		t.Errorf("cores usable/used = %v/%v, want 7/1 — na-1's reading alone", got.resp.CoresUsable, got.resp.CoresUsed)
	}
	if got.resp.CpusPerServer != 1 {
		t.Errorf("cpus_per_server = %v, want 1 from na-1, never a silent node's zero", got.resp.CpusPerServer)
	}
}

func TestGetFleetStats(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"a": {ID: "a", State: "running"},
		"b": {ID: "b", State: "running"},
		"c": {ID: "c", State: "hibernated"},
	}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 20.0, MSPT: 5, TickLive: true, TPSSource: serverstats.TPSSourceCore},
		"b": {TPS: 19.0, MSPT: 30, TickLive: true, TPSSource: serverstats.TPSSourceCore},
	}}
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 5, CoresUsed: 2, CpusPerServer: 1}}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
	if err != nil || r.ActiveServers != 2 || r.LiveSamples != 2 || r.AvgTps != 19.5 || r.MinTps != 19.0 || r.CoresUsable != 5 {
		t.Fatalf("fleet: %+v %v", r, err)
	}

	// no live samples -> zeros (honest empty)
	empty := &fakeMetrics{m: map[string]serverstats.Sample{}}
	svc2 := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, empty, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	r2, err := svc2.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
	if err != nil || r2.ActiveServers != 2 || r2.LiveSamples != 0 || r2.AvgTps != 0 {
		t.Fatalf("empty fleet: %+v %v", r2, err)
	}
}

// A VELOCITY proxy now always yields a sample (F1: docker resource stats are
// collected even though it has no RCON — ADR-0050 §7), but that sample's
// TPS/MSPT are zero-value, not real measurements (TickLive stays false). If
// GetFleetStats counted it, an always-live proxy with TPS=0 would drag the
// public status page's MinTps to 0 forever. Three sibling call sites already
// gate the same way: GetServerMetrics (metrics.go), AdminListServers and
// AdminGetServer (admin.go / admin_forensics.go) all key `live`/tps off
// TickLive, never off Latest()'s ok alone.
func TestGetFleetStatsGatesOnTickLive(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"a": {ID: "a", State: "running"},
		"p": {ID: "p", State: "running"}, // proxy: resource-only sample, TickLive false
	}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 20.0, MSPT: 5, TickLive: true, TPSSource: serverstats.TPSSourceCore},
		"p": {TPS: 0, MSPT: 0, TickLive: false, CPUPercent: 3, MemLimitMB: 512},
	}}
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 5, CoresUsed: 2, CpusPerServer: 1}}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
	if err != nil {
		t.Fatalf("GetFleetStats: %v", err)
	}
	if r.ActiveServers != 2 {
		t.Fatalf("ActiveServers = %d, want 2 (both running, incl. the proxy)", r.ActiveServers)
	}
	if r.LiveSamples != 1 || r.AvgTps != 20.0 || r.MinTps != 20.0 {
		t.Fatalf("resource-only (TickLive=false) sample must not count toward TPS aggregates: %+v", r)
	}
}

// The public status page prints ONE fleet TPS number (avg · min). This USED
// to exclude every TPSSourceMeasured sample (ADR-0057 §3): a core-reported
// rate and a rate this collector measured from the world tick counter came
// from different code paths, and mixing them silently nudged a PUBLIC number.
// Task 3 removed the reason for that split — the `tick` flavor is now how
// EVERY core's TPS gets measured (Paper/Purpur/Vanilla/Fabric all route
// through the same rate tracker past the 1.20.3 floor) — so a vanilla/fabric
// sample is no longer a different estimator, just a different RCON command
// that happened to answer. It now counts like any other measured sample; only
// TPSSourceUnspecified (no reading at all) is still excluded, which
// TestGetFleetStatsExcludesUnspecifiedTPSSource below covers.
func TestGetFleetStatsIncludesMeasuredTPS(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"a": {ID: "a", State: "running"},
		"v": {ID: "v", State: "running"}, // vanilla: measured TPS
	}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 19.0, MSPT: 30, TickLive: true, TPSSource: serverstats.TPSSourceCore},
		"v": {TPS: 20.0, MSPT: 0.2, TickLive: true, TPSSource: serverstats.TPSSourceMeasured},
	}}
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 5, CoresUsed: 2, CpusPerServer: 1}}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
	if err != nil {
		t.Fatalf("GetFleetStats: %v", err)
	}
	if r.ActiveServers != 2 {
		t.Errorf("ActiveServers = %d, want 2 (both are running)", r.ActiveServers)
	}
	if r.LiveSamples != 2 || r.AvgTps != 19.5 || r.MinTps != 19.0 {
		t.Errorf("a measured sample must count once every core is measured the same way: %+v", r)
	}
}

// The exact defect a review round found live in this file: TickLive alone does
// not imply a TPS was ever measured — the `tick` flavor sets TickLive as soon
// as MSPT/status land, before rateTracker.Observe produces a rate (first poll
// after start/wake, or any other ok=false case, e.g. a paused-empty world). A
// sample in that state (TickLive=true, TPSSource=Unspecified, TPS=0 by
// construction) must never enter this aggregate: counting it pins MinTps to
// 0.0 and pulls AvgTps down on an otherwise healthy fleet — on truetick.gg's
// own public status page. Gating on `== TPSSourceMeasured` (this file's first
// draft of the Task 3 bridge) let exactly this sample through; gating on
// `!= TPSSourceCore` does not.
func TestGetFleetStatsExcludesUnspecifiedTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"a": {ID: "a", State: "running"},
		"w": {ID: "w", State: "running"}, // just woke / first poll: no rate yet
	}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 20.0, MSPT: 5, TickLive: true, TPSSource: serverstats.TPSSourceCore},
		"w": {TPS: 0, MSPT: 3, TickLive: true, TPSSource: serverstats.TPSSourceUnspecified},
	}}
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 5, CoresUsed: 2, CpusPerServer: 1}}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
	if err != nil {
		t.Fatalf("GetFleetStats: %v", err)
	}
	if r.ActiveServers != 2 {
		t.Errorf("ActiveServers = %d, want 2 (both are running)", r.ActiveServers)
	}
	if r.LiveSamples != 1 || r.AvgTps != 20.0 || r.MinTps != 20.0 {
		t.Fatalf("an Unspecified-source sample (no reading yet) must not count, and must not drag MinTps to 0: %+v", r)
	}
}

// rateTracker.Observe deliberately reports TPS=0 (HasTPSReading true) for a
// world whose tick counter has genuinely stopped advancing while players are
// still connected (rate.go: a stalled counter is only news if someone's there
// to notice it). That measured 0.0 is exactly the number this public
// aggregate exists to surface — a frozen paid server is the worst thing
// "fleet TPS" could hide.
//
// The old code used `minTps == 0` to mean "not set yet". That collapsed a
// genuine measured zero into the same state as "no minimum seen"; whichever
// positive sample this loop happened to visit right after the stalled one
// then silently overwrote it, because both fakeCache and fakeMetrics (like
// production's own server list) are backed by a Go map, and map iteration
// order is unspecified. This test seeds nine distinct positive samples
// alongside the one stalled sample so that, under the old sentinel, all but
// one of the ten possible visit orders trigger the overwrite — a strong,
// though not mathematically 100%, regression guard. The fixed code
// (`out.LiveSamples == 1` marks the first reading of this pass) is correct
// for every ordering by construction, not by luck.
func TestGetFleetStatsMeasuredZeroBecomesMin(t *testing.T) {
	servers := map[string]store.Server{"z": {ID: "z", State: "running"}}
	samples := map[string]serverstats.Sample{
		// stalled world, players still connected — see rate.go's Observe.
		"z": {TPS: 0, MSPT: 45, TickLive: true, TPSSource: serverstats.TPSSourceMeasured},
	}
	for i := 0; i < 9; i++ {
		id := fmt.Sprintf("p%d", i)
		servers[id] = store.Server{ID: id, State: "running"}
		samples[id] = serverstats.Sample{TPS: 19.0 + float64(i)*0.1, MSPT: 5, TickLive: true, TPSSource: serverstats.TPSSourceCore}
	}
	fc := &fakeCache{m: servers}
	fm := &fakeMetrics{m: samples}
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 5, CoresUsed: 2, CpusPerServer: 1}}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.GetFleetStats(context.Background(), &pb.GetFleetStatsRequest{})
	if err != nil {
		t.Fatalf("GetFleetStats: %v", err)
	}
	if r.LiveSamples != 10 {
		t.Fatalf("LiveSamples = %d, want 10 (every measured/core sample counts)", r.LiveSamples)
	}
	if r.MinTps != 0 {
		t.Fatalf("MinTps = %v, want 0 — a stalled server with players on it must be the reported minimum, not silently lost to whatever positive sample the loop visited right after it", r.MinTps)
	}
}
