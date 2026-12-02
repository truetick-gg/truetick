package clustersvc_test

// TestE2E_RemoteNodeDiagnoseReachesWiredAgentProbe is Task 8b's required
// proof that the diagnose routing path is actually alive end to end, not
// just "every layer's own unit tests pass."
//
// Before this task, the whole slice was unreachable in production even
// though every individual layer (cluster/node.go, cluster/remote.go,
// cluster/router.go) had its own passing tests: no agent ever answered
// Diagnose with anything but Unimplemented (clustersvc.NodeServer only
// embedded UnimplementedNodeServiceServer — no Diagnose method existed at
// all), and even a hand-rolled fake agent's measured response would have
// come back through remote.go's mapDiagnostic with GCWallPct()/Heap()
// permanently gated ok=false (internal/diagnose's private gcOk/heapOk bits
// were unreachable from outside the package). Exactly the class this
// project has hit before — half a feature in prod, a dead endpoint
// (voicechat-extra-port-mapping.md, admin-health-dashboard.md's own
// callouts) — except this time caught before merge.
//
// This test builds the REAL clustersvc.NodeServer (not a fake
// NodeServiceServer stand-in, unlike diagnose_test.go in internal/cluster),
// serves it over real mTLS on loopback (mirrors TestE2E_RemoteNodeStartAsyncSpec
// and TestE2E_RemoteNodeCapacityCarriesRefusalIdentity above), and dials it
// with the real cluster.NewRemoteNode the router uses in production. Before
// Task 8b Part 2, this failed with codes.Unimplemented. Before Part 1, it
// would have succeeded but with GCWallPct()/Heap() both reporting ok=false
// despite the wired probe returning ok=true — the exact regression
// TestRemoteNodeDiagnoseCarriesMeasuredPlatform (internal/cluster) locks
// down at the unit level; this test proves the SAME thing survives a real
// network hop through the SAME NodeServer production code wires it to.
import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"

	"mchost/internal/cluster"
	"mchost/internal/clustersvc"
	"mchost/internal/diagnose"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// startDiagnoseNodeServer starts a real NodeServer (wired with the given
// diagnose probe) over mTLS on a random loopback port — startNodeServiceServer
// (e2e_test.go) with clustersvc.Option support added, since that helper's
// signature has no room for WithDiagnoseProbe and changing it would touch
// every other e2e test in this file's sibling.
func startDiagnoseNodeServer(t *testing.T, dir string, probe func(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error)) string {
	t.Helper()
	sc, err := cluster.ServerCreds(
		filepath.Join(dir, "ca.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"),
	)
	if err != nil {
		t.Fatalf("ServerCreds: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	agentStore := clustersvc.NewAgentStore()
	srv := grpc.NewServer(grpc.Creds(sc))
	clusterv1.RegisterNodeServiceServer(srv, clustersvc.NewNodeServer(
		&e2eController{}, e2eProvisioner{}, agentStore,
		clustersvc.WithDiagnoseProbe(probe),
	))
	go srv.Serve(lis) //nolint:errcheck
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// TestE2E_RemoteNodeDiagnoseReachesWiredAgentProbe is the test described in
// this file's package doc comment above.
func TestE2E_RemoteNodeDiagnoseReachesWiredAgentProbe(t *testing.T) {
	dir := t.TempDir()
	writeCerts(t, dir, []string{"localhost"})

	measuredAt := time.Unix(1_700_000_000, 0)
	var gotID string
	var gotIncludeContent bool
	nodeAddr := startDiagnoseNodeServer(t, dir, func(_ context.Context, id string, includeContent bool) (diagnose.Snapshot, error) {
		gotID = id
		gotIncludeContent = includeContent
		plat := diagnose.NewMeasuredPlatform(
			diagnose.Block{MeasuredAt: measuredAt},
			10.0,
			125, 1000,
			0.325, true,
			6.5,
			512*1024*1024, 2048*1024*1024, true,
		)
		return diagnose.Snapshot{
			ServerID: id, NodeID: "eu-3", CoreType: "PAPER", MCVersion: "1.21.11",
			Platform: plat,
			Content: diagnose.Content{
				Block:           diagnose.Block{MeasuredAt: measuredAt},
				TickingEntities: 2871,
				MobCaps:         []diagnose.MobCap{{Category: "monster", Current: 70, Cap: 70}},
				TopEntities:     []diagnose.EntityCount{{Type: "minecraft:cow", Count: 1400}},
			},
		}, nil
	})

	conn := dialClient(t, dir, nodeAddr)
	rn := cluster.NewRemoteNode(clusterv1.NewNodeServiceClient(conn))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	got, err := rn.Diagnose(ctx, "willowsmp", true)
	// The pre-Part-2 failure mode: every agent answered Unimplemented, no
	// matter what (or whether) a probe was wired, because NodeServer had no
	// Diagnose method at all.
	if err != nil {
		t.Fatalf("Diagnose over real mTLS: %v (this is exactly the Unimplemented failure the routing slice shipped with — a diagnose probe wired on the agent must actually be reachable from the control node)", err)
	}

	if gotID != "willowsmp" {
		t.Fatalf("agent's probe got id %q, want willowsmp", gotID)
	}
	if !gotIncludeContent {
		t.Fatal("agent's probe did not receive includeContent=true over the wire")
	}

	if !got.Platform.Measured() {
		t.Fatal("measured platform block arrived as absent")
	}
	if pct, ok := got.Platform.ThrottledPct(); !ok || pct != 12.5 {
		t.Fatalf("ThrottledPct = (%v, %v), want (12.5, true)", pct, ok)
	}
	// The pre-Part-1 failure mode: mapDiagnostic couldn't set the private
	// gcOk/heapOk gates, so these always read ok=false even with a real
	// value on the wire.
	pct, ok := got.Platform.GCWallPct()
	if !ok {
		t.Fatal("GCWallPct ok = false over a real network hop — the gcOk gate did not survive mapDiagnostic")
	}
	if pct != 3.25 {
		t.Fatalf("GCWallPct = %v, want 3.25", pct)
	}
	used, max, ok := got.Platform.Heap()
	if !ok {
		t.Fatal("Heap ok = false over a real network hop — the heapOk gate did not survive mapDiagnostic")
	}
	if used != 512*1024*1024 || max != 2048*1024*1024 {
		t.Fatalf("Heap = (%d, %d), want (%d, %d)", used, max, uint64(512*1024*1024), uint64(2048*1024*1024))
	}
	// R23 (Task 8c): CPUQuotaCores must survive the same real network hop —
	// before this fix it had no wire field at all, so a Measured()==true
	// remote-node Platform silently reported 0 cores, indistinguishable
	// from a real reading, for every server not on the control node itself.
	if got.Platform.CPUQuotaCores != 6.5 {
		t.Fatalf("CPUQuotaCores = %v over a real network hop, want 6.5", got.Platform.CPUQuotaCores)
	}

	if !got.Content.Measured() {
		t.Fatal("measured content block arrived as absent")
	}
	if got.Content.TickingEntities != 2871 {
		t.Fatalf("TickingEntities = %d, want 2871", got.Content.TickingEntities)
	}
	if len(got.Content.MobCaps) != 1 || got.Content.MobCaps[0].Category != "monster" {
		t.Fatalf("MobCaps = %+v", got.Content.MobCaps)
	}
	if len(got.Content.TopEntities) != 1 || got.Content.TopEntities[0].Type != "minecraft:cow" {
		t.Fatalf("TopEntities = %+v", got.Content.TopEntities)
	}
	if got.NodeID != "eu-3" || got.CoreType != "PAPER" || got.MCVersion != "1.21.11" {
		t.Fatalf("identity = %+v", got)
	}
}
