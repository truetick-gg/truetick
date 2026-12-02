package lifecycle

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// TestAdmitRefusesWakeWhenAccountFrozen verifies the frozen-account gate runs
// inside admit (admin-ops, slice 3), so every wake path (proxy join, RPC,
// bake) refuses to start a server whose owner has been frozen by an operator
// — the container must NOT be started.
func TestAdmitRefusesWakeWhenAccountFrozen(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "frozen-acct"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		AccountFrozen: func(_ context.Context, acct string) bool { return acct == "frozen-acct" },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	_, err := c.EnsureRunning(context.Background(), "s1")
	if !errors.Is(err, ErrAccountFrozen) {
		t.Fatalf("err = %v, want ErrAccountFrozen", err)
	}
	if eng.Starts("c1") != 0 {
		t.Fatalf("frozen-account server was started: starts = %d", eng.Starts("c1"))
	}
}

// TestAdmitNilAccountFrozenGateOff verifies a nil AccountFrozen closure leaves
// the freeze gate off (agents and pre-existing deployments unaffected) — a
// server admits normally.
func TestAdmitNilAccountFrozenGateOff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		// AccountFrozen left nil: gate off.
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("server should admit when AccountFrozen is nil (gate off): %v", err)
	}
	if eng.Starts("c1") != 1 {
		t.Fatalf("expected container to be started once: starts = %d", eng.Starts("c1"))
	}
}

// TestAdmitFrozenGateWinsOverEverythingElse verifies the frozen gate is
// checked FIRST among the account gates: a frozen account is refused with
// ErrAccountFrozen even though it would otherwise fail BalanceOK too — the
// caller must see the freeze reason, not an unrelated one.
func TestAdmitFrozenGateWinsOverEverythingElse(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "frozen-acct"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		AccountFrozen: func(_ context.Context, acct string) bool { return acct == "frozen-acct" },
		BalanceOK:     func(_ string) bool { return false },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	_, err := c.EnsureRunning(context.Background(), "s1")
	if !errors.Is(err, ErrAccountFrozen) {
		t.Fatalf("err = %v, want ErrAccountFrozen (checked before BalanceOK)", err)
	}
}

// TestAdmitRefusesWakeWhenBalanceNonPositive verifies the balance gate runs inside
// admit, so every wake path (proxy join, RPC, bake) refuses to start a server
// whose owner has a non-positive balance — the container must NOT be started.
func TestAdmitRefusesWakeWhenBalanceNonPositive(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		BalanceOK:     func(_ string) bool { return false },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	_, err := c.EnsureRunning(context.Background(), "s1")
	if !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("err = %v, want ErrInsufficientBalance", err)
	}
	if eng.Starts("c1") != 0 {
		t.Fatalf("unfunded server was started: starts = %d", eng.Starts("c1"))
	}
}

// TestAdmitRefusesFreeWakeWhenGrantExhausted verifies the free-grant gate runs
// inside admit for a free-plan server whose account's FreeGrantOK closure
// reports exhausted (Task 7, spec §5a) — the container must NOT be started.
func TestAdmitRefusesFreeWakeWhenGrantExhausted(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: "free"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		FreeGrantOK:   func(_ string) bool { return false },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	_, err := c.EnsureRunning(context.Background(), "s1")
	if !errors.Is(err, ErrFreeGrantExhausted) {
		t.Fatalf("err = %v, want ErrFreeGrantExhausted", err)
	}
	if eng.Starts("c1") != 0 {
		t.Fatalf("grant-exhausted free server was started: starts = %d", eng.Starts("c1"))
	}
}

// TestAdmitNeverGrantBlocksPaidServer verifies a paid (non-free) server of the
// SAME account is never refused by FreeGrantOK — the grant ceiling applies
// only to the account's free-plan server, never to its paid servers.
func TestAdmitNeverGrantBlocksPaidServer(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: "metered"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		// The closure would deny any account it's asked about — a paid server
		// must never even be gated by it.
		FreeGrantOK: func(_ string) bool { return false },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("paid server should admit despite FreeGrantOK()==false: %v", err)
	}
}

// TestAdmitNilFreeGrantOKGateOff verifies a nil FreeGrantOK closure leaves the
// grant gate off (free tier enforcement not configured) — a free-plan server
// admits normally.
func TestAdmitNilFreeGrantOKGateOff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: "free"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second,
		PollInterval: 5 * time.Millisecond,
		// A free-plan server draws from FreePoolCores (separate from the paid
		// budget, spec §5a); give it a generous pool so this test only exercises
		// the grant gate, not free-pool capacity.
		Cap:           Capacity{Cores: 1024, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1024},
		CpusPerServer: 1,
		// FreeGrantOK left nil: gate off.
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("free server should admit when FreeGrantOK is nil (gate off): %v", err)
	}
}

// TestAdmitFreeWakeProceedsWhenGrantOK verifies a free-plan server whose
// FreeGrantOK closure reports true proceeds past the grant gate into capacity
// math and admits normally.
func TestAdmitFreeWakeProceedsWhenGrantOK(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: "free"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout: time.Second,
		PollInterval: 5 * time.Millisecond,
		// Generous free pool (see TestAdmitNilFreeGrantOKGateOff) so this test
		// exercises only the grant gate, not free-pool capacity.
		Cap:           Capacity{Cores: 1024, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1024},
		CpusPerServer: 1,
		FreeGrantOK:   func(_ string) bool { return true },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("free server should admit when FreeGrantOK()==true: %v", err)
	}
	if eng.Starts("c1") != 1 {
		t.Fatalf("expected container to be started once: starts = %d", eng.Starts("c1"))
	}
}

// TestAdmitRefusesMeteredWakeWhenSpendCapReached verifies the spend-cap gate
// runs inside admit for a metered-plan server whose account's SpendCapOK
// closure reports the cap reached (spec 2026-07-07) — the container must NOT
// be started.
func TestAdmitRefusesMeteredWakeWhenSpendCapReached(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: "metered"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		SpendCapOK:    func(_ string) bool { return false },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	_, err := c.EnsureRunning(context.Background(), "s1")
	if !errors.Is(err, ErrSpendCapReached) {
		t.Fatalf("err = %v, want ErrSpendCapReached", err)
	}
	if eng.Starts("c1") != 0 {
		t.Fatalf("spend-cap-reached metered server was started: starts = %d", eng.Starts("c1"))
	}
}

// TestAdmitNeverSpendCapBlocksFlatOrFreeServer verifies a flat or free server
// of the SAME account is never refused by SpendCapOK — the cap applies only
// to the account's metered-plan server(s), never to flat/free.
func TestAdmitNeverSpendCapBlocksFlatOrFreeServer(t *testing.T) {
	// flat draws from the paid budget (generousCap, no free pool needed); free
	// draws from a SEPARATE free-pool budget (spec §5a) — give it a generous
	// pool so this case only exercises the spend-cap gate, not free-pool
	// capacity (mirrors TestAdmitNilFreeGrantOKGateOff's Cap).
	caps := map[string]Capacity{
		"flat": generousCap,
		"free": {Cores: 1024, RAMMB: 1 << 20, HeadroomCores: 0, FreePoolCores: 1024},
	}
	for _, plan := range []string{"flat", "free"} {
		t.Run(plan, func(t *testing.T) {
			st := newFakeStore()
			st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: plan})
			eng := NewFakeEngine()
			cfg := ControllerConfig{
				StartTimeout:  time.Second,
				PollInterval:  5 * time.Millisecond,
				Cap:           caps[plan],
				CpusPerServer: 1,
				// The closure would deny any account it's asked about — a
				// flat/free server must never even be gated by it.
				SpendCapOK: func(_ string) bool { return false },
			}
			c := NewController(st, eng, alwaysReadyProbe{}, cfg)

			if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
				t.Fatalf("%s server should admit despite SpendCapOK()==false: %v", plan, err)
			}
		})
	}
}

// TestAdmitNilSpendCapOKGateOff verifies a nil SpendCapOK closure leaves the
// spend-cap gate off (enforcement not configured) — a metered-plan server
// admits normally.
func TestAdmitNilSpendCapOKGateOff(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: "metered"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		// SpendCapOK left nil: gate off.
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("metered server should admit when SpendCapOK is nil (gate off): %v", err)
	}
}

// TestAdmitMeteredWakeProceedsWhenSpendCapOK verifies a metered-plan server
// whose SpendCapOK closure reports true proceeds past the spend-cap gate into
// capacity math and admits normally.
func TestAdmitMeteredWakeProceedsWhenSpendCapOK(t *testing.T) {
	st := newFakeStore()
	st.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048, AccountID: "a1", Plan: "metered"})
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
		SpendCapOK:    func(_ string) bool { return true },
	}
	c := NewController(st, eng, alwaysReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err != nil {
		t.Fatalf("metered server should admit when SpendCapOK()==true: %v", err)
	}
	if eng.Starts("c1") != 1 {
		t.Fatalf("expected container to be started once: starts = %d", eng.Starts("c1"))
	}
}

// vanishingStore returns its record on the first Get (so admit succeeds and the
// engine starts the container) and !ok on every later Get — simulating a server
// record deleted/evicted concurrently while the start was in flight.
type vanishingStore struct {
	*fakeStore
	gets int32
}

func (s *vanishingStore) Get(id string) (ServerRecord, bool) {
	if atomic.AddInt32(&s.gets, 1) == 1 {
		return s.fakeStore.Get(id)
	}
	return ServerRecord{}, false
}

// TestReadyLoopStopsContainerWhenRecordVanishes verifies that when the store
// record disappears between admit (which starts the container) and readyLoop's
// top-of-loop read, failStart still stops the REAL container instead of no-oping
// on an empty name — otherwise the container leaks while capacity accounting,
// after SetState(Hibernated), believes the slot is free (over-commit).
func TestReadyLoopStopsContainerWhenRecordVanishes(t *testing.T) {
	base := newFakeStore()
	base.addRec(ServerRecord{ID: "s1", Container: "c1", Addr: "127.0.0.1:25575", State: StateHibernated, RamMB: 2048})
	st := &vanishingStore{fakeStore: base}
	eng := NewFakeEngine()
	cfg := ControllerConfig{
		StartTimeout:  time.Second,
		PollInterval:  5 * time.Millisecond,
		Cap:           generousCap,
		CpusPerServer: 1,
	}
	c := NewController(st, eng, neverReadyProbe{}, cfg)

	if _, err := c.EnsureRunning(context.Background(), "s1"); err == nil {
		t.Fatal("expected error when the record vanished mid-start")
	}
	if eng.Starts("c1") != 1 {
		t.Fatalf("admit should have started c1 once: starts = %d", eng.Starts("c1"))
	}
	if eng.IsRunning("c1") {
		t.Fatal("container c1 left running after the record vanished — orphan / capacity over-commit")
	}
}
