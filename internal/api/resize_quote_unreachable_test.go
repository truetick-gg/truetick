package api

import (
	"testing"

	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// api-02. CapacityForNode's ok=false is "no reading" — the node is down by
// liveness, not wired, or did not answer within cluster.CapacityTimeout
// (B21) — not "full". GetResizeQuote kept only whether resizeAdmission
// passed, so an unreachable node came back allowed=true, fits=false, which
// the panel renders as "This node can't fit that size right now": the false
// at-capacity claim B21 removed from GetServerCapacity and ListRegions. The
// quote now carries the refusal ResizeServerRam itself would give, and still
// prices the size, like every denied quote.
func TestGetResizeQuoteUnreachableNodeIsNotCantFit(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: false}
	svc := ownerResizeSvc(fc, fr, nil, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.Allowed || q.Fits {
		t.Fatalf("quote = %+v, want allowed=false (no reading), not allowed=true fits=false (\"can't fit\")", q)
	}
	_, applyErr := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if applyErr == nil {
		t.Fatal("ResizeServerRam went through on a node with no capacity reading")
	}
	if want := status.Convert(applyErr).Message(); q.Reason != want {
		t.Errorf("reason = %q, want ResizeServerRam's own refusal %q", q.Reason, want)
	}
	if q.HourlyMicros != 96_000 || q.DailyMicros != 800_000 {
		t.Errorf("a denied quote still prices the size: hourly %d daily %d, want 96000 / 800000", q.HourlyMicros, q.DailyMicros)
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("the refused apply wrote ram %d", fc.m["s1"].RamMB)
	}
}

// One quote asks the node once. Each ask of an unreachable agent waits up to
// cluster.CapacityTimeout, and the quote used to ask twice — once for the
// CPU fallback, once more inside resizeAdmission.
func TestGetResizeQuoteAsksTheNodeOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		snap lifecycle.CapacitySnapshot
		ok   bool
	}{
		{"fits", generousSnapshot(), true},
		{"does not fit", lifecycle.CapacitySnapshot{RAMUsableMB: 8192, RAMUsedMB: 6144, CoresUsable: 8}, true},
		{"unreachable", lifecycle.CapacitySnapshot{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
			fr := &fakeRouter{capacitySnapshot: tc.snap, capacityOK: tc.ok}
			svc := ownerResizeSvc(fc, fr, nil, quoteTiers(), nil, nil, nil)
			if _, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192}); err != nil {
				t.Fatalf("GetResizeQuote: %v", err)
			}
			if n := fr.capacityCalls.Load(); n != 1 {
				t.Errorf("CapacityForNode asked %d times, want 1", n)
			}
		})
	}
}
