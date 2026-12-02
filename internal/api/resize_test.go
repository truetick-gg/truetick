package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var resizeNoon = time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)

// ownerResizeSvc: resizeSvc + billing rates + fixed clock + a fakeBilling the
// tests can seed flat-day events into. Owner of s1 is "a1" (baseResizeServer).
func ownerResizeSvc(fc *fakeCache, fr *fakeRouter, fb *fakeBilling, tiers lifecycle.CPUTiers, ao AdminOpsStore, ff ForensicsStore, as AuditStore) *Service {
	svc := resizeSvc(fc, fr, tiers, ao, ff, as)
	if fb != nil {
		svc.billing = fb
	}
	svc.SetBillingRates(12_000, 3_000_000)
	svc.now = func() time.Time { return resizeNoon }
	return svc
}

func TestResizeServerRamForeignAccountIsNotFound(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

	_, err := svc.ResizeServerRam(ownerCtx("someone-else"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound (masked existence)", status.Code(err))
	}
	if fc.m["s1"].RamMB != 4096 || len(fc.resizeCharges) != 0 || len(fr.restartCalls) != 0 {
		t.Errorf("foreign caller caused writes")
	}
}

func TestResizeServerRamCeiling(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

	// fakeAdmin's default AccountMaxRam is 16384.
	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 24576})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "RAM limit for your account") {
		t.Fatalf("err = %v, want ceiling FailedPrecondition", err)
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("ceiling refusal still wrote ram")
	}
}

func TestResizeServerRamModdedFloor(t *testing.T) {
	srv := baseResizeServer()
	srv.Type = "FORGE"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 2048})
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), "modded servers need at least 4096") {
		t.Fatalf("err = %v, want modded-floor InvalidArgument", err)
	}
}

func TestResizeServerRamMeteredRunningHappy(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}} // metered, running
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ff := &fakeForensics{}
	as := &fakeAuditStore{}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, ff, as)

	got, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
	if got.RamMb != 8192 || fc.m["s1"].RamMB != 8192 {
		t.Errorf("ram not applied: pb=%d cache=%d", got.RamMb, fc.m["s1"].RamMB)
	}
	if len(fc.resizeCharges) != 1 || fc.resizeCharges[0].micros != 0 || fc.resizeCharges[0].eventID != "" {
		t.Errorf("metered resize must not charge: %+v", fc.resizeCharges)
	}
	if len(fr.restartCalls) != 1 || fr.restartCalls[0] != "s1" {
		t.Errorf("restart calls = %v, want one for s1", fr.restartCalls)
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "settings.resize" || as.inserted[0].Detail != "4096→8192 MB" {
		t.Errorf("audit = %+v", as.inserted)
	}
	if len(ff.recorded) != 1 || ff.recorded[0].Kind != "owner.resize" {
		t.Errorf("ops event = %+v", ff.recorded)
	}
}

func TestResizeServerRamFlatUpsizeChargedToday(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, nil)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
	if len(fc.resizeCharges) != 1 {
		t.Fatalf("resizeCharges = %+v, want 1", fc.resizeCharges)
	}
	c := fc.resizeCharges[0]
	// diff(4096→8192)@$3 = 400000 µ$/day; noon → half = 200000.
	if c.micros != 200_000 {
		t.Errorf("proration = %d, want 200000", c.micros)
	}
	if !strings.HasPrefix(c.eventID, "flat-resize:s1:") {
		t.Errorf("eventID = %q", c.eventID)
	}
	if !strings.Contains(c.note, "4096→8192 MB") {
		t.Errorf("note = %q, want sizes", c.note)
	}
}

// TestResizeServerRamFlatSequentialUpsizesSameSecondBothCharge is the final
// whole-branch review Finding 1: the eventID used to be
// "flat-resize:<id>:<unix-second>" with no transition in it, so two DIFFERENT
// upsizes landing in the same UTC second (2→4 then 4→32 back-to-back via
// API/CLI) collided on dedup — the second charge was silently skipped while
// the resize still applied (the exact ADR-0045 abuse class, repeatable
// daily). The fixed clock (resizeNoon) makes both calls land in the same
// second by construction; both charges must land with distinct eventIDs and
// the correct proration for each transition.
func TestResizeServerRamFlatSequentialUpsizesSameSecondBothCharge(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, nil)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("first resize (4096->8192): %v", err)
	}
	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 16384}); err != nil {
		t.Fatalf("second resize (8192->16384): %v", err)
	}

	if len(fc.resizeCharges) != 2 {
		t.Fatalf("resizeCharges = %+v, want 2 (both distinct transitions charged)", fc.resizeCharges)
	}
	first, second := fc.resizeCharges[0], fc.resizeCharges[1]
	// diff(4096→8192)@$3 = 400000 µ$/day; noon → half = 200000.
	if first.micros != 200_000 {
		t.Errorf("first proration = %d, want 200000", first.micros)
	}
	// diff(8192→16384)@$3 = 800000 µ$/day; noon → half = 400000.
	if second.micros != 400_000 {
		t.Errorf("second proration = %d, want 400000", second.micros)
	}
	if first.eventID == second.eventID {
		t.Fatalf("eventIDs collided: %q == %q — second charge would dedup away", first.eventID, second.eventID)
	}
	if !strings.Contains(first.eventID, "4096-8192") {
		t.Errorf("first eventID = %q, want the 4096-8192 transition in it", first.eventID)
	}
	if !strings.Contains(second.eventID, "8192-16384") {
		t.Errorf("second eventID = %q, want the 8192-16384 transition in it", second.eventID)
	}
	if fc.m["s1"].RamMB != 16384 {
		t.Errorf("final RamMB = %d, want 16384", fc.m["s1"].RamMB)
	}
}

// TestResizeServerRamPriceChangedRefused is the final whole-branch review
// Finding 2: a quote fetched before today's flat-day charge lands shows
// proration 0; applying it after the charge lands would silently bill up to
// the full daily diff. The panel now sends back the proration it quoted
// (expected_proration_micros); a computed price HIGHER than that is refused
// before any write, with the honest current price in the message.
func TestResizeServerRamPriceChangedRefused(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, nil)

	expected := int64(0) // the quote the owner saw, before today's flat-day charge landed
	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{
		Id: "s1", RamMb: 8192, ExpectedProrationMicros: &expected,
	})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "price changed") {
		t.Fatalf("err = %v, want price-changed FailedPrecondition", err)
	}
	if !strings.Contains(status.Convert(err).Message(), "$0.20") {
		t.Errorf("message must carry the current honest price: %v", err)
	}
	if fc.m["s1"].RamMB != 4096 || len(fc.resizeCharges) != 0 || len(fr.restartCalls) != 0 {
		t.Errorf("price-changed refusal still had side effects")
	}
}

// TestResizeServerRamPriceMatchesExpectedSucceeds is the companion happy
// path: the computed proration equals what the panel quoted, so the resize
// proceeds and charges normally.
func TestResizeServerRamPriceMatchesExpectedSucceeds(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, nil)

	expected := int64(200_000) // matches the noon proration for 4096->8192
	got, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{
		Id: "s1", RamMb: 8192, ExpectedProrationMicros: &expected,
	})
	if err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
	if got.RamMb != 8192 || fc.m["s1"].RamMB != 8192 {
		t.Errorf("ram not applied: pb=%d cache=%d", got.RamMb, fc.m["s1"].RamMB)
	}
	if len(fc.resizeCharges) != 1 || fc.resizeCharges[0].micros != 200_000 {
		t.Errorf("resizeCharges = %+v, want one charge of 200000", fc.resizeCharges)
	}
}

// TestResizeServerRamChargedThenRestartFailedPinsWrittenState is the final
// whole-branch review Finding 9: the ram write and the flat-day proration
// charge are committed by ResizeServerWithCharge BEFORE Restart ever runs,
// so a restart failure must surface as Internal ("ram updated but restart
// failed") while the ram IS already written and the charge IS already
// recorded — nothing rolls back. This pins that intentional (if imperfect)
// state rather than leaving the branch untested.
func TestResizeServerRamChargedThenRestartFailedPinsWrittenState(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat" // running, flat — see baseResizeServer
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true, restartErr: errors.New("docker restart timed out")}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, nil)

	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.Internal || !strings.Contains(status.Convert(err).Message(), "ram updated but restart failed") {
		t.Fatalf("err = %v, want Internal \"ram updated but restart failed\"", err)
	}
	// The write and the charge are committed BEFORE Restart runs — a
	// restart failure does not undo either.
	if fc.m["s1"].RamMB != 8192 {
		t.Errorf("RamMB = %d, want 8192 (ram write committed before restart)", fc.m["s1"].RamMB)
	}
	if len(fc.resizeCharges) != 1 || fc.resizeCharges[0].micros != 200_000 {
		t.Errorf("resizeCharges = %+v, want one 200000 charge recorded before restart", fc.resizeCharges)
	}
	if len(fr.restartCalls) != 1 || fr.restartCalls[0] != "s1" {
		t.Errorf("restartCalls = %v, want exactly one attempted call for s1", fr.restartCalls)
	}
}

func TestResizeServerRamFlatUpsizeNotChargedTodaySkipsProration(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	srv.State = "hibernated"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{} // no flat-day event today
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, nil)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
	if fc.resizeCharges[0].micros != 0 {
		t.Errorf("proration without a flat-day charge: %d", fc.resizeCharges[0].micros)
	}
	if len(fr.restartCalls) != 0 {
		t.Errorf("hibernated server restarted: %v (applies on wake)", fr.restartCalls)
	}
}

func TestResizeServerRamFlatDownsizeNoCharge(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	srv.RamMB = 8192
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, nil)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 4096}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
	if fc.resizeCharges[0].micros != 0 {
		t.Errorf("downsize charged %d, want 0 (no refunds either)", fc.resizeCharges[0].micros)
	}
}

func TestResizeServerRamInsufficientBalance(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	low := int64(100_000) // < the 200000 noon proration
	fc.balanceMicros = &low
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	as := &fakeAuditStore{}
	svc := ownerResizeSvc(fc, fr, fb, nil, nil, nil, as)

	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "insufficient balance") {
		t.Fatalf("err = %v, want insufficient-balance FailedPrecondition", err)
	}
	if !strings.Contains(status.Convert(err).Message(), "$0.20") {
		t.Errorf("message must carry the exact amount: %v", err)
	}
	if fc.m["s1"].RamMB != 4096 || len(fr.restartCalls) != 0 || len(as.inserted) != 0 {
		t.Errorf("refused resize still had side effects")
	}
}

func TestResizeServerRamNoOpEqualSize(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

	got, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 4096})
	if err != nil || got.RamMb != 4096 {
		t.Fatalf("no-op: %v %v", got, err)
	}
	if len(fc.resizeCharges) != 0 || len(fr.restartCalls) != 0 {
		t.Errorf("no-op caused writes")
	}
}

func TestResizeServerRamCapacityRefusal(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: lifecycle.CapacitySnapshot{RAMUsableMB: 8192, RAMUsedMB: 6144, CoresUsable: 8, CoresUsed: 0}, capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

	// running s1 reserves its own 4096: free = 8192-6144+4096 = 6144 < 8192.
	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "does not fit on node") {
		t.Fatalf("err = %v, want capacity FailedPrecondition", err)
	}
}

// TestResizeServerRamFreePlanRefused verifies the shared resizeStateGate's
// free-tier refusal is reached (and honored) via the owner path: free servers
// are fixed at 2048 MB, so any resize request — up or down — is refused
// before any write.
func TestResizeServerRamFreePlanRefused(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "free"
	srv.RamMB = 2048
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 4096})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "free servers are fixed at 2048 MB") {
		t.Fatalf("err = %v, want free-plan FailedPrecondition", err)
	}
	if fc.m["s1"].RamMB != 2048 || len(fc.resizeCharges) != 0 || len(fr.restartCalls) != 0 {
		t.Errorf("free-plan refusal still had side effects")
	}
}

// TestResizeServerRamMidTransitionRefused mirrors the admin path's
// mid-transition refusal (admin_resize_test.go): a starting/stopping server
// must be refused outright, before the capacity check, with no write and no
// restart — otherwise the DB/UI would show a size nothing running matches.
func TestResizeServerRamMidTransitionRefused(t *testing.T) {
	for _, state := range []string{"starting", "stopping"} {
		srv := baseResizeServer()
		srv.State = state
		fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
		fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
		svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

		_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("state=%q: code = %v, want FailedPrecondition", state, status.Code(err))
		}
		if fc.m["s1"].RamMB != 4096 {
			t.Errorf("state=%q: RamMB mutated despite mid-transition refusal: %d", state, fc.m["s1"].RamMB)
		}
		if len(fr.restartCalls) != 0 {
			t.Errorf("state=%q: Restart called despite mid-transition refusal: %v", state, fr.restartCalls)
		}
	}
}

// TestResizeServerRamFrozenAccountRefused seeds the frozen predicate the way
// admin_ops_freeze_test.go does (fakeAdminOpsStore{frozen: true} wired via
// SetAdminOpsStore) and verifies the owner-facing frozenPrecheck refuses the
// resize before any capacity check or write, with the owner-facing
// "contact support" copy (frozenPrecheck, admin_ops.go:39 — distinct from the
// admin path's adminFrozenPrecheck "unfreeze first" text).
func TestResizeServerRamFrozenAccountRefused(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ao := &fakeAdminOpsStore{frozen: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, ao, nil, nil)

	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "Contact support") {
		t.Fatalf("err = %v, want frozen-account FailedPrecondition", err)
	}
	if fc.m["s1"].RamMB != 4096 || len(fc.resizeCharges) != 0 || len(fr.restartCalls) != 0 {
		t.Errorf("frozen-account refusal still had side effects")
	}
}

func quoteTiers() lifecycle.CPUTiers {
	return lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0}, {RamMB: 16384, CPUs: 2.0}}.Sorted()
}

func TestGetResizeQuoteMeteredNumbers(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if !q.Allowed || q.Reason != "" || !q.Fits {
		t.Errorf("allowed/fits: %+v", q)
	}
	if q.HourlyMicros != 96_000 { // 8192 * 12000 / 1024 = $0.096/hr
		t.Errorf("hourly = %d, want 96000", q.HourlyMicros)
	}
	if q.DailyMicros != 800_000 { // $0.80/day at $3/GB-mo
		t.Errorf("daily = %d, want 800000", q.DailyMicros)
	}
	if q.CpuCores != 1.0 {
		t.Errorf("cpu = %v, want 1.0", q.CpuCores)
	}
	if q.ProrationMicros != 0 { // metered — never prorated
		t.Errorf("proration = %d, want 0", q.ProrationMicros)
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("quote wrote state")
	}
}

func TestGetResizeQuoteFlatUpsizeProration(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{events: map[string]bool{"flat-day:s1:2026-07-13": true}}
	svc := ownerResizeSvc(fc, fr, fb, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.ProrationMicros != 200_000 { // same math the apply path charges
		t.Errorf("proration = %d, want 200000", q.ProrationMicros)
	}
}

func TestGetResizeQuoteCeilingDenied(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 24576})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.Allowed || !strings.Contains(q.Reason, "RAM limit for your account") || q.Fits {
		t.Errorf("quote = %+v, want allowed=false with ceiling reason, fits=false", q)
	}
}

func TestGetResizeQuoteCapacityDoesNotFit(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: lifecycle.CapacitySnapshot{RAMUsableMB: 8192, RAMUsedMB: 6144, CoresUsable: 8, CoresUsed: 0}, capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if !q.Allowed || q.Fits { // allowed (all owner gates pass) but doesn't fit
		t.Errorf("quote = %+v, want allowed=true fits=false", q)
	}
}

func TestGetResizeQuoteEqualSizeDenied(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 4096})
	if err != nil || q.Allowed {
		t.Fatalf("quote = %+v err=%v, want allowed=false (already this size)", q, err)
	}
}

// TestGetResizeQuoteFrozenAccountDenied verifies the quote and the apply
// path can't drift on a frozen account (review finding: a frozen account
// used to get allowed=true + real prices from the quote, then ResizeServerRam
// refused — the panel renders allowed verbatim, so the quote must carry the
// same refusal). Seeds fakeAdminOpsStore{frozen: true} the same way
// TestResizeServerRamFrozenAccountRefused does; the call stays read-only.
func TestGetResizeQuoteFrozenAccountDenied(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	ao := &fakeAdminOpsStore{frozen: true}
	svc := ownerResizeSvc(fc, fr, nil, quoteTiers(), ao, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.Allowed || !strings.Contains(q.Reason, "Contact support") || q.Fits {
		t.Errorf("quote = %+v, want allowed=false with frozen reason, fits=false", q)
	}
	if fc.m["s1"].RamMB != 4096 || len(fc.resizeCharges) != 0 || len(fr.restartCalls) != 0 {
		t.Errorf("frozen quote had side effects")
	}
}

func TestGetResizeQuoteForeignAccountIsNotFound(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": baseResizeServer()}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	svc := ownerResizeSvc(fc, fr, nil, nil, nil, nil, nil)

	_, err := svc.GetResizeQuote(ownerCtx("someone-else"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
}

// ADR-0076: the quote shows what will be charged AND the list price; the apply
// path charges the same discounted proration and records both on the ledger.
func TestGetResizeQuoteAppliesPartnerDiscount(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	until := resizeNoon.Add(30 * 24 * time.Hour)
	fb := &fakeBilling{
		events:    map[string]bool{"flat-day:s1:2026-07-13": true},
		discounts: map[string]store.AccountDiscount{"a1": {Bps: 5000, Until: &until}},
	}
	svc := ownerResizeSvc(fc, fr, fb, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.DiscountBps != 5000 {
		t.Errorf("discount_bps = %d, want 5000", q.DiscountBps)
	}
	if q.ListDailyMicros != 800_000 || q.DailyMicros != 400_000 {
		t.Errorf("daily list/charged = %d/%d, want 800000/400000", q.ListDailyMicros, q.DailyMicros)
	}
	if q.ListHourlyMicros != 96_000 || q.HourlyMicros != 48_000 {
		t.Errorf("hourly list/charged = %d/%d, want 96000/48000", q.ListHourlyMicros, q.HourlyMicros)
	}
	// 4096→8192 at noon UTC: list diff 400_000 × 43200/86400 = 200_000; half = 100_000.
	if q.ListProrationMicros != 200_000 || q.ProrationMicros != 100_000 {
		t.Errorf("proration list/charged = %d/%d, want 200000/100000", q.ListProrationMicros, q.ProrationMicros)
	}
}

func TestGetResizeQuoteIgnoresExpiredDiscount(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	past := resizeNoon.Add(-time.Hour)
	fb := &fakeBilling{discounts: map[string]store.AccountDiscount{"a1": {Bps: 5000, Until: &past}}}
	svc := ownerResizeSvc(fc, fr, fb, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192})
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.DiscountBps != 0 || q.DailyMicros != 800_000 || q.ListDailyMicros != 800_000 {
		t.Errorf("expired discount must price at list: %+v", q)
	}
}

func TestResizeServerRamChargesDiscountedProration(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	until := resizeNoon.Add(30 * 24 * time.Hour)
	fb := &fakeBilling{
		events:    map[string]bool{"flat-day:s1:2026-07-13": true},
		discounts: map[string]store.AccountDiscount{"a1": {Bps: 5000, Until: &until}},
	}
	svc := ownerResizeSvc(fc, fr, fb, quoteTiers(), nil, nil, nil)

	if _, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192}); err != nil {
		t.Fatalf("ResizeServerRam: %v", err)
	}
	if len(fc.resizeCharges) != 1 {
		t.Fatalf("resize charges = %d, want 1", len(fc.resizeCharges))
	}
	c := fc.resizeCharges[0]
	if c.micros != 100_000 || c.listMicros != 200_000 {
		t.Fatalf("charged %d list %d, want 100000 / 200000", c.micros, c.listMicros)
	}
}

// TestGetResizeQuoteDeniedSurvivesDiscountReadError is review finding 1 on
// this task: a discount-store error must not mask an already-denied quote's
// Reason with an unrelated Internal — nothing can be charged off a denied
// quote, so it comes back priced at list (bps=0) instead.
func TestGetResizeQuoteDeniedSurvivesDiscountReadError(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{discountsErr: errors.New("db down")}
	svc := ownerResizeSvc(fc, fr, fb, quoteTiers(), nil, nil, nil)

	q, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 4096}) // same size -> "already this size" deny
	if err != nil {
		t.Fatalf("GetResizeQuote: %v", err)
	}
	if q.Allowed {
		t.Fatalf("quote = %+v, want denied", q)
	}
	if q.Reason == "" {
		t.Errorf("Reason lost: %+v", q)
	}
	if q.DiscountBps != 0 {
		t.Errorf("DiscountBps = %d, want 0 on read error", q.DiscountBps)
	}
	if q.DailyMicros != q.ListDailyMicros {
		t.Errorf("daily = %d, list = %d, want equal (priced at list on read error)", q.DailyMicros, q.ListDailyMicros)
	}
}

// TestGetResizeQuoteAllowedFailsClosedOnDiscountReadError is the companion:
// an ACTIONABLE quote (would be allowed) must still fail closed — never
// silently price at list — when the discount read errors.
func TestGetResizeQuoteAllowedFailsClosedOnDiscountReadError(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{discountsErr: errors.New("db down")}
	svc := ownerResizeSvc(fc, fr, fb, quoteTiers(), nil, nil, nil)

	_, err := svc.GetResizeQuote(ownerCtx("a1"), &pb.GetResizeQuoteRequest{Id: "s1", RamMb: 8192}) // would be allowed
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
}

// TestResizeServerRamFailsClosedOnDiscountReadError: the apply path's own
// discount read (inside the chargedToday branch) must also fail closed.
func TestResizeServerRamFailsClosedOnDiscountReadError(t *testing.T) {
	srv := baseResizeServer()
	srv.Plan = "flat"
	fc := &fakeCache{m: map[string]store.Server{"s1": srv}}
	fr := &fakeRouter{capacitySnapshot: generousSnapshot(), capacityOK: true}
	fb := &fakeBilling{
		events:       map[string]bool{"flat-day:s1:2026-07-13": true},
		discountsErr: errors.New("db down"),
	}
	svc := ownerResizeSvc(fc, fr, fb, quoteTiers(), nil, nil, nil)

	_, err := svc.ResizeServerRam(ownerCtx("a1"), &pb.ResizeServerRamRequest{Id: "s1", RamMb: 8192})
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
	if len(fc.resizeCharges) != 0 {
		t.Errorf("resizeCharges = %+v, want none", fc.resizeCharges)
	}
	if fc.m["s1"].RamMB != 4096 {
		t.Errorf("RamMB = %d, want 4096 (no write on discount read failure)", fc.m["s1"].RamMB)
	}
}
