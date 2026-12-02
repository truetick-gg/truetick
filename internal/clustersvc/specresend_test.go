package clustersvc_test

import (
	"context"
	"testing"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/registry"
)

// A spec re-sent after a mods add or remove (registry.ResendServerSpecs)
// goes out as a PUT with no state. The agent applies a PUT's state when it
// has one (cmd/controlplane applyWatchEvent), and the control plane's state
// can lag the agent's own — a ReportState still in flight right after a wake
// — so a state riding along with a spec refresh would roll the agent back,
// for example to hibernated on a container that is starting. A PUT without
// the flag still carries its state; since the final review (B07-state-echo)
// the registry sends one only for an id the node may not hold yet — a new
// server, a node flip, a rename (registry TestSpecPushesReachTheNodeWithoutState).
func TestWatchServersSpecOnlyPutCarriesNoState(t *testing.T) {
	rec := lifecycle.ServerRecord{ID: "s1", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent, 2)
	evCh <- registry.CacheEvent{Kind: "put", ID: "s1", Backend: registry.Backend{ID: "s1", NodeID: "eu-1", State: lifecycle.StateHibernated}, SpecOnly: true}
	evCh <- registry.CacheEvent{Kind: "put", ID: "s1", Backend: registry.Backend{ID: "s1", NodeID: "eu-1", State: lifecycle.StateRunning}}
	close(evCh)

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, fakeSource{records: []lifecycle.ServerRecord{rec}, events: evCh}, nil, nil, nil)
	stream := &fakeStream{ctx: context.Background()}
	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil {
		t.Fatalf("WatchServers: %v", err)
	}
	if len(stream.events) != 3 {
		t.Fatalf("events = %d, want the snapshot PUT and the two live PUTs", len(stream.events))
	}
	refresh, plain := stream.events[1], stream.events[2]
	if refresh.Kind != clusterv1.ServerSliceEvent_PUT || refresh.Spec.GetId() != "s1" {
		t.Fatalf("spec refresh = %+v, want a PUT carrying s1's spec", refresh)
	}
	if refresh.State != "" {
		t.Errorf("spec refresh carries state %q; the agent would apply it over its own", refresh.State)
	}
	if plain.State != "running" {
		t.Errorf("an ordinary PUT carries state %q, want running", plain.State)
	}
}
