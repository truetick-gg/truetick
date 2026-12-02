package clustersvc_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
)

// M6 (final review): while a rename is in flight or held, the agent already
// reports the NEW id — the node step ran — but the control cache still knows
// only the old one. SetState for that unknown id failed its store write on
// every heartbeat: a needs-persist mark for an id with no row and one log line
// per beat per server. An unknown id a rename latches is skipped, logged once.
// An unknown id nobody latches still goes to the sink exactly as before.
func TestHeartbeatSkipsAnUnknownIDARenameHolds(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	sink := &fakeSink{}
	src := fakeSource{records: []lifecycle.ServerRecord{{ID: "maple", NodeID: "eu-5", State: lifecycle.StateHibernated}}}
	gates := fakeGates{moving: map[string]bool{"maple": true, "quince": true}}
	srv := clustersvc.NewControlServer(gates, nil, sink, src, nil, nil, nil)

	for i := 0; i < 3; i++ {
		if _, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
			NodeId:     "eu-5",
			Containers: []*clusterv1.ContainerState{{Id: "quince", State: "hibernated"}},
		}); err != nil {
			t.Fatalf("Heartbeat: %v", err)
		}
	}
	if sink.writes != 0 {
		t.Fatalf("SetState ran %d times for a latched id the cache does not know, want 0", sink.writes)
	}
	if n := strings.Count(buf.String(), "quince"); n != 1 {
		t.Fatalf("log lines naming quince = %d over 3 beats, want exactly 1:\n%s", n, buf.String())
	}

	// Not latched: unchanged behaviour — the sink hears it.
	if _, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
		NodeId:     "eu-5",
		Containers: []*clusterv1.ContainerState{{Id: "stranger", State: "hibernated"}},
	}); err != nil {
		t.Fatal(err)
	}
	if sink.states["stranger"] != lifecycle.StateHibernated {
		t.Fatalf("an unknown, unlatched id no longer reaches the sink: %+v", sink.states)
	}
}
