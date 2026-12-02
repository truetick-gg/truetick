package main

import (
	"testing"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// The agent can be ahead of the control plane: it started a container on a
// wake and its ReportState is still on the way. A mods add or remove in that
// window re-sends the spec (registry.ResendServerSpecs), and that PUT carries
// no state (clustersvc toSliceEvent) — so the agent takes the new mods list
// and keeps "starting". A PUT that did carry the control plane's older state
// would put the agent back to hibernated on a container that is starting,
// which is what every spec push did before the re-send existed.
func TestApplyWatchEvent_SpecRefreshKeepsANewerLocalState(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", Hostname: "s1.host", Mods: []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "fALzjamp"}}})
	a.SetState("s1", lifecycle.StateStarting)

	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind: clusterv1.ServerSliceEvent_PUT,
		Spec: &clusterv1.ServerSpec{Id: "s1", Hostname: "s1.host", Mods: []*clusterv1.ModSpec{
			{Source: "modrinth", ProjectId: "fALzjamp"},
			{Source: "modrinth", ProjectId: "P7dR8mSH"},
		}},
	})

	if r, _ := a.Get("s1"); r.State != lifecycle.StateStarting {
		t.Fatalf("state after a spec refresh = %v, want the agent's own starting", r.State)
	}
	spec, _ := a.Spec("s1")
	if len(spec.Mods) != 2 || spec.Mods[1].ProjectID != "P7dR8mSH" {
		t.Fatalf("mods after the refresh = %+v, want the re-sent list", spec.Mods)
	}

	// A PUT that does carry the control plane's state (the connect snapshot)
	// does not roll a held id back either: that state applies only to an id
	// this node does not hold yet (DELTA review 2026-09-23,
	// snapshot-state-rollback).
	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind:  clusterv1.ServerSliceEvent_PUT,
		Spec:  &clusterv1.ServerSpec{Id: "s1", Hostname: "s1.host"},
		State: "hibernated",
	})
	if r, _ := a.Get("s1"); r.State != lifecycle.StateStarting {
		t.Fatalf("a stateful PUT for a held id replaced the agent's state: got %v, want starting", r.State)
	}
	// The contrast: for an id this node does not hold, the PUT's state applies.
	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind:  clusterv1.ServerSliceEvent_PUT,
		Spec:  &clusterv1.ServerSpec{Id: "s2", Hostname: "s2.host"},
		State: "running",
	})
	if r, _ := a.Get("s2"); r.State != lifecycle.StateRunning {
		t.Fatalf("a PUT creating s2 with state running left it at %v", r.State)
	}
}
