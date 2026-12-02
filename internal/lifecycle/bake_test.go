package lifecycle

import (
	"context"
	"testing"
	"time"
)

// fakeActivity reports a fixed set of servers as having live connections.
type fakeActivity struct{ active map[string]bool }

func (f *fakeActivity) Active(id string) bool { return f.active[id] }

func newBakeController(st *fakeStore, eng Engine, cap Capacity) *controller {
	return NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: cap, CpusPerServer: 1,
	})
}

// BakeNext must boot the first unbaked hibernated server and hibernate it
// back once ready, leaving it baked-warm.
func TestBakeNextBakesFirstUnbaked(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "done", Container: "mc_done", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048, Baked: true})
	st.addRec(ServerRecord{ID: "raw", Container: "mc_raw", Addr: "127.0.0.1:25601", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_done"})
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_raw"})
	c := newBakeController(st, eng, generousCap)

	if !c.BakeNext(context.Background(), recs(st, "done", "raw"), &fakeActivity{}) {
		t.Fatal("expected a bake to happen")
	}
	if eng.Starts("mc_done") != 0 {
		t.Fatal("already-baked server was booted")
	}
	if eng.Starts("mc_raw") != 1 {
		t.Fatalf("raw starts = %d, want 1", eng.Starts("mc_raw"))
	}
	if eng.IsRunning("mc_raw") {
		t.Fatal("baked server left running with no players")
	}
	if r, _ := st.Get("raw"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated", r.State)
	}
}

// Only hibernated servers are baked; transient/running ones are skipped.
func TestBakeNextSkipsNonHibernated(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	eng := NewFakeEngine()
	c := newBakeController(st, eng, generousCap)
	if c.BakeNext(context.Background(), recs(st, "s1"), &fakeActivity{}) {
		t.Fatal("nothing should have been baked")
	}
}

// Low priority: with ≤1 free slot the bake is deferred so the last slot
// stays available for a real player's wake.
func TestBakeNextDefersAtLastSlot(t *testing.T) {
	st := newFakeStore()
	// capacity: 3 cores - 1 headroom = 2 usable; one running server -> 1 free slot.
	st.addRec(ServerRecord{ID: "busy", Container: "mc_busy", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	st.addRec(ServerRecord{ID: "raw", Container: "mc_raw", Addr: "127.0.0.1:25601", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	c := newBakeController(st, eng, Capacity{Cores: 3, RAMMB: 1 << 20, HeadroomCores: 1})
	if c.BakeNext(context.Background(), recs(st, "busy", "raw"), &fakeActivity{}) {
		t.Fatal("bake must defer when only one slot is free")
	}
	if eng.Starts("mc_raw") != 0 {
		t.Fatal("raw was booted despite last-slot guard")
	}
}

// Fractional cpusPerServer must not fool the last-slot guard: 1.25 cores free
// at 0.75 cpus/server is ONE whole slot, so the bake must defer.
func TestBakeNextDefersAtLastSlotFractionalCpus(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "busy", Container: "mc_busy", Addr: "127.0.0.1:25600", State: StateRunning, RamMB: 2048})
	st.addRec(ServerRecord{ID: "raw", Container: "mc_raw", Addr: "127.0.0.1:25601", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: Capacity{Cores: 2, RAMMB: 1 << 20, HeadroomCores: 0}, CpusPerServer: 0.75,
	})
	if c.BakeNext(context.Background(), recs(st, "busy", "raw"), &fakeActivity{}) {
		t.Fatal("bake must defer: 1.25 free cores at 0.75 cps is one whole slot")
	}
}

// A player who joined during the bake keeps the server running.
func TestBakeNextLeavesActiveServerRunning(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "raw", Container: "mc_raw", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_raw"})
	c := newBakeController(st, eng, generousCap)

	if !c.BakeNext(context.Background(), recs(st, "raw"), &fakeActivity{active: map[string]bool{"raw": true}}) {
		t.Fatal("expected a bake")
	}
	if !eng.IsRunning("mc_raw") {
		t.Fatal("server with a live player was hibernated by the bake worker")
	}
	if r, _ := st.Get("raw"); r.State != StateRunning {
		t.Fatalf("state=%v, want running", r.State)
	}
}

// The bake worker must skip a server whose owner has no balance (ADR-0020):
// it must not boot the unfunded one, but must continue scanning and bake a
// funded server later in the same list.
func TestBakeNextSkipsUnfundedAccount(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "broke", Container: "mc_broke", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048, AccountID: "broke-acc"})
	st.addRec(ServerRecord{ID: "rich", Container: "mc_rich", Addr: "127.0.0.1:25601", State: StateHibernated, RamMB: 2048, AccountID: "rich-acc"})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_broke"})
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_rich"})
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		BalanceOK: func(acc string) bool { return acc == "rich-acc" },
	})

	if !c.BakeNext(context.Background(), recs(st, "broke", "rich"), &fakeActivity{}) {
		t.Fatal("expected the funded server to bake")
	}
	if eng.Starts("mc_broke") != 0 {
		t.Fatalf("unfunded server was booted: starts = %d", eng.Starts("mc_broke"))
	}
	if eng.Starts("mc_rich") != 1 {
		t.Fatalf("funded server starts = %d, want 1", eng.Starts("mc_rich"))
	}
}

// EnsureRunning failure (e.g. at capacity, boot timeout) must not panic and
// reports no bake; retried next tick.
func TestBakeNextToleratesEnsureFailure(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "raw", Container: "mc_raw", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	c := NewController(st, eng, neverReadyProbe{}, ControllerConfig{
		StartTimeout: 10 * time.Millisecond, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})
	if c.BakeNext(context.Background(), recs(st, "raw"), &fakeActivity{}) {
		t.Fatal("failed bake must report false")
	}
	if r, _ := st.Get("raw"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated after failed bake", r.State)
	}
}

// A failed bake must back off: the immediately following BakeNext call must
// not retry the same server (each attempt blocks the worker for startTimeout).
func TestBakeNextBacksOffAfterFailure(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "raw", Container: "mc_raw", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	c := NewController(st, eng, neverReadyProbe{}, ControllerConfig{
		StartTimeout: 10 * time.Millisecond, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
	})
	if c.BakeNext(context.Background(), recs(st, "raw"), &fakeActivity{}) {
		t.Fatal("failed bake must report false")
	}
	starts := eng.Starts("mc_raw")
	if c.BakeNext(context.Background(), recs(st, "raw"), &fakeActivity{}) {
		t.Fatal("backed-off server must not report a bake")
	}
	if eng.Starts("mc_raw") != starts {
		t.Fatalf("backed-off server was retried immediately: starts %d -> %d", starts, eng.Starts("mc_raw"))
	}
}

// A BakeAuthorize denial must skip the candidate without booting it and move
// on to the next candidate in the same tick — and must NOT record backoff:
// once the gate opens (top-up), the candidate bakes on the next tick.
func TestBakeNextAuthorizeDenySkipsToNextNoBackoff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "poor", Container: "mc_poor", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	st.addRec(ServerRecord{ID: "rich", Container: "mc_rich", Addr: "127.0.0.1:25601", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_poor"})
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_rich"})
	denyPoor := true
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		BakeAuthorize: func(_ context.Context, id string) error {
			if id == "poor" && denyPoor {
				return ErrInsufficientBalance
			}
			return nil
		},
	})
	if !c.BakeNext(context.Background(), recs(st, "poor", "rich"), &fakeActivity{}) {
		t.Fatal("expected the authorized candidate to bake in the same tick")
	}
	if eng.Starts("mc_poor") != 0 {
		t.Fatal("denied candidate must not boot")
	}
	if eng.Starts("mc_rich") != 1 {
		t.Fatalf("rich starts = %d, want 1", eng.Starts("mc_rich"))
	}
	// Gate opens (e.g. top-up): the previously denied candidate must bake
	// immediately — a denial must never have recorded exponential backoff.
	denyPoor = false
	if !c.BakeNext(context.Background(), recs(st, "poor", "rich"), &fakeActivity{}) {
		t.Fatal("candidate must bake right after the gate opens")
	}
	if eng.Starts("mc_poor") != 1 {
		t.Fatalf("poor starts = %d, want 1", eng.Starts("mc_poor"))
	}
}

// A typed wake-authorization denial surfacing from EnsureRunning itself (the
// authorize-then-PreStart race on the agent) is not a bake failure either:
// no exponential backoff, retry as soon as the gate opens.
func TestBakeNextPreStartDenyIsSkipNotFailure(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_s1"})
	denied := true
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		PreStart: func(_ context.Context, _ string) error {
			if denied {
				return ErrEmailNotVerified
			}
			return nil
		},
	})
	if c.BakeNext(context.Background(), recs(st, "s1"), &fakeActivity{}) {
		t.Fatal("denied candidate must not bake")
	}
	if r, _ := st.Get("s1"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated after a denied attempt", r.State)
	}
	denied = false
	if !c.BakeNext(context.Background(), recs(st, "s1"), &fakeActivity{}) {
		t.Fatal("candidate must bake immediately after the gate opens — deny must not back off")
	}
}

// TestBakeNextFreePoolBusyNoBackoff mirrors the capacity-failure retry
// contract (ErrNodeAtCapacity, cheap retry / no exponential backoff) for the
// free pool's own budget (I2): a bake candidate refused with ErrFreePoolBusy
// must not record backoff — once the free pool frees up, the very next tick
// must retry and succeed immediately.
func TestBakeNextFreePoolBusyNoBackoff(t *testing.T) {
	st := newFakeStore()
	// free-run occupies the entire free pool (1.0 cpu == FreePoolCores).
	st.addRec(ServerRecord{ID: "free-run", Container: "mc_free_run", Addr: "127.0.0.1:25700", State: StateRunning, RamMB: 2048, Plan: "free"})
	st.addRec(ServerRecord{ID: "free-new", Container: "mc_free_new", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 2048, Plan: "free"})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_free_new"})
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		// Generous paid budget (8 cores) so the bake pre-check "free slot"
		// heuristic never defers — the refusal under test comes from admit()'s
		// free-pool check (ErrFreePoolBusy), not the bake pre-check.
		Cap: Capacity{Cores: 8, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1}, CpusPerServer: 1,
	})

	if c.BakeNext(context.Background(), recs(st, "free-new"), &fakeActivity{}) {
		t.Fatal("bake must not complete while the free pool is fully busy")
	}
	if eng.Starts("mc_free_new") != 0 {
		t.Fatal("candidate must not have started while the free pool was busy")
	}
	// Free the pool (free-run hibernates) — a real capacity-exhaustion failure
	// backs off exponentially, but ErrFreePoolBusy must not, so the very next
	// tick's retry must succeed immediately.
	st.SetState("free-run", StateHibernated)
	if !c.BakeNext(context.Background(), recs(st, "free-new"), &fakeActivity{}) {
		t.Fatal("candidate must bake immediately once the free pool frees up — ErrFreePoolBusy must not back off")
	}
	if eng.Starts("mc_free_new") != 1 {
		t.Fatalf("free-new starts = %d, want 1", eng.Starts("mc_free_new"))
	}
}

// TestBakeNextFreeGrantExhaustedNoBackoff mirrors the "denial is not a
// failure" contract (I2) for a free-plan server whose account has used up its
// monthly free-tier awake-seconds grant: BakeNext must skip it without
// recording bake backoff (bakeFailed must not latch) — once the grant resets
// (new month), the very next tick must retry and bake immediately.
func TestBakeNextFreeGrantExhaustedNoBackoff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "free-new", Container: "mc_free_new", Addr: "127.0.0.1:25700", State: StateHibernated, RamMB: 2048, Plan: "free", AccountID: "acc-1"})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_free_new"})
	grantOK := false
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: Capacity{Cores: 8, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1}, CpusPerServer: 1,
		FreeGrantOK: func(acc string) bool { return grantOK },
	})

	if c.BakeNext(context.Background(), recs(st, "free-new"), &fakeActivity{}) {
		t.Fatal("bake must not complete while the account's free grant is exhausted")
	}
	if eng.Starts("mc_free_new") != 0 {
		t.Fatal("candidate must not have started while the grant was exhausted")
	}
	// Grant resets (new month): a real bake failure backs off exponentially,
	// but ErrFreeGrantExhausted must not — the very next tick's retry must
	// succeed immediately.
	grantOK = true
	if !c.BakeNext(context.Background(), recs(st, "free-new"), &fakeActivity{}) {
		t.Fatal("candidate must bake immediately once the grant resets — ErrFreeGrantExhausted must not back off")
	}
	if eng.Starts("mc_free_new") != 1 {
		t.Fatalf("free-new starts = %d, want 1", eng.Starts("mc_free_new"))
	}
}

// TestBakeNextSpendCapReachedNoBackoff mirrors
// TestBakeNextFreeGrantExhaustedNoBackoff for the monthly spend-cap gate
// (spec 2026-07-07): BakeNext must skip a metered-plan candidate whose
// account has reached its spend cap WITHOUT recording bake backoff (no
// crash-loop for a cap — it's a user convenience ceiling, not a boot
// failure) — once the cap check reopens (e.g. a top-up), the very next tick
// must retry and bake immediately.
func TestBakeNextSpendCapReachedNoBackoff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "metered-new", Container: "mc_metered_new", Addr: "127.0.0.1:25701", State: StateHibernated, RamMB: 2048, Plan: "metered", AccountID: "acc-1"})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_metered_new"})
	capOK := false
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: Capacity{Cores: 8, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1}, CpusPerServer: 1,
		SpendCapOK: func(acc string) bool { return capOK },
	})

	if c.BakeNext(context.Background(), recs(st, "metered-new"), &fakeActivity{}) {
		t.Fatal("bake must not complete while the account's spend cap is reached")
	}
	if eng.Starts("mc_metered_new") != 0 {
		t.Fatal("candidate must not have started while the spend cap was reached")
	}
	// Cap check reopens: a real bake failure backs off exponentially, but
	// ErrSpendCapReached must not — the very next tick's retry must succeed
	// immediately.
	capOK = true
	if !c.BakeNext(context.Background(), recs(st, "metered-new"), &fakeActivity{}) {
		t.Fatal("candidate must bake immediately once the cap check reopens — ErrSpendCapReached must not back off")
	}
	if eng.Starts("mc_metered_new") != 1 {
		t.Fatalf("metered-new starts = %d, want 1", eng.Starts("mc_metered_new"))
	}
}

// TestBakeNextAccountFrozenSkipsToNextNoBackoff is finding 3 from the final
// whole-branch review: an EnsureRunning denial for a frozen account
// (lifecycle.ErrAccountFrozen — e.g. a freeze racing the bake's own
// BakeAuthorize check, surfacing instead from the PreStart hook) must be
// treated as a gated denial like the balance/email/quota-style denials — skip
// the candidate and continue to the next one in the same tick — not fall into
// the generic `default:` case (exponential backoff + end the pass).
func TestBakeNextAccountFrozenSkipsToNextNoBackoff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "frozen", Container: "mc_frozen", Addr: "127.0.0.1:25600", State: StateHibernated, RamMB: 2048, AccountID: "acc-frozen"})
	st.addRec(ServerRecord{ID: "ok", Container: "mc_ok", Addr: "127.0.0.1:25601", State: StateHibernated, RamMB: 2048, AccountID: "acc-ok"})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_frozen"})
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_ok"})
	denyFrozen := true
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		PreStart: func(_ context.Context, id string) error {
			if id == "frozen" && denyFrozen {
				return ErrAccountFrozen
			}
			return nil
		},
	})

	if !c.BakeNext(context.Background(), recs(st, "frozen", "ok"), &fakeActivity{}) {
		t.Fatal("expected the non-frozen candidate to bake in the same tick")
	}
	if eng.Starts("mc_frozen") != 0 {
		t.Fatal("frozen account's server must not have booted")
	}
	if eng.Starts("mc_ok") != 1 {
		t.Fatalf("ok starts = %d, want 1", eng.Starts("mc_ok"))
	}
	if r, _ := st.Get("frozen"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated after a denied attempt", r.State)
	}

	// Unfreeze: a real bake failure backs off exponentially, but
	// ErrAccountFrozen must not — the very next tick's retry must succeed
	// immediately.
	denyFrozen = false
	if !c.BakeNext(context.Background(), recs(st, "frozen"), &fakeActivity{}) {
		t.Fatal("candidate must bake immediately once unfrozen — ErrAccountFrozen must not back off")
	}
	if eng.Starts("mc_frozen") != 1 {
		t.Fatalf("frozen starts = %d, want 1 after unfreeze", eng.Starts("mc_frozen"))
	}
}

// TestBakeNextServerMovingSkipsToNextNoBackoff is task 5 review finding 6:
// the doc comment on lifecycle.ErrServerMoving promises "every wake path —
// proxy join, RPC, bake, manual start — refuses while a move is in flight",
// but BakeNext's no-backoff allowlist (the same class as
// TestBakeNextAccountFrozenSkipsToNextNoBackoff above) never listed it, so a
// candidate mid-move fell into the generic `default:` case: recorded as a
// bake FAILURE (exponential backoff) instead of a gated denial (retry
// immediately once the move ends).
func TestBakeNextServerMovingSkipsToNextNoBackoff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "moving", Container: "mc_moving", Addr: "127.0.0.1:25602", State: StateHibernated, RamMB: 2048, AccountID: "acc-moving"})
	st.addRec(ServerRecord{ID: "ok", Container: "mc_ok2", Addr: "127.0.0.1:25603", State: StateHibernated, RamMB: 2048, AccountID: "acc-ok"})
	eng := NewFakeEngine()
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_moving"})
	_ = eng.Create(context.Background(), ContainerSpec{Name: "mc_ok2"})
	denyMoving := true
	c := NewController(st, eng, alwaysReadyProbe{}, ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond,
		Cap: generousCap, CpusPerServer: 1,
		Moving: func(id string) bool { return id == "moving" && denyMoving },
	})

	if !c.BakeNext(context.Background(), recs(st, "moving", "ok"), &fakeActivity{}) {
		t.Fatal("expected the non-moving candidate to bake in the same tick")
	}
	if eng.Starts("mc_moving") != 0 {
		t.Fatal("moving server must not have booted")
	}
	if eng.Starts("mc_ok2") != 1 {
		t.Fatalf("ok starts = %d, want 1", eng.Starts("mc_ok2"))
	}
	if r, _ := st.Get("moving"); r.State != StateHibernated {
		t.Fatalf("state=%v, want hibernated after a denied attempt", r.State)
	}

	// Move finishes: a real bake failure backs off exponentially, but
	// ErrServerMoving must not — the very next tick's retry must succeed
	// immediately.
	denyMoving = false
	if !c.BakeNext(context.Background(), recs(st, "moving"), &fakeActivity{}) {
		t.Fatal("candidate must bake immediately once the move finishes — ErrServerMoving must not back off")
	}
	if eng.Starts("mc_moving") != 1 {
		t.Fatalf("moving starts = %d, want 1 after the move finished", eng.Starts("mc_moving"))
	}
}
