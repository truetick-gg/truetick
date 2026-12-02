package clustersvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/clustersvc"
	"mchost/internal/diagnose"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// TestNodeServerDiagnoseUnconfigured: a node with no prober wired answers
// Unimplemented — mirrors TestNodeServerDirSizeUnconfigured exactly. Before
// Task 8b this was the ONLY possible answer for every agent node, since
// NodeServer had no Diagnose method at all (embedded
// UnimplementedNodeServiceServer answered Unimplemented for the same
// reason). The control side must read this as "unknown," never as a clean
// diagnosis.
func TestNodeServerDiagnoseUnconfigured(t *testing.T) {
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore())

	_, err := n.Diagnose(context.Background(), &clusterv1.DiagnoseReq{Id: "s1", IncludeContent: true})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("code = %v, want Unimplemented (err=%v)", status.Code(err), err)
	}
}

// TestNodeServerDiagnoseForwardsRequestAndMapsMeasuredSnapshot: the request
// reaches the wired probe intact, and a fully-measured domain Snapshot maps
// onto the wire with every optional field set — including GC/heap, built
// through diagnose.NewMeasuredPlatform so the ok gates are real, not just
// present-looking zero values.
func TestNodeServerDiagnoseForwardsRequestAndMapsMeasuredSnapshot(t *testing.T) {
	var gotID string
	var gotIC bool
	measuredAt := time.Unix(1_700_000_000, 0)
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore(),
		clustersvc.WithDiagnoseProbe(func(_ context.Context, id string, includeContent bool) (diagnose.Snapshot, error) {
			gotID = id
			gotIC = includeContent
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
		}))

	resp, err := n.Diagnose(context.Background(), &clusterv1.DiagnoseReq{Id: "willowsmp", IncludeContent: true})
	if err != nil {
		t.Fatalf("Diagnose: %v", err)
	}
	if gotID != "willowsmp" {
		t.Fatalf("probe got id %q, want willowsmp", gotID)
	}
	if !gotIC {
		t.Fatal("probe did not receive includeContent=true")
	}

	if resp.NodeId != "eu-3" || resp.CoreType != "PAPER" || resp.McVersion != "1.21.11" {
		t.Fatalf("identity fields = %+v", resp)
	}
	if resp.PlatformAbsent != "" {
		t.Fatalf("PlatformAbsent = %q, want empty for a measured block", resp.PlatformAbsent)
	}
	if resp.ThrottledPct == nil || *resp.ThrottledPct != 12.5 {
		t.Fatalf("ThrottledPct = %v, want 12.5", resp.ThrottledPct)
	}
	if resp.GcWallPct == nil || *resp.GcWallPct != 3.25 {
		t.Fatalf("GcWallPct = %v, want 3.25 — the gcOk gate must reach the wire as a set pointer", resp.GcWallPct)
	}
	if resp.HeapUsedBytes == nil || *resp.HeapUsedBytes != 512*1024*1024 {
		t.Fatalf("HeapUsedBytes = %v, want %d", resp.HeapUsedBytes, uint64(512*1024*1024))
	}
	if resp.HeapMaxBytes == nil || *resp.HeapMaxBytes != 2048*1024*1024 {
		t.Fatalf("HeapMaxBytes = %v, want %d", resp.HeapMaxBytes, uint64(2048*1024*1024))
	}
	if resp.WindowSeconds != 10.0 {
		t.Fatalf("WindowSeconds = %v, want 10.0", resp.WindowSeconds)
	}
	// R23 (Task 8c): CPUQuotaCores has no ok-gate, but it still needs a wire
	// slot — before this fix, diagnosticSnapshotToWire dropped it entirely
	// and every remote-node server's quota silently became 0 on the other
	// end (mapDiagnostic), indistinguishable from a real "0 cores" reading.
	if resp.CpuQuotaCores == nil || *resp.CpuQuotaCores != 6.5 {
		t.Fatalf("CpuQuotaCores = %v, want 6.5", resp.CpuQuotaCores)
	}

	if resp.ContentAbsent != "" {
		t.Fatalf("ContentAbsent = %q, want empty for a measured block", resp.ContentAbsent)
	}
	if resp.TickingEntities == nil || *resp.TickingEntities != 2871 {
		t.Fatalf("TickingEntities = %v, want 2871", resp.TickingEntities)
	}
	if len(resp.MobCaps) != 1 || resp.MobCaps[0].Category != "monster" || resp.MobCaps[0].Current != 70 || resp.MobCaps[0].Cap != 70 {
		t.Fatalf("MobCaps = %+v", resp.MobCaps)
	}
	if len(resp.TopEntities) != 1 || resp.TopEntities[0].Type != "minecraft:cow" || resp.TopEntities[0].Count != 1400 {
		t.Fatalf("TopEntities = %+v", resp.TopEntities)
	}
}

// TestNodeServerDiagnoseKeepsAbsencesAbsent: an unmeasured Platform/Content
// (probe returned Absent, e.g. no container / no level-name) must map onto
// the wire as a non-empty *Absent string and every optional numeric field
// left nil — never a zero standing in for "we didn't measure," the same
// invariant DirSize's exists=false enforces for disk usage.
func TestNodeServerDiagnoseKeepsAbsencesAbsent(t *testing.T) {
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore(),
		clustersvc.WithDiagnoseProbe(func(_ context.Context, id string, _ bool) (diagnose.Snapshot, error) {
			return diagnose.Snapshot{
				ServerID: id, NodeID: "eu-3",
				Platform: diagnose.Platform{Block: diagnose.Block{Absent: "could not read container stats: no such container"}},
				Content:  diagnose.Content{Block: diagnose.Block{Absent: "no level-name known for this server — refusing to guess a world"}},
			}, nil
		}))

	resp, err := n.Diagnose(context.Background(), &clusterv1.DiagnoseReq{Id: "s1", IncludeContent: true})
	if err != nil {
		t.Fatalf("Diagnose: %v", err)
	}
	if resp.PlatformAbsent == "" {
		t.Fatal("PlatformAbsent is empty for an unmeasured platform block")
	}
	if resp.ThrottledPct != nil || resp.GcWallPct != nil || resp.HeapUsedBytes != nil || resp.HeapMaxBytes != nil || resp.CpuQuotaCores != nil {
		t.Fatalf("optional platform fields set on an absent block: throttled=%v gc=%v heapUsed=%v heapMax=%v cpuQuota=%v",
			resp.ThrottledPct, resp.GcWallPct, resp.HeapUsedBytes, resp.HeapMaxBytes, resp.CpuQuotaCores)
	}
	if resp.ContentAbsent == "" {
		t.Fatal("ContentAbsent is empty for an unmeasured content block")
	}
	if resp.TickingEntities != nil || len(resp.MobCaps) != 0 || len(resp.TopEntities) != 0 {
		t.Fatalf("optional content fields set on an absent block: ticking=%v mobcaps=%v top=%v",
			resp.TickingEntities, resp.MobCaps, resp.TopEntities)
	}
}

// TestNodeServerDiagnoseProbeErrorSurfaces: a probe error must reach the
// caller as an RPC error, never a fabricated (zero-value-looking) response —
// same contract as DirSize's own error path.
func TestNodeServerDiagnoseProbeErrorSurfaces(t *testing.T) {
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore(),
		clustersvc.WithDiagnoseProbe(func(context.Context, string, bool) (diagnose.Snapshot, error) {
			return diagnose.Snapshot{}, errors.New("container not found")
		}))

	_, err := n.Diagnose(context.Background(), &clusterv1.DiagnoseReq{Id: "s1", IncludeContent: true})
	if err == nil {
		t.Fatal("Diagnose returned nil error for a failed probe — would be recorded as a clean diagnosis")
	}
	if status.Code(err) == codes.OK {
		t.Fatalf("err = %v is not a gRPC status error", err)
	}
}

// TestNodeServerDiagnoseTickingEntitiesGatedByTopEntities: diagnose.Content's
// contract — stated on the field itself (internal/diagnose/content.go) and
// restated on the wire message (cluster.v1.DiagnosticSnapshot.ticking_entities,
// three lines above where this used to be set) — is that ticking_entities is
// meaningful ONLY together with a non-empty top_entities. Both are 0/nil
// together whenever the entity census did not answer; TopEntities being empty
// IS the "not measured" signal for TickingEntities too, because the pair has
// no separate liveness bit.
//
// The producer ignored that and set the field on content.Measured() alone.
// Measured() is the WRONG gate here: a content block is Measured()==true as
// soon as EITHER census command answers, so a Paper server where `paper
// mobcaps` answered and `paper entity list` hit the truncation guard
// (execCensus's truncationRiskBytes) produces exactly this state — and the
// agent then puts a fabricated 0 on the wire under a "measured" banner.
//
// SnapshotToStore (internal/api/diagnostics.go) has the same gate and does
// catch it downstream today, which is why nothing reached an owner. That is
// one gate in one package standing between a fabricated zero and a customer;
// the invariant belongs at the producer too.
func TestNodeServerDiagnoseTickingEntitiesGatedByTopEntities(t *testing.T) {
	measuredAt := time.Unix(1_700_000_000, 0)
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore(),
		clustersvc.WithDiagnoseProbe(func(_ context.Context, id string, _ bool) (diagnose.Snapshot, error) {
			return diagnose.Snapshot{
				ServerID: id, NodeID: "eu-3", CoreType: "PAPER", MCVersion: "1.21.11",
				Content: diagnose.Content{
					// The mixed outcome: mobcaps answered, entity list did not.
					// This is precisely what ContentProbe.Measure returns in
					// that case (TestContentTickingEntitiesTracksTopEntities'
					// first subtest builds the same shape from real commands).
					Block:           diagnose.Block{MeasuredAt: measuredAt},
					MobCaps:         []diagnose.MobCap{{Category: "creature", Current: 1416, Cap: 205}},
					TickingEntities: 0,
					TopEntities:     nil,
				},
			}, nil
		}))

	resp, err := n.Diagnose(context.Background(), &clusterv1.DiagnoseReq{Id: "willowsmp", IncludeContent: true})
	if err != nil {
		t.Fatalf("Diagnose: %v", err)
	}
	if resp.ContentAbsent != "" {
		t.Fatalf("ContentAbsent = %q — the block DID measure something (mob caps); this test is about the half that didn't", resp.ContentAbsent)
	}
	if resp.TickingEntities != nil {
		t.Fatalf("TickingEntities = %v on the wire with top_entities empty — a fabricated zero under a measured banner", *resp.TickingEntities)
	}
	// The half that DID answer must still travel: gating the pair must not
	// cost the owner the measurement we actually took.
	if len(resp.MobCaps) != 1 || resp.MobCaps[0].Category != "creature" || resp.MobCaps[0].Current != 1416 {
		t.Fatalf("MobCaps = %+v, want the measured creature 1416/205 to survive the gate", resp.MobCaps)
	}
}
