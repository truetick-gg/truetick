package main

import (
	"context"
	"testing"
	"time"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// The connect snapshot (ControlServer.WatchServers) sends every server on the
// node as a PUT with the control plane's state, and the control plane's state
// lags this node's: a wake finishes here while its ReportState(running) is lost
// (every control deploy restarts the control plane while agents keep running,
// and a stream blip does the same), an idle stop lands while the control plane
// is away. The agent re-dials every 2 s, before its next 10 s heartbeat, so the
// snapshot used to reach it first and roll it back to the stale state; the
// heartbeat then reported that stale state, equal to the control plane's, and
// nothing corrected it (DELTA review 2026-09-23, snapshot-state-rollback).
//
// A PUT's state is for an id this node does not hold yet: an agent restart
// (empty store), a new server, a node flip onto this node, a rename's new id.
// For an id it holds, its own state stands and its next heartbeat corrects the
// control plane.
func TestConnectSnapshotLeavesTheAgentsOwnStateAlone(t *testing.T) {
	cases := []struct {
		name     string
		held     bool
		agent    lifecycle.State // the state this node holds (when held)
		snapshot string          // the state the connect snapshot carries
		want     lifecycle.State
	}{
		{"woke here, control still says starting", true, lifecycle.StateRunning, "starting", lifecycle.StateRunning},
		{"idled out here, control still says running", true, lifecycle.StateHibernated, "running", lifecycle.StateHibernated},
		{"booting here, control still says hibernated", true, lifecycle.StateStarting, "hibernated", lifecycle.StateStarting},
		{"installing here, control still says hibernated", true, lifecycle.StateInstalling, "hibernated", lifecycle.StateInstalling},
		{"an id this node does not hold takes the snapshot's state", false, 0, "running", lifecycle.StateRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := clustersvc.NewAgentStore()
			if tc.held {
				a.Put(store.Server{ID: "s1", Container: "mc_s1", Hostname: "s1.host"})
				a.SetState("s1", tc.agent)
			}

			applyWatchEvent(a, &clusterv1.ServerSliceEvent{
				Kind:  clusterv1.ServerSliceEvent_PUT,
				Spec:  &clusterv1.ServerSpec{Id: "s1", Container: "mc_s1", Hostname: "s1.host", RamMb: 4096},
				State: tc.snapshot,
			})

			r, ok := a.Get("s1")
			if !ok {
				t.Fatal("the PUT left no entry for s1")
			}
			if r.State != tc.want {
				t.Fatalf("state after the snapshot PUT = %v, want %v", r.State, tc.want)
			}
			if r.RamMB != 4096 {
				t.Fatalf("RamMB after the snapshot PUT = %d, want the spec's 4096 — the spec itself must still apply", r.RamMB)
			}
		})
	}
}

// End to end, through this node's own reconciler — what the rollback cost a
// player: a server a player just woke is RUNNING here with its container up,
// the control plane (restarted while the ReportState was in flight) still says
// starting, and its snapshot arrives. The reconciler then read "db=starting
// container=running" and stopped the container under the player.
func TestConnectSnapshotDoesNotGetAWokenServerStopped(t *testing.T) {
	ctx := context.Background()
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMB: 2048})
	eng := lifecycle.NewFakeEngine()
	if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx, "mc_s1"); err != nil {
		t.Fatal(err)
	}
	a.SetState("s1", lifecycle.StateRunning)
	var crashes []string
	ctl := lifecycle.NewController(a, eng, nil, lifecycle.ControllerConfig{
		StartTimeout:    time.Second,
		PollInterval:    time.Millisecond,
		OnCrashDetected: func(id string, _ int64, _ string) { crashes = append(crashes, id) },
	})

	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind:  clusterv1.ServerSliceEvent_PUT,
		Spec:  &clusterv1.ServerSpec{Id: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMb: 2048},
		State: "starting",
	})
	ctl.ReconcileAll(ctx, a.List(), nil)

	if !eng.IsRunning("mc_s1") {
		t.Fatal("the reconciler stopped the container a player just woke: the snapshot's stale 'starting' replaced this node's RUNNING")
	}
	if r, _ := a.Get("s1"); r.State != lifecycle.StateRunning {
		t.Fatalf("state = %v, want RUNNING", r.State)
	}
	if len(crashes) != 0 {
		t.Fatalf("crash reported for %v", crashes)
	}
}

// The mirror case: the server idled out here while the control plane was away
// (its ReportState(hibernated) lost), so the snapshot says running over a
// stopped container. The reconciler then read "db=running container=stopped",
// paged the operators with a false "Server crashed" and the control plane
// billed the gap.
func TestConnectSnapshotDoesNotTurnAnIdleStopIntoACrash(t *testing.T) {
	ctx := context.Background()
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMB: 2048})
	eng := lifecycle.NewFakeEngine()
	if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	var crashes []string
	ctl := lifecycle.NewController(a, eng, nil, lifecycle.ControllerConfig{
		StartTimeout:    time.Second,
		PollInterval:    time.Millisecond,
		OnCrashDetected: func(id string, _ int64, _ string) { crashes = append(crashes, id) },
	})

	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind:  clusterv1.ServerSliceEvent_PUT,
		Spec:  &clusterv1.ServerSpec{Id: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMb: 2048},
		State: "running",
	})
	ctl.ReconcileAll(ctx, a.List(), nil)

	if len(crashes) != 0 {
		t.Fatalf("a crash was reported for %v: the snapshot's stale 'running' replaced this node's HIBERNATED", crashes)
	}
	if r, _ := a.Get("s1"); r.State != lifecycle.StateHibernated {
		t.Fatalf("state = %v, want HIBERNATED", r.State)
	}
}
