package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"sync"
	"testing"
	"time"

	"mchost/internal/billing"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// outbox mimics the notifications table the billing notices land in:
// InsertNotification is ON CONFLICT (dedup_key) DO NOTHING, so a second row
// with a key already present is silently dropped (internal/store/query.sql).
type outbox struct {
	rows   []store.Notification
	keys   map[string]bool
	cap    int64 // what SpendCap reports
	capErr error
}

func (o *outbox) InsertNotification(_ context.Context, n store.Notification) error {
	if n.DedupKey != "" {
		if o.keys == nil {
			o.keys = map[string]bool{}
		}
		if o.keys[n.DedupKey] {
			return nil
		}
		o.keys[n.DedupKey] = true
	}
	o.rows = append(o.rows, n)
	return nil
}

func (o *outbox) SpendCap(context.Context, string) (int64, error) { return o.cap, o.capErr }

func testNotices(o *outbox, now time.Time) billingNotices {
	return billingNotices{
		st: o,
		server: func(_ context.Context, id string) (store.Server, bool) {
			switch id {
			case "srv-1":
				return store.Server{ID: id, Hostname: "survival-1", WakeOnJoin: true}, true
			case "srv-manual":
				return store.Server{ID: id, Hostname: "manual-only", WakeOnJoin: false}, true
			}
			return store.Server{}, false
		},
		now: func() time.Time { return now },
	}
}

var noticeDay = time.Date(2026, 9, 23, 20, 0, 0, 0, time.UTC)

// Each warning tier reaches the owner once per run-out day: the billers
// report on every sweep while the runway is short, and the outbox keeps the
// first row per account, tier and day the balance runs out. A new run-out day
// warns again; the 2 h tier is not swallowed by an earlier 24 h one.
func TestLowBalanceNoticeOncePerTierPerDay(t *testing.T) {
	o := &outbox{}
	bn := testNotices(o, noticeDay)
	warn := func(at time.Time, tier, runway time.Duration) {
		bn.lowBalance(context.Background(), billing.LowBalanceNotice{
			AccountID: "acc1", ServerID: "srv-1", BalanceMicros: 1_000_000,
			Runway: runway, Tier: tier, At: at,
		})
	}
	warn(noticeDay, 24*time.Hour, 4*time.Hour)
	warn(noticeDay.Add(time.Hour), 24*time.Hour, 3*time.Hour) // same tier, same day
	warn(noticeDay.Add(2*time.Hour+30*time.Minute), 2*time.Hour, 90*time.Minute)
	warn(noticeDay.Add(5*time.Hour), 24*time.Hour, 23*time.Hour) // next UTC day

	if len(o.rows) != 3 {
		t.Fatalf("rows = %d, want 3 (24h day 1, 2h day 1, 24h day 2): %+v", len(o.rows), o.rows)
	}
	first := o.rows[0]
	if first.Kind != "low_balance" || first.AccountID != "acc1" || first.ServerID != "srv-1" {
		t.Fatalf("row = %+v, want a low_balance row for acc1/srv-1", first)
	}
	for k, want := range map[string]string{
		"hostname":      "survival-1",
		"balanceUsd":    "1.00",
		"balanceMicros": "1000000",
		"runwayMinutes": "240",
	} {
		if first.Payload[k] != want {
			t.Errorf("payload[%s] = %q, want %q (payload %v)", k, first.Payload[k], want, first.Payload)
		}
	}
	if got := o.rows[1].Payload["runwayMinutes"]; got != "90" {
		t.Errorf("2h-tier row runwayMinutes = %q, want 90", got)
	}
}

// One run-out is one warning per tier, even when the warnings straddle 00:00
// UTC. The key used to be the UTC day the warning was sent, so the owner of a
// metered server was told "in about 1 hour 30 minutes" at 23:30 and again "in
// about 1 hour" at 00:00 about the same run-out (review fix round 1). The key
// is the UTC day the balance is projected to run out: a new run-out day — a
// top-up that pushes it past midnight — warns again.
func TestLowBalanceNoticeOncePerRunOutAcrossMidnight(t *testing.T) {
	o := &outbox{}
	bn := testNotices(o, noticeDay)
	warn := func(acct string, at time.Time, tier, runway time.Duration) {
		bn.lowBalance(context.Background(), billing.LowBalanceNotice{
			AccountID: acct, ServerID: "srv-1", BalanceMicros: 300_000,
			Runway: runway, Tier: tier, At: at,
		})
	}
	day := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	// Both run out at 01:00 on the 24th.
	warn("acc-2h", day.Add(23*time.Hour+30*time.Minute), 2*time.Hour, 90*time.Minute)
	warn("acc-2h", day.Add(24*time.Hour), 2*time.Hour, time.Hour)
	// Both run out at 11:00 on the 24th.
	warn("acc-24h", day.Add(20*time.Hour), 24*time.Hour, 15*time.Hour)
	warn("acc-24h", day.Add(24*time.Hour), 24*time.Hour, 11*time.Hour)
	if len(o.rows) != 2 {
		t.Fatalf("rows = %d, want 2 (one per account and run-out): %+v", len(o.rows), o.rows)
	}
	if o.rows[0].Payload["runwayMinutes"] != "90" || o.rows[1].Payload["runwayMinutes"] != "900" {
		t.Errorf("kept rows %+v, want the first warning of each run-out (90 and 900 minutes)", o.rows)
	}

	// A top-up at 06:00 on the 24th moves acc-24h's run-out to 02:00 on the 25th.
	warn("acc-24h", day.Add(30*time.Hour), 24*time.Hour, 20*time.Hour)
	if len(o.rows) != 3 {
		t.Fatalf("rows = %d, want a third row for the new run-out day: %+v", len(o.rows), o.rows)
	}
}

// A notice without a biller clock (a zero At) is keyed on the producer's
// clock, never on year 1, which would swallow every later warning.
func TestLowBalanceNoticeWithoutAClockUsesTheProducers(t *testing.T) {
	o := &outbox{}
	bn := testNotices(o, noticeDay)
	bn.lowBalance(context.Background(), billing.LowBalanceNotice{AccountID: "acc1", ServerID: "srv-1",
		BalanceMicros: 300_000, Runway: time.Hour, Tier: 2 * time.Hour})
	if len(o.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(o.rows))
	}
	if key := o.rows[0].DedupKey; !strings.Contains(key, ":2026-09-23:") {
		t.Fatalf("dedup key %q, want the run-out day from the producer's clock (2026-09-23)", key)
	}
}

// The stop notice names the server and says whether a join can start it
// again (wake-on-join), so neither the email nor the DM has to guess — the
// meter used to insert this row with no payload at all, which the Discord
// renderer turned into "Update for ****." (review bill-06 / diag-07). One row
// per server per UTC hour.
func TestStoppedNoBalanceNoticeNamesTheServer(t *testing.T) {
	o := &outbox{}
	bn := testNotices(o, noticeDay)
	bn.stoppedNoBalance(context.Background(), "acc1", "srv-1")
	bn.stoppedNoBalance(context.Background(), "acc1", "srv-1") // meter and flat biller, or a retry
	bn.stoppedNoBalance(context.Background(), "acc1", "srv-manual")

	if len(o.rows) != 2 {
		t.Fatalf("rows = %d, want 2 (one per server per day): %+v", len(o.rows), o.rows)
	}
	if r := o.rows[0]; r.Kind != "server_stopped_no_balance" || r.ServerID != "srv-1" ||
		r.Payload["hostname"] != "survival-1" || r.Payload["wakeOnJoin"] != "true" {
		t.Fatalf("row = %+v, want server_stopped_no_balance for srv-1 with hostname survival-1, wakeOnJoin true", r)
	}
	if r := o.rows[1]; r.Payload["hostname"] != "manual-only" || r.Payload["wakeOnJoin"] != "false" {
		t.Fatalf("row = %+v, want hostname manual-only, wakeOnJoin false", r)
	}
}

// Every billing stop is announced. The key used to be per server per UTC
// day, so a server stopped at $0, topped up a little, started and stopped
// again later that day got no second notice — and a billing stop no longer
// sends server_slept either, so the owner heard nothing (review fix round 1,
// finding 3). The key is per server per UTC hour, the bucket server_slept
// uses: a second report of the same stop within the hour still collapses.
func TestStoppedNoBalanceNoticeForEachStop(t *testing.T) {
	o := &outbox{}
	clock := time.Date(2026, 9, 23, 10, 5, 0, 0, time.UTC)
	bn := testNotices(o, clock)
	bn.now = func() time.Time { return clock }
	ctx := context.Background()

	bn.stoppedNoBalance(ctx, "acc1", "srv-1") // 10:05, stopped at $0
	clock = clock.Add(35 * time.Minute)
	bn.stoppedNoBalance(ctx, "acc1", "srv-1") // 10:40, the same stop reported again
	if len(o.rows) != 1 {
		t.Fatalf("rows = %d, want 1 for one stop reported twice within the hour: %+v", len(o.rows), o.rows)
	}
	clock = time.Date(2026, 9, 23, 14, 20, 0, 0, time.UTC)
	bn.stoppedNoBalance(ctx, "acc1", "srv-1") // topped up, started, stopped again
	if len(o.rows) != 2 {
		t.Fatalf("rows = %d, want a second notice for the second stop: %+v", len(o.rows), o.rows)
	}
	if o.rows[0].DedupKey == o.rows[1].DedupKey {
		t.Fatalf("both stops share the key %q", o.rows[0].DedupKey)
	}
}

// A server the lookup cannot find (deleted since) still gets its stop
// notice, just without a name — the renderers fall back instead of guessing.
func TestStoppedNoBalanceNoticeWithoutTheServer(t *testing.T) {
	o := &outbox{}
	testNotices(o, noticeDay).stoppedNoBalance(context.Background(), "acc1", "srv-gone")
	if len(o.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(o.rows))
	}
	if _, ok := o.rows[0].Payload["hostname"]; ok {
		t.Fatalf("payload = %v, want no hostname for an unknown server", o.rows[0].Payload)
	}
}

// Raising the cap after it was reached makes the next hit a new event. The
// dedup key used to be account + month only, so after an owner raised a
// reached cap from $10 to $20, hitting $20 later that month was swallowed by
// the first row's key: no email, no DM, servers asleep until the 1st (review
// bill-11). Siblings stopped in the same sweep still collapse into one row.
func TestSpendCapRetriggersAfterRaise(t *testing.T) {
	o := &outbox{cap: 10_000_000}
	bn := testNotices(o, noticeDay)
	ctx := context.Background()
	bn.spendCapReached(ctx, "acc1", "srv-1", "2026-09")
	bn.spendCapReached(ctx, "acc1", "srv-2", "2026-09") // sibling in the same sweep
	o.cap = 20_000_000                                  // the owner raises the cap
	bn.spendCapReached(ctx, "acc1", "srv-1", "2026-09")

	if len(o.rows) != 2 {
		t.Fatalf("rows = %d, want 2 (one per cap reached): %+v", len(o.rows), o.rows)
	}
	if r := o.rows[0]; r.Kind != "spend_cap_reached" || r.Payload["capMicros"] != "10000000" {
		t.Errorf("first row = %+v, want spend_cap_reached at cap 10000000", r)
	}
	if r := o.rows[1]; r.Payload["capMicros"] != "20000000" || r.Payload["capUsd"] != "20.00" {
		t.Errorf("second row = %+v, want the raised cap 20000000 / 20.00", r)
	}
}

// A cap cleared between the meter's check and the notice, or one that cannot
// be read, sends nothing: there is no honest figure to show.
func TestSpendCapReachedNeedsAReadableCap(t *testing.T) {
	o := &outbox{cap: 0}
	bn := testNotices(o, noticeDay)
	bn.spendCapReached(context.Background(), "acc1", "srv-1", "2026-09")
	o.cap, o.capErr = 10_000_000, errors.New("db down")
	bn.spendCapReached(context.Background(), "acc1", "srv-1", "2026-09")
	if len(o.rows) != 0 {
		t.Fatalf("rows = %+v, want none", o.rows)
	}
}

// The 80% warning reaches the owner once per account, month and cap: the
// meter reports it on every sweep while spend sits between 80% and the cap.
// A raised cap, or a new month, can warn again. The payload carries the real
// spend and cap, never a rounded percentage.
func TestSpendCapWarningOncePerMonthAndCap(t *testing.T) {
	o := &outbox{}
	bn := testNotices(o, noticeDay)
	ctx := context.Background()
	w := billing.SpendCapWarning{AccountID: "acc1", ServerID: "srv-1", MonthKey: "2026-09",
		SpentMicros: 8_300_000, CapMicros: 10_000_000}
	bn.spendCapWarning(ctx, w)
	w.SpentMicros = 9_100_000 // a later sweep, same cap
	bn.spendCapWarning(ctx, w)
	w.CapMicros, w.SpentMicros = 20_000_000, 16_000_000 // the owner raised the cap
	bn.spendCapWarning(ctx, w)
	w.MonthKey, w.SpentMicros = "2026-10", 16_500_000
	bn.spendCapWarning(ctx, w)

	if len(o.rows) != 3 {
		t.Fatalf("rows = %d, want 3: %+v", len(o.rows), o.rows)
	}
	r := o.rows[0]
	if r.Kind != "spend_cap_warning" || r.AccountID != "acc1" || r.ServerID != "srv-1" {
		t.Fatalf("row = %+v, want a spend_cap_warning row for acc1/srv-1", r)
	}
	for k, want := range map[string]string{
		"spentMicros": "8300000", "spentUsd": "8.30", "capMicros": "10000000", "capUsd": "10.00",
	} {
		if r.Payload[k] != want {
			t.Errorf("payload[%s] = %q, want %q (payload %v)", k, r.Payload[k], want, r.Payload)
		}
	}
}

// hibernateFunc adapts a func to billing.Hibernator.
type hibernateFunc func(ctx context.Context, id string) error

func (f hibernateFunc) Hibernate(ctx context.Context, id string) error { return f(ctx, id) }

// A biller's stop counts as a billing stop for exactly as long as its
// Hibernate call runs — which is when the lifecycle controller fires
// OnTransition(HIBERNATED), synchronously from stopLocked — so that hook can
// leave out the server_slept DM ("it wakes on the next join", which the wake
// gate would refuse after a $0, spend-cap or free-grant stop). An idle stop
// of the same server, not made through the billers, still gets its DM.
func TestBillingStopsMarkOnlyTheBillersOwnStop(t *testing.T) {
	stops := &billingStops{}
	var sawBillingStop []bool
	controller := hibernateFunc(func(_ context.Context, id string) error {
		sawBillingStop = append(sawBillingStop, stops.active(id)) // what OnTransition would read
		return nil
	})
	billers := stops.hibernator(controller)

	if err := billers.Hibernate(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	if err := controller.Hibernate(context.Background(), "s1"); err != nil { // the idle monitor's stop
		t.Fatal(err)
	}
	if len(sawBillingStop) != 2 || !sawBillingStop[0] || sawBillingStop[1] {
		t.Fatalf("billing stop seen during [billers' stop, idle stop] = %v, want [true false]", sawBillingStop)
	}
	if stops.active("s1") {
		t.Fatal("the mark outlived the billers' stop call")
	}
}

// A stop that fails still clears the mark, so a later idle sleep of that
// server is not mistaken for a billing stop.
func TestBillingStopsClearTheMarkWhenTheStopFails(t *testing.T) {
	stops := &billingStops{}
	failing := stops.hibernator(hibernateFunc(func(context.Context, string) error { return errors.New("docker hiccup") }))
	if err := failing.Hibernate(context.Background(), "s1"); err == nil {
		t.Fatal("want the stop's error passed through")
	}
	if stops.active("s1") {
		t.Fatal("a failed stop left the server marked")
	}
}

// lifeStore is a lifecycle.ServerStore over a map — enough for a real
// controller's Hibernate.
type lifeStore struct {
	mu   sync.Mutex
	recs map[string]lifecycle.ServerRecord
}

func (s *lifeStore) Get(id string) (lifecycle.ServerRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[id]
	return r, ok
}

func (s *lifeStore) SetState(id string, st lifecycle.State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recs[id]
	r.State = st
	s.recs[id] = r
}

func (s *lifeStore) RunningAllocation() (int, int)              { return 0, 0 }
func (s *lifeStore) RunningAllocationForNode(string) (int, int) { return 0, 0 }

// transitionOutbox records what the transition notices write.
type transitionOutbox struct {
	rows   []store.Notification
	events []store.ServerEvent
}

func (o *transitionOutbox) InsertNotification(_ context.Context, n store.Notification) error {
	o.rows = append(o.rows, n)
	return nil
}

func (o *transitionOutbox) RecordServerEvent(_ context.Context, e store.ServerEvent) error {
	o.events = append(o.events, e)
	return nil
}

// testTransitions builds the OnTransition notices over o. Their store work is
// queued, and run() executes it later — after the Hibernate that fired the
// hook has returned, as the production goroutine may.
func testTransitions(o *transitionOutbox, stops *billingStops) (tn transitionNotices, run func()) {
	var pending []func(ctx context.Context)
	tn = transitionNotices{
		st: o,
		server: func(_ context.Context, id string) (store.Server, bool) {
			if id != "s1" {
				return store.Server{}, false
			}
			return store.Server{ID: id, AccountID: "acc1", Hostname: "survival-1", WakeOnJoin: true}, true
		},
		stops: stops,
		now:   func() time.Time { return noticeDay },
		spawn: func(fn func(ctx context.Context)) { pending = append(pending, fn) },
	}
	return tn, func() {
		for _, fn := range pending {
			fn(context.Background())
		}
		pending = nil
	}
}

// A biller's stop sends no server_slept DM; an idle stop of the same server
// does. Driven through a real lifecycle controller, which fires
// OnTransition(HIBERNATED) from inside Hibernate, wrapped the way main.go
// wraps it for the billers. The notices' store work runs only after
// Hibernate has returned, when the billers' mark is already gone — so the
// hook must read the mark synchronously. Moving that read into the goroutine
// would bring back the false "it wakes on the next join" DM after a $0, cap
// or free-grant stop, and fails here (review fix round 1, finding 5).
func TestBillingStopSendsNoSleepDM(t *testing.T) {
	ctx := context.Background()
	o := &transitionOutbox{}
	stops := &billingStops{}
	tn, run := testTransitions(o, stops)
	ls := &lifeStore{recs: map[string]lifecycle.ServerRecord{
		"s1": {ID: "s1", Container: "mc_s1", State: lifecycle.StateRunning},
	}}
	ctrl := lifecycle.NewController(ls, lifecycle.NewFakeEngine(), nil, lifecycle.ControllerConfig{OnTransition: tn.hook})

	if err := stops.hibernator(ctrl).Hibernate(ctx, "s1"); err != nil { // the meter's or flat biller's stop
		t.Fatal(err)
	}
	run()
	if len(o.rows) != 0 {
		t.Fatalf("billing stop: rows = %+v, want no server_slept", o.rows)
	}
	if len(o.events) != 1 || o.events[0].Kind != "state.hibernated" || o.events[0].ServerID != "s1" {
		t.Fatalf("billing stop: events = %+v, want the forensic state.hibernated for s1 still recorded", o.events)
	}

	ls.SetState("s1", lifecycle.StateRunning)         // woken again later
	if err := ctrl.Hibernate(ctx, "s1"); err != nil { // the idle monitor's stop, not through the billers
		t.Fatal(err)
	}
	run()
	if len(o.rows) != 1 {
		t.Fatalf("idle stop: rows = %+v, want one server_slept", o.rows)
	}
	if r := o.rows[0]; r.Kind != "server_slept" || r.AccountID != "acc1" || r.ServerID != "s1" ||
		r.Payload["hostname"] != "survival-1" || r.Payload["wakeOnJoin"] != "true" ||
		r.DedupKey != "server_slept:s1:2026-09-23T20" {
		t.Fatalf("idle stop row = %+v, want server_slept for acc1/s1 with hostname, wakeOnJoin and the hourly key", r)
	}
	if len(o.events) != 2 || o.events[1].Kind != "state.hibernated" {
		t.Fatalf("idle stop: events = %+v, want a second state.hibernated", o.events)
	}
}

// The rest of the hook, moved out of main.go unchanged: a wake is
// server_woke (and state.running), other states and unknown servers write
// nothing.
func TestTransitionNoticesKinds(t *testing.T) {
	o := &transitionOutbox{}
	tn, run := testTransitions(o, &billingStops{})
	tn.hook("s1", lifecycle.StateRunning)
	tn.hook("s1", lifecycle.StateStopping)
	tn.hook("gone", lifecycle.StateHibernated)
	run()
	if len(o.rows) != 1 || o.rows[0].Kind != "server_woke" || o.rows[0].DedupKey != "server_woke:s1:2026-09-23T20" {
		t.Fatalf("rows = %+v, want one server_woke for s1 with the hourly key", o.rows)
	}
	if len(o.events) != 1 || o.events[0].Kind != "state.running" {
		t.Fatalf("events = %+v, want one state.running", o.events)
	}
}

// main wires one billingStops into both billers and the lifecycle hook: the
// meter and the flat biller stop through billStops.hibernator(router), and
// OnTransition is the transitionNotices hook that reads the same billStops.
// Without either half a billing stop reads as an idle sleep and the
// "wakes on the next join" DM comes back (TestBillingStopSendsNoSleepDM
// covers the hook itself). main is not unit-testable, so this pins the
// wiring on its source, like TestBootLatchesHeldRenamesBeforeAnythingCanReconcileOrWake.
func TestMainStopsBillersThroughBillingStops(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	isIdent := func(e ast.Expr, name string) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == name
	}
	// billStops.hibernator(router)
	isWrapped := func(e ast.Expr) bool {
		c, ok := e.(*ast.CallExpr)
		if !ok || len(c.Args) != 1 || !isIdent(c.Args[0], "router") {
			return false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "hibernator" && isIdent(sel.X, "billStops")
	}
	field := func(cl *ast.CompositeLit, key string) ast.Expr {
		for _, e := range cl.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok && isIdent(kv.Key, key) {
				return kv.Value
			}
		}
		return nil
	}
	seen, wrapped := map[string]int{}, map[string]int{}
	var onTransition []ast.Expr
	notices := map[string]*ast.CompositeLit{} // variable -> transitionNotices{...}
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			for _, name := range []string{"New", "NewFlatBiller"} {
				if callOf("billing", name)(v) {
					seen[name]++
					if len(v.Args) >= 2 && isWrapped(v.Args[1]) {
						wrapped[name]++
					}
				}
			}
		case *ast.CompositeLit:
			if sel, ok := v.Type.(*ast.SelectorExpr); ok && isIdent(sel.X, "lifecycle") && sel.Sel.Name == "ControllerConfig" {
				onTransition = append(onTransition, field(v, "OnTransition"))
			}
		case *ast.AssignStmt:
			if len(v.Lhs) == 1 && len(v.Rhs) == 1 {
				if cl, ok := v.Rhs[0].(*ast.CompositeLit); ok && isIdent(cl.Type, "transitionNotices") {
					if id, ok := v.Lhs[0].(*ast.Ident); ok {
						notices[id.Name] = cl
					}
				}
			}
		}
		return true
	})
	for _, name := range []string{"New", "NewFlatBiller"} {
		if seen[name] != 1 || wrapped[name] != 1 {
			t.Errorf("billing.%s calls in main.go = %d, stopping through billStops.hibernator(router) = %d — want exactly one, wrapped",
				name, seen[name], wrapped[name])
		}
	}
	if len(onTransition) != 1 || onTransition[0] == nil {
		t.Fatalf("lifecycle.ControllerConfig literals with OnTransition in main.go = %d, want exactly one", len(onTransition))
	}
	sel, ok := onTransition[0].(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "hook" {
		t.Fatal("OnTransition must be a transitionNotices' hook method (x.hook), so the billing-stop check stays under test")
	}
	recv, ok := sel.X.(*ast.Ident)
	if !ok || notices[recv.Name] == nil {
		t.Fatal("OnTransition's receiver is not a variable assigned a transitionNotices{...} literal in main")
	}
	if !isIdent(field(notices[recv.Name], "stops"), "billStops") {
		t.Fatalf("%s := transitionNotices{...} must carry stops: billStops — the set both billers mark", recv.Name)
	}
}

// flatLedger is a FlatStore over one wallet: each day charge comes off the
// balance, which may go negative, like store.ProcessFlatCharge.
type flatLedger struct {
	servers []store.Server
	balance int64
}

func (l *flatLedger) ListRunningServers(context.Context) ([]store.Server, error) {
	return l.servers, nil
}
func (l *flatLedger) ListActiveDiscounts(context.Context, time.Time) (map[string]int32, error) {
	return nil, nil
}
func (l *flatLedger) ProcessFlatCharge(_ context.Context, _, _, _ string, micros, _ int64) (bool, int64, error) {
	l.balance -= micros
	return true, l.balance, nil
}
func (l *flatLedger) GetWallet(_ context.Context, accountID string) (store.Wallet, error) {
	return store.Wallet{AccountID: accountID, BalanceMicros: l.balance}, nil
}

// sweepOnce runs one flat-biller sweep: Run sweeps immediately, then returns
// on the already-cancelled context.
func sweepOnce(f *billing.FlatBiller) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.Run(ctx)
}

// emailFor hands the outbox rows to the email worker as an unlinked account's
// pending deliveries and returns what the owner was sent.
func emailFor(t *testing.T, o *outbox) []struct{ to, subject, text string } {
	t.Helper()
	var rows []store.PendingDelivery
	for i, n := range o.rows {
		rows = append(rows, store.PendingDelivery{ID: int64(i + 1), AccountID: n.AccountID, Kind: n.Kind,
			ServerID: n.ServerID, Payload: n.Payload, Email: "owner@example.com"})
	}
	m := &fakeMailer{}
	deliverEmailNotifications(context.Background(), rows, testDeps(m), nil)
	return m.sent
}

// End to end for a flat-only account, the review's repro (bill-02): one
// 16 GB flat server ($1.60/day) with $1.00 left. The real flat biller charges
// the day, stops the server at -$0.60, and the owner gets an email naming it
// and saying what brings it back. Before this, nothing was sent at all.
func TestFlatOnlyAccountIsEmailedWhenItsServerStops(t *testing.T) {
	ledger := &flatLedger{servers: []store.Server{{ID: "srv-1", AccountID: "acc1", RamMB: 16384, Plan: "flat"}}, balance: 1_000_000}
	o := &outbox{}
	notices := testNotices(o, time.Now())
	var stopped []string
	stops := &billingStops{}
	flat := billing.NewFlatBiller(ledger, stops.hibernator(hibernateFunc(func(_ context.Context, id string) error {
		stopped = append(stopped, id)
		return nil
	})), 3_000_000)
	flat.SetNotify(func(ctx context.Context, n billing.LowBalanceNotice) { notices.lowBalance(ctx, n) })
	flat.SetOnEnforceStop(func(ctx context.Context, accountID, serverID string) {
		notices.stoppedNoBalance(ctx, accountID, serverID)
	})
	sweepOnce(flat)

	if len(stopped) != 1 || stopped[0] != "srv-1" {
		t.Fatalf("stopped = %v, want [srv-1]", stopped)
	}
	sent := emailFor(t, o)
	if len(sent) != 1 {
		t.Fatalf("emails = %+v, want exactly the stop email", sent)
	}
	for _, want := range []string{"survival-1", "reached $0", "above $0", "a player join"} {
		if !strings.Contains(sent[0].text, want) {
			t.Errorf("stop email missing %q:\n%s", want, sent[0].text)
		}
	}
}

// The warning leg of the same chain: the flat biller's runway notice becomes
// an email with the balance it was computed from and the estimate. The
// account also runs a 16 GB metered server (192 000 µ$/h), so after the
// $1.60 day charge the $1.40 left runs out within hours at any time of day.
func TestFlatBillerWarningReachesTheOwnersEmail(t *testing.T) {
	ledger := &flatLedger{servers: []store.Server{
		{ID: "srv-1", AccountID: "acc1", RamMB: 16384, Plan: "flat"},
		{ID: "srv-2", AccountID: "acc1", RamMB: 16384, Plan: "metered"},
	}, balance: 3_000_000}
	o := &outbox{}
	notices := testNotices(o, time.Now())
	flat := billing.NewFlatBiller(ledger, hibernateFunc(func(context.Context, string) error { return nil }), 3_000_000)
	flat.SetMeteredRate(12_000)
	flat.SetNotify(func(ctx context.Context, n billing.LowBalanceNotice) { notices.lowBalance(ctx, n) })
	sweepOnce(flat)

	sent := emailFor(t, o)
	if len(sent) != 1 {
		t.Fatalf("emails = %+v, want exactly the low-balance email", sent)
	}
	for _, want := range []string{"$1.40", "If the servers running now keep running, it runs out in about"} {
		if !strings.Contains(sent[0].text, want) {
			t.Errorf("warning email missing %q:\n%s", want, sent[0].text)
		}
	}
}
