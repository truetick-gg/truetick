package cluster

import (
	"context"
	"errors"
	"testing"
	"time"

	"mchost/internal/diagnose"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// TestLocalNodeDiagnoseUnconfigured: with no prober wired the node must
// ERROR, not answer an empty snapshot. An empty snapshot would be stored as
// a diagnosis showing no throttling — an alibi from a measurement never
// taken. Exactly the shape of TestLocalNodeDirSizeUnconfigured.
func TestLocalNodeDiagnoseUnconfigured(t *testing.T) {
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if _, err := n.Diagnose(context.Background(), "s1", true); err == nil {
		t.Fatal("unconfigured local node returned nil error — a missing prober must never look like a clean diagnosis")
	}
}

// TestLocalNodeDiagnoseUsesInjectedProbe: the local node measures through the
// injected closure (in prod: diagnose.PlatformProbe/ContentProbe wired up
// with this node's container-stats/GC/heap/RCON readers), mirroring
// TestLocalNodeDirSizeUsesInjectedMeasurer.
func TestLocalNodeDiagnoseUsesInjectedProbe(t *testing.T) {
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	var gotID string
	var gotIncludeContent bool
	want := diagnose.Snapshot{
		ServerID: "s1", NodeID: "na-1", CoreType: "PAPER", MCVersion: "1.21.11",
		Platform: diagnose.Platform{Block: diagnose.Block{MeasuredAt: time.Unix(1000, 0)}},
	}
	n.SetDiagnoseProbe(func(_ context.Context, id string, includeContent bool) (diagnose.Snapshot, error) {
		gotID = id
		gotIncludeContent = includeContent
		return want, nil
	})

	got, err := n.Diagnose(context.Background(), "s1", true)
	if err != nil {
		t.Fatalf("Diagnose: %v", err)
	}
	if gotID != "s1" {
		t.Fatalf("prober got id %q, want s1", gotID)
	}
	if !gotIncludeContent {
		t.Fatal("prober did not receive includeContent=true")
	}
	if got.NodeID != want.NodeID || got.CoreType != want.CoreType {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// diagnoseNodeServer answers Diagnose with a canned response and records the
// request it saw — dirSizeNodeServer's sibling for the new RPC.
type diagnoseNodeServer struct {
	clusterv1.UnimplementedNodeServiceServer
	resp  *clusterv1.DiagnosticSnapshot
	gotID string
	gotIC bool
}

func (f *diagnoseNodeServer) Diagnose(_ context.Context, req *clusterv1.DiagnoseReq) (*clusterv1.DiagnosticSnapshot, error) {
	f.gotID = req.Id
	f.gotIC = req.IncludeContent
	return f.resp, nil
}

// dialDiagnoseFake stands up srv over bufconn and returns what remoteNode.
// Diagnose maps its response to.
func dialDiagnoseFake(t *testing.T, srv *diagnoseNodeServer) diagnose.Snapshot {
	t.Helper()
	cli := newBufconnServerFor(t, srv)
	rn := NewRemoteNode(cli)
	got, err := rn.Diagnose(context.Background(), "s1", true)
	if err != nil {
		t.Fatalf("Diagnose: %v", err)
	}
	return got
}

// TestRemoteNodeDiagnoseKeepsAbsenceAbsent: an absent measurement must
// survive the wire as absent. If optional collapses to 0 anywhere, the panel
// shows a fabricated "0% throttled" for a server we never measured.
func TestRemoteNodeDiagnoseKeepsAbsenceAbsent(t *testing.T) {
	srv := &diagnoseNodeServer{resp: &clusterv1.DiagnosticSnapshot{
		NodeId: "eu-3", CoreType: "PAPER", McVersion: "1.21.11",
		PlatformAbsent: "node did not answer",
	}}
	got := dialDiagnoseFake(t, srv)
	if got.Platform.Measured() {
		t.Fatal("absent platform block arrived as measured")
	}
	if _, ok := got.Platform.ThrottledPct(); ok {
		t.Fatal("absent throttling arrived as a number")
	}
}

// TestRemoteNodeDiagnoseSetsServerID: mapDiagnostic must stamp ServerID from
// the id the caller asked for — the wire DiagnosticSnapshot carries no
// server-id field at all (this is a remote-node response), so ServerID has
// no other honest source. Before lag-diagnostics Task 10b (ruling R29) this
// came back "" for every remote-node server, and two independent call sites
// (internal/api/diagnostics.go and internal/diagnose/auto.go) had to notice
// the gap and stamp it themselves — the same defect, patched twice instead
// of closed once at the root.
func TestRemoteNodeDiagnoseSetsServerID(t *testing.T) {
	srv := &diagnoseNodeServer{resp: &clusterv1.DiagnosticSnapshot{
		NodeId: "eu-3", CoreType: "PAPER", McVersion: "1.21.11",
	}}
	got := dialDiagnoseFake(t, srv)
	if got.ServerID != "s1" {
		t.Fatalf("ServerID = %q, want s1 (dialDiagnoseFake calls Diagnose with id s1)", got.ServerID)
	}
}

// TestRemoteNodeDiagnoseCarriesMeasuredPlatform: the mirror-image case —
// a measured block's fields must reach the caller as real numbers, not
// silently dropped alongside the absent path above.
//
// Every field round-trips exactly, GCWallPct/Heap included: mapDiagnostic
// (Task 8b, ruling R21) reconstructs Platform through
// diagnose.NewMeasuredPlatform, the one sanctioned way for this package to
// set the private gcOk/heapOk gates GCWallPct/Heap read.
//
// Before R21 this test asserted the OPPOSITE — ok=false even though the
// wire carried real values — because mapDiagnostic built a bare Platform{}
// struct literal and had no way to reach those unexported bits from outside
// internal/diagnose. That was a real completeness gap for every remote-node
// server's GC/heap reading (task-8-report.md's "KNOWN LIMITATION"), not a
// requirement this test should have locked in — R21's review sanctioned
// flipping these assertions once diagnose.NewMeasuredPlatform closed the gap
// (internal/diagnose's "additive constructor only" carve-out, task-8b-brief.md).
func TestRemoteNodeDiagnoseCarriesMeasuredPlatform(t *testing.T) {
	throttled := 12.5
	gcWall := 3.25
	heapUsed := uint64(512 * 1024 * 1024)
	heapMax := uint64(2048 * 1024 * 1024)
	quotaCores := 6.5
	ticking := int32(2871)
	srv := &diagnoseNodeServer{resp: &clusterv1.DiagnosticSnapshot{
		NodeId: "eu-3", CoreType: "PAPER", McVersion: "1.21.11",
		ThrottledPct:  &throttled,
		GcWallPct:     &gcWall,
		HeapUsedBytes: &heapUsed,
		HeapMaxBytes:  &heapMax,
		CpuQuotaCores: &quotaCores,
		WindowSeconds: 10,
		// content_absent left empty; TopEntities non-empty per the pairing
		// invariant Content documents.
		TickingEntities: &ticking,
		MobCaps:         []*clusterv1.MobCap{{Category: "monster", Current: 70, Cap: 70}},
		TopEntities:     []*clusterv1.EntityCount{{Type: "minecraft:cow", Count: 1400}},
	}}
	got := dialDiagnoseFake(t, srv)

	if !got.Platform.Measured() {
		t.Fatal("measured platform block arrived as absent")
	}
	if pct, ok := got.Platform.ThrottledPct(); !ok || pct != throttled {
		t.Fatalf("ThrottledPct = (%v, %v), want (%v, true)", pct, ok, throttled)
	}
	// R21: GCWallPct/Heap now round-trip for real — mapDiagnostic sets the
	// private gcOk/heapOk gates through diagnose.NewMeasuredPlatform, so a
	// wire response carrying real values must read back as ok=true with the
	// exact numbers, not just have its raw fields preserved behind a closed
	// gate (the pre-R21 behavior this test used to assert).
	pct, ok := got.Platform.GCWallPct()
	if !ok {
		t.Fatal("GCWallPct ok = false, want true — the wire carried a real gc_wall_pct")
	}
	if pct != gcWall {
		t.Fatalf("GCWallPct = %v, want %v", pct, gcWall)
	}
	if got.Platform.GCSeconds != gcWall/100*10 {
		t.Fatalf("GCSeconds = %v, want the raw value preserved", got.Platform.GCSeconds)
	}
	used, max, ok := got.Platform.Heap()
	if !ok {
		t.Fatal("Heap ok = false, want true — the wire carried real heap_used_bytes/heap_max_bytes")
	}
	if used != heapUsed || max != heapMax {
		t.Fatalf("Heap = (%d, %d), want (%d, %d)", used, max, heapUsed, heapMax)
	}
	// R23 (Task 8c): CPUQuotaCores now has a wire representation and
	// round-trips like every other measured field — before this fix,
	// mapDiagnostic reconstructed it as 0 unconditionally, indistinguishable
	// from "measured, zero cores" on every remote-node server.
	if got.Platform.CPUQuotaCores != quotaCores {
		t.Fatalf("CPUQuotaCores = %v, want %v", got.Platform.CPUQuotaCores, quotaCores)
	}
	if !got.Content.Measured() {
		t.Fatal("measured content block arrived as absent")
	}
	if got.Content.TickingEntities != int(ticking) {
		t.Fatalf("TickingEntities = %d, want %d", got.Content.TickingEntities, ticking)
	}
	if len(got.Content.MobCaps) != 1 || got.Content.MobCaps[0].Category != "monster" {
		t.Fatalf("MobCaps = %+v", got.Content.MobCaps)
	}
	if len(got.Content.TopEntities) != 1 || got.Content.TopEntities[0].Type != "minecraft:cow" {
		t.Fatalf("TopEntities = %+v", got.Content.TopEntities)
	}
}

// TestRemoteNodeDiagnoseMissingCPUQuotaCoresDefaultsToZero: an agent old
// enough to predate R23 (Task 8c) never sets cpu_quota_cores on the wire at
// all — a nil *float64, not a zero one. CPUQuotaCores carries no ok-gate
// (NewMeasuredPlatform's doc comment), so there is no way to represent
// "unknown" for this specific field; mapDiagnostic's only honest option for
// an absent optional is 0, matching how every other optional proto field in
// this message already degrades against an older peer. This test exists so
// that choice is explicit and pinned, not an accident of "whatever the zero
// value happens to be."
func TestRemoteNodeDiagnoseMissingCPUQuotaCoresDefaultsToZero(t *testing.T) {
	throttled := 12.5
	srv := &diagnoseNodeServer{resp: &clusterv1.DiagnosticSnapshot{
		NodeId: "eu-3", CoreType: "PAPER", McVersion: "1.21.11",
		ThrottledPct:  &throttled,
		WindowSeconds: 10,
		// CpuQuotaCores deliberately left nil — simulates an agent built
		// before this field existed.
	}}
	got := dialDiagnoseFake(t, srv)
	if !got.Platform.Measured() {
		t.Fatal("measured platform block arrived as absent")
	}
	if got.Platform.CPUQuotaCores != 0 {
		t.Fatalf("CPUQuotaCores = %v, want 0 for a response with no cpu_quota_cores field", got.Platform.CPUQuotaCores)
	}
}

// TestRemoteNodeDiagnoseSendsIncludeContent: the wire request must actually
// carry the caller's includeContent choice — otherwise a caller that asked
// for the platform-only fast path would pay for (or receive) the RCON census
// anyway.
func TestRemoteNodeDiagnoseSendsIncludeContent(t *testing.T) {
	srv := &diagnoseNodeServer{resp: &clusterv1.DiagnosticSnapshot{PlatformAbsent: "x", ContentAbsent: "x"}}
	cli := newBufconnServerFor(t, srv)
	rn := NewRemoteNode(cli)
	if _, err := rn.Diagnose(context.Background(), "s1", false); err != nil {
		t.Fatalf("Diagnose: %v", err)
	}
	if srv.gotID != "s1" {
		t.Fatalf("agent got id %q, want s1", srv.gotID)
	}
	if srv.gotIC {
		t.Fatal("includeContent=false on the call arrived as true on the wire")
	}
}

// TestRemoteNodeDiagnoseUnimplemented: an agent too old to serve Diagnose
// returns an error, which the caller must treat as "unknown" — never as a
// clean diagnosis.
func TestRemoteNodeDiagnoseUnimplemented(t *testing.T) {
	cli := newBufconnServerFor(t, &clusterv1.UnimplementedNodeServiceServer{})
	rn := NewRemoteNode(cli)
	if _, err := rn.Diagnose(context.Background(), "s1", true); err == nil {
		t.Fatal("old agent (Unimplemented) returned nil error — would be recorded as a clean diagnosis")
	}
}

// TestRouterDiagnoseRoutesToOwningNode is the regression this whole change
// exists for (same shape as TestRouterDirSizeRoutesToOwningNode): before
// this routing existed, a diagnosis attempted on the wrong node would either
// error uselessly or, worse, measure the wrong box's own platform.
func TestRouterDiagnoseRoutesToOwningNode(t *testing.T) {
	naNode := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	euNode := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	naNode.SetDiagnoseProbe(func(context.Context, string, bool) (diagnose.Snapshot, error) {
		return diagnose.Snapshot{}, errors.New("wrong node asked")
	})
	euNode.SetDiagnoseProbe(func(_ context.Context, id string, _ bool) (diagnose.Snapshot, error) {
		if id != "srv-eu" {
			return diagnose.Snapshot{}, errors.New("unexpected id")
		}
		return diagnose.Snapshot{ServerID: "srv-eu", NodeID: "eu-1"}, nil
	})

	r := NewRouter(
		func(id string) (string, bool) {
			if id == "srv-eu" {
				return "eu-1", true
			}
			return "na-1", true
		},
		emptySpecOf,
		map[string]NodeClient{"na-1": naNode, "eu-1": euNode},
	)

	got, err := r.Diagnose(context.Background(), "srv-eu")
	if err != nil {
		t.Fatalf("Diagnose srv-eu: %v", err)
	}
	if got.NodeID != "eu-1" {
		t.Fatalf("got node %q, want eu-1 — measured on the OWNING node", got.NodeID)
	}
}

// TestRouterDiagnoseUnknownNode: a server whose node has no client must
// error, so the caller records nothing.
func TestRouterDiagnoseUnknownNode(t *testing.T) {
	r := NewRouter(
		func(string) (string, bool) { return "ghost-1", true },
		emptySpecOf,
		map[string]NodeClient{},
	)
	if _, err := r.Diagnose(context.Background(), "s1"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}
