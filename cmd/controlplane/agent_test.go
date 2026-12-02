package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/reflect/protoreflect"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

// ── fake ControlServiceClient ────────────────────────────────────────────────

// fakeControlClient implements clusterv1.ControlServiceClient for unit testing.
type fakeControlClient struct {
	authorizeErr  error // non-nil → AuthorizeWake returns this error
	authorizeResp *clusterv1.AuthorizeWakeResponse
}

func (f *fakeControlClient) AuthorizeWake(_ context.Context, _ *clusterv1.AuthorizeWakeRequest, _ ...grpc.CallOption) (*clusterv1.AuthorizeWakeResponse, error) {
	if f.authorizeErr != nil {
		return nil, f.authorizeErr
	}
	return f.authorizeResp, nil
}

func (f *fakeControlClient) Heartbeat(_ context.Context, _ *clusterv1.HeartbeatRequest, _ ...grpc.CallOption) (*clusterv1.HeartbeatResponse, error) {
	return &clusterv1.HeartbeatResponse{}, nil
}

func (f *fakeControlClient) ReportState(_ context.Context, _ *clusterv1.ReportStateRequest, _ ...grpc.CallOption) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

func (f *fakeControlClient) ReportStartError(_ context.Context, _ *clusterv1.ReportStartErrorRequest, _ ...grpc.CallOption) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

func (f *fakeControlClient) ReportInstallError(_ context.Context, _ *clusterv1.ReportInstallErrorRequest, _ ...grpc.CallOption) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

func (f *fakeControlClient) WatchServers(_ context.Context, _ *clusterv1.WatchServersRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[clusterv1.ServerSliceEvent], error) {
	return nil, nil
}

func (f *fakeControlClient) ReportStats(_ context.Context, _ *clusterv1.ReportStatsRequest, _ ...grpc.CallOption) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

func (f *fakeControlClient) GetRegionRoutes(_ context.Context, _ *clusterv1.RegionRoutesRequest, _ ...grpc.CallOption) (*clusterv1.RegionRoutesResponse, error) {
	return &clusterv1.RegionRoutesResponse{}, nil
}

// ── authorizeWakeGate tests ───────────────────────────────────────────────────

// TestAuthorizeWakeGate_FailClosed verifies that when the AuthorizeWake RPC
// returns an error (control node unreachable), the gate returns a non-nil error
// wrapping ErrAuthorizeWakeUnavailable — the wake is DENIED, not allowed.
func TestAuthorizeWakeGate_FailClosed(t *testing.T) {
	rpcErr := errors.New("connection refused")
	cli := &fakeControlClient{authorizeErr: rpcErr}

	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-abc")

	if err == nil {
		t.Fatal("expected non-nil error (fail closed), got nil — wake was allowed on RPC error")
	}
	if !errors.Is(err, lifecycle.ErrAuthorizeWakeUnavailable) {
		t.Errorf("expected error to wrap ErrAuthorizeWakeUnavailable; got: %v", err)
	}
}

// TestAuthorizeWakeGate_DeniedBalance verifies the balance→ErrInsufficientBalance mapping.
func TestAuthorizeWakeGate_DeniedBalance(t *testing.T) {
	cli := &fakeControlClient{
		authorizeResp: &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "balance"},
	}
	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-1")
	if !errors.Is(err, lifecycle.ErrInsufficientBalance) {
		t.Errorf("expected ErrInsufficientBalance; got %v", err)
	}
}

// TestAuthorizeWakeGate_DeniedEmail verifies the email→ErrEmailNotVerified mapping.
func TestAuthorizeWakeGate_DeniedEmail(t *testing.T) {
	cli := &fakeControlClient{
		authorizeResp: &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "email"},
	}
	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-2")
	if !errors.Is(err, lifecycle.ErrEmailNotVerified) {
		t.Errorf("expected ErrEmailNotVerified; got %v", err)
	}
}

// TestAuthorizeWakeGate_DeniedQuota verifies the quota→ErrOverQuota mapping.
func TestAuthorizeWakeGate_DeniedQuota(t *testing.T) {
	cli := &fakeControlClient{
		authorizeResp: &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "quota"},
	}
	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-3")
	if !errors.Is(err, lifecycle.ErrOverQuota) {
		t.Errorf("expected ErrOverQuota; got %v", err)
	}
}

// TestAuthorizeWakeGate_DeniedGrant verifies the grant→ErrFreeGrantExhausted mapping
// (Task 7: free-plan monthly awake grant used up).
func TestAuthorizeWakeGate_DeniedGrant(t *testing.T) {
	cli := &fakeControlClient{
		authorizeResp: &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "grant"},
	}
	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-5")
	if !errors.Is(err, lifecycle.ErrFreeGrantExhausted) {
		t.Errorf("expected ErrFreeGrantExhausted; got %v", err)
	}
}

// TestAuthorizeWakeGate_DeniedSpendCap verifies the spend_cap→ErrSpendCapReached
// mapping (spec 2026-07-07: monthly metered-spend cap reached).
func TestAuthorizeWakeGate_DeniedSpendCap(t *testing.T) {
	cli := &fakeControlClient{
		authorizeResp: &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "spend_cap"},
	}
	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-6")
	if !errors.Is(err, lifecycle.ErrSpendCapReached) {
		t.Errorf("expected ErrSpendCapReached; got %v", err)
	}
}

// TestAuthorizeWakeGate_DeniedFrozen verifies the frozen→ErrAccountFrozen
// mapping. Control has answered "frozen" since admin-ops slice 3; the agent
// turned it into an anonymous error, so a frozen account's join on an agent
// node could never reach the edge as a known refusal (B19).
func TestAuthorizeWakeGate_DeniedFrozen(t *testing.T) {
	cli := &fakeControlClient{
		authorizeResp: &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "frozen"},
	}
	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-7")
	if !errors.Is(err, lifecycle.ErrAccountFrozen) {
		t.Errorf("expected ErrAccountFrozen; got %v", err)
	}
}

// TestAuthorizeWakeGate_Allowed verifies that ok=true returns nil (wake allowed).
func TestAuthorizeWakeGate_Allowed(t *testing.T) {
	cli := &fakeControlClient{
		authorizeResp: &clusterv1.AuthorizeWakeResponse{Ok: true},
	}
	gate := authorizeWakeGate(cli)
	err := gate(context.Background(), "srv-4")
	if err != nil {
		t.Errorf("expected nil error for ok=true; got %v", err)
	}
}

// ── applyWatchEvent tests ─────────────────────────────────────────────────────

// TestApplyWatchEvent verifies the event-applier:
// PUT stores the spec, STATE applies the state, REMOVE evicts the entry.
func TestApplyWatchEvent(t *testing.T) {
	a := clustersvc.NewAgentStore()

	// PUT: store the spec under "s1"
	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind: clusterv1.ServerSliceEvent_PUT,
		Spec: &clusterv1.ServerSpec{Id: "s1", RamMb: 2048},
	})
	if _, ok := a.Spec("s1"); !ok {
		t.Fatal("PUT did not store spec")
	}

	// STATE: apply "running" to "s1"
	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind:     clusterv1.ServerSliceEvent_STATE,
		ServerId: "s1",
		State:    "running",
	})
	if r, _ := a.Get("s1"); r.State != lifecycle.StateRunning {
		t.Fatalf("STATE not applied: got %v", r.State)
	}

	// REMOVE: evict "s1"
	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind:     clusterv1.ServerSliceEvent_REMOVE,
		ServerId: "s1",
	})
	if _, ok := a.Spec("s1"); ok {
		t.Fatal("REMOVE did not evict")
	}
}

// TestApplyWatchEvent_PUTAppliesState verifies that a PUT event with a non-empty
// State field records the correct runtime state instead of defaulting to hibernated.
// Regression: on agent restart/reconnect, a running server arrives as PUT with
// State="running"; without this fix the reconciler would see db=hibernated,
// container=running and stop its own container as "rogue".
func TestApplyWatchEvent_PUTAppliesState(t *testing.T) {
	a := clustersvc.NewAgentStore()

	// PUT a new entry with State="running" — simulates initial snapshot on reconnect.
	applyWatchEvent(a, &clusterv1.ServerSliceEvent{
		Kind:  clusterv1.ServerSliceEvent_PUT,
		Spec:  &clusterv1.ServerSpec{Id: "s1", RamMb: 4096},
		State: "running",
	})

	r, ok := a.Get("s1")
	if !ok {
		t.Fatal("PUT did not store entry")
	}
	if r.State != lifecycle.StateRunning {
		t.Fatalf("PUT with State=%q: want StateRunning, got %v (self-rogue-kill regression)", "running", r.State)
	}
}

// ── agentModsLister tests ─────────────────────────────────────────────────────

func TestAgentModsListerReadsFromStore(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Hostname: "h", Container: "mc_s1",
		Mods: []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "geyser", Name: "Geyser"}}})
	l := agentModsLister{store: as}
	mods, err := l.ListServerMods(context.Background(), "s1")
	if err != nil || len(mods) != 1 || mods[0].ProjectID != "geyser" {
		t.Fatalf("mods=%+v err=%v", mods, err)
	}
	// unknown server → empty, no error.
	if m, err := l.ListServerMods(context.Background(), "missing"); err != nil || len(m) != 0 {
		t.Fatalf("missing: m=%+v err=%v", m, err)
	}
}

// ── composeAgentPreStart tests ────────────────────────────────────────────────

func TestComposeAgentPreStart(t *testing.T) {
	ctx := context.Background()
	// authz fails → ensure must NOT run, error propagates.
	ensureRan := false
	authzFail := func(context.Context, string) error { return errors.New("denied") }
	ensure := func(context.Context, string) error { ensureRan = true; return nil }
	if err := composeAgentPreStart(authzFail, ensure)(ctx, "s1"); err == nil {
		t.Fatal("want authz error")
	}
	if ensureRan {
		t.Fatal("ensure ran despite authz failure")
	}
	// authz passes → ensure runs; ensure failure propagates (fail-closed).
	authzOK := func(context.Context, string) error { return nil }
	ensureFail := func(context.Context, string) error { return errors.New("recreate failed") }
	if err := composeAgentPreStart(authzOK, ensureFail)(ctx, "s1"); err == nil {
		t.Fatal("want ensure error to propagate (fail-closed)")
	}
}

// ── crashReason tests ─────────────────────────────────────────────────────

// TestCrashReasonEmptyTail verifies that an empty tail (Logs failed or the
// container produced nothing) yields just the exit-code line, with no
// trailing newline.
func TestCrashReasonEmptyTail(t *testing.T) {
	got := crashReason(137, "")
	want := "crash: exit 137"
	if got != want {
		t.Fatalf("crashReason(137, \"\") = %q, want %q", got, want)
	}
}

// TestCrashReasonMidRuneCutIsValidUTF8 verifies that a truncation whose byte
// cut point lands in the middle of a multi-byte rune still yields a valid
// UTF-8 string — Reason is a proto3 string, and protobuf's marshaler rejects
// invalid UTF-8, which would fail the entire ReportState call before it
// reaches the wire. Minecraft logs routinely carry multi-byte content
// (colour codes, unicode player names).
func TestCrashReasonMidRuneCutIsValidUTF8(t *testing.T) {
	// crashReason keeps the END of an over-cap tail (tail[len(tail)-cap:]),
	// so the cut point is measured as "drop this many bytes off the FRONT".
	// Put the multi-byte run at the front, not the back: the drop amount
	// here (56 bytes; see below) is not a multiple of 3, so slicing that
	// many bytes off the front of a run of 3-byte runes lands mid-rune.
	rune3 := "★" // U+2605, 3 bytes in UTF-8
	pad := strings.Repeat("x", crashReasonMaxTailBytes-4)
	tail := strings.Repeat(rune3, 20) + pad // END-anchored cap lands mid-rune inside the LEADING run of stars

	got := crashReason(1, tail)
	if !utf8.ValidString(got) {
		t.Fatalf("crashReason produced invalid UTF-8: %q", got)
	}
}

// TestCrashReasonKeepsEndOfTail verifies that a tail longer than the cap
// keeps the END of the tail, not the start — the death is in the final
// lines (dockerEngine.Logs already keeps the tail of the raw log for the
// same reason; this must not throw that away a second time by truncating
// from the wrong end).
func TestCrashReasonKeepsEndOfTail(t *testing.T) {
	head := strings.Repeat("A", crashReasonMaxTailBytes) // would fill the whole cap by itself
	tail := head + "\nEXCEPTION: OutOfMemoryError: Java heap space"

	got := crashReason(1, tail)
	if strings.Contains(got, "OutOfMemoryError") == false {
		t.Fatalf("crashReason dropped the tail end (the actual crash evidence): %q", got)
	}
	if strings.Contains(got, strings.Repeat("A", crashReasonMaxTailBytes)) {
		t.Fatalf("crashReason kept the full head instead of truncating to the end: %q", got)
	}
}

// toWireTPSSource must map every collector-side TPSSource onto the matching
// wire enum by name (an explicit switch), not by numeric identity — the two
// enums happen to share ordinals today, but nothing enforces that they always
// will, and a cast would silently mislabel a sample the moment they diverge.
func TestToWireTPSSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   serverstats.TPSSource
		want clusterv1.TPSSource
	}{
		{"unspecified", serverstats.TPSSourceUnspecified, clusterv1.TPSSource_TPS_SOURCE_UNSPECIFIED},
		{"core", serverstats.TPSSourceCore, clusterv1.TPSSource_TPS_SOURCE_CORE},
		{"measured", serverstats.TPSSourceMeasured, clusterv1.TPSSource_TPS_SOURCE_MEASURED},
	} {
		if got := toWireTPSSource(tc.in); got != tc.want {
			t.Errorf("%s: toWireTPSSource(%v) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestToWireStatsSampleCarriesEveryField checks TWO things about the agent
// node's Sample -> wire conversion, and it needs both:
//
//   - COMPLETENESS, by reflection: no field of the produced StatsSample is
//     left at its proto3 zero. This is what catches an assignment being
//     deleted, and — unlike a hand-written list of expectations — it also
//     catches a field being ADDED to cluster.StatsSample and never wired up.
//   - CORRECTNESS, by value: every field equals the source field it is
//     supposed to come from, so a copy/paste of the wrong source (the
//     `Players: int32(s.TickCount)` shape) fails too. An earlier version of
//     this test claimed to do this in a comment while only checking three
//     fields by hand; a promise a test does not keep is worse than no
//     promise, because the next reader trusts it.
//
// Why it matters that both are here: this conversion only runs on agent
// nodes, whose samples exist solely in a live multi-node deployment. Deleting
// `TickCount: s.TickCount` compiled cleanly, left every other test green, and
// silently removed measured TPS from most of the fleet while the control
// node's own servers stayed perfect.
//
// The one thing neither half can catch is a swap AMONG the three booleans
// (tick_live / tick_count_live / players_live). All three must be true for
// the completeness half to mean anything, and once they are all true they are
// indistinguishable by value. Stated rather than papered over.
func TestToWireStatsSampleCarriesEveryField(t *testing.T) {
	// Every NUMERIC field a different number, so no swap between two of them
	// can pass the value check by coincidence — note players is 12, not the
	// 20 it would naturally be next to a target rate of 20.
	src := serverstats.Sample{
		TPS:           17.55,
		MSPT:          48.9,
		Players:       12,
		At:            time.Unix(1_785_000_060, 0),
		CPUPercent:    73.5,
		MemUsedMB:     13500,
		MemLimitMB:    16384,
		TickLive:      true,
		TPSSource:     serverstats.TPSSourceMeasured,
		TargetTPS:     20,
		MSPTp95:       51.7,
		TickStatus:    "lagging",
		HeapUsedMB:    4096,
		HeapMaxMB:     12800,
		TickCount:     841762,
		TickCountLive: true,
		PlayersLive:   true,
	}

	got := toWireStatsSample("s1", src)

	// Keyed by proto field name. Every entry is "which source value this wire
	// field must equal" — written out rather than derived, because deriving it
	// from the same struct the code reads would test nothing.
	want := map[string]any{
		"server_id":       "s1",
		"tps":             src.TPS,
		"mspt":            src.MSPT,
		"players":         int32(src.Players),
		"at_unix":         src.At.Unix(),
		"cpu_percent":     src.CPUPercent,
		"mem_used_mb":     src.MemUsedMB,
		"mem_limit_mb":    src.MemLimitMB,
		"tick_live":       src.TickLive,
		"heap_used_mb":    src.HeapUsedMB,
		"heap_max_mb":     src.HeapMaxMB,
		"target_tps":      src.TargetTPS,
		"mspt_p95":        src.MSPTp95,
		"tick_status":     src.TickStatus,
		"tps_source":      protoreflect.EnumNumber(clusterv1.TPSSource_TPS_SOURCE_MEASURED),
		"tick_count":      src.TickCount,
		"tick_count_live": src.TickCountLive,
		"players_live":    src.PlayersLive,
	}

	m := got.ProtoReflect()
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		name := string(f.Name())

		// Completeness: an unset field is one an agent node stopped reporting.
		if !m.Has(f) {
			t.Errorf("%s is at its proto3 zero — an agent node would silently stop reporting it", name)
			continue
		}
		// Completeness of the EXPECTATIONS, so this table cannot go stale: a
		// field added to StatsSample and wired up, but not listed here, would
		// otherwise pass unchecked.
		exp, ok := want[name]
		if !ok {
			t.Errorf("%s has no expected value in this test — add one; a new wire field must be asserted, not just non-zero", name)
			continue
		}
		if gotVal := m.Get(f).Interface(); gotVal != exp {
			t.Errorf("%s = %v (%T), want %v (%T) — check which source field this reads", name, gotVal, gotVal, exp, exp)
		}
	}
}
