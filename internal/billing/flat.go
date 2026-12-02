package billing

import (
	"context"
	"fmt"
	"log"
	"time"

	"mchost/internal/store"
)

// FlatStore is the store surface the flat biller needs. It reuses the meter's
// listing shape ([]store.Server, which carries Plan) so *store.Store satisfies
// both interfaces.
type FlatStore interface {
	ListRunningServers(ctx context.Context) ([]store.Server, error)
	// ProcessFlatCharge debits micros (the charged amount) and records listMicros
	// (the same day at list price) on the ledger row — ADR-0076.
	ProcessFlatCharge(ctx context.Context, eventID, accountID, serverID string, micros, listMicros int64) (charged bool, balance int64, err error)
	// ListActiveDiscounts returns accountID -> bps for partner discounts
	// active at now (ADR-0076).
	ListActiveDiscounts(ctx context.Context, now time.Time) (map[string]int32, error)
	// GetWallet reads the account's balance — for the follow-up of a stop
	// whose call returned an error (stopFollowUp), which only announces a
	// wallet still at or under $0.
	GetWallet(ctx context.Context, accountID string) (store.Wallet, error)
}

// FlatBiller charges running flat-plan servers once per UTC calendar day and
// enforces at balance<=0, telling the owner before (notify, by runway) and
// when (onEnforceStop) it does. Stopped flat servers are not charged
// (honesty: you don't pay for a day your server never ran; a mid-day start
// pays the full day — accepted simplification).
type FlatBiller struct {
	store FlatStore
	hib   Hibernator
	// rate is the flat price in µ$ per GB-month (e.g. $3 -> 3_000_000).
	rate int64
	now  func() time.Time // injectable for tests
	// nodeDown is an optional predicate that returns true when a data-plane node
	// is considered unreachable (heartbeat timeout). When non-nil and nodeDown
	// returns true for a server's node, that server is skipped entirely — no
	// charge AND no enforce — mirroring the metered meter's behaviour so users
	// are not billed for unverifiable uptime on a down node.
	// nil → never skip (zero-regression for single-node deployments).
	nodeDown func(nodeID string) bool
	// frozen is an optional predicate that returns true when an account has
	// been frozen by an operator (admin-ops, slice 3). When non-nil and frozen
	// returns true for a server's account, that server is skipped entirely — no
	// charge AND no enforce (honesty: a suspended account gets no service, so
	// it isn't billed for a day it can't run either). The predicate is expected
	// to fail OPEN on a store error (returns false = not frozen): a missed
	// skip-day is better than silently never billing an account again.
	// nil → never skip (zero-regression, matches nodeDown).
	frozen func(ctx context.Context, accountID string) bool
	// onTick is the dead-man-switch hook fired at the end of each successful
	// sweep (ADR-0030). nil → off.
	onTick func()
	// meteredRate (µ$/GB-hour) prices the account's running metered servers
	// into the runway — the meter charges them, but the balance they drain is
	// the same one the next flat charge needs. 0 leaves them out.
	meteredRate int64
	// notify is the low-balance warning hook, by runway (see runway.go and
	// Meter.SetNotify). nil → off.
	notify func(ctx context.Context, n LowBalanceNotice)
	// onEnforceStop fires when the biller has stopped a server because the
	// balance is at or under $0 — the flat twin of Meter.SetOnEnforceStop,
	// so an owner learns why an always-on server went down. nil → off.
	onEnforceStop func(ctx context.Context, accountID, serverID string)
	// stops follows up the $0 stops whose call returned an error
	// (SetServerState), so their notice is not lost when the stop lands anyway.
	stops stopFollowUp
}

// NewFlatBiller creates a FlatBiller charging rateMicrosPerGBMonth µ$/GB-month.
func NewFlatBiller(store FlatStore, hib Hibernator, rateMicrosPerGBMonth int64) *FlatBiller {
	return &FlatBiller{store: store, hib: hib, rate: rateMicrosPerGBMonth, now: time.Now}
}

// SetNodeDown wires the optional node-down predicate. When fn returns true for
// a server's NodeID the biller skips both charge and enforce for that server.
// Must be called before Run (no locking).
func (f *FlatBiller) SetNodeDown(fn func(nodeID string) bool) {
	f.nodeDown = fn
}

// SetFrozen wires the optional account-frozen predicate (admin-ops, slice 3).
// When fn returns true for a server's AccountID, the biller skips both charge
// and enforce for that server. Must be called before Run (no locking).
func (f *FlatBiller) SetFrozen(fn func(ctx context.Context, accountID string) bool) {
	f.frozen = fn
}

// SetOnTick wires a dead-man-switch hook fired at the end of each SUCCESSFUL
// sweep (ADR-0030). A money-critical loop that silently stalls would otherwise
// be invisible; a missing ping trips the Healthchecks monitor. nil = off.
func (f *FlatBiller) SetOnTick(fn func()) { f.onTick = fn }

// SetMeteredRate gives the biller the metered price (µ$/GB-hour) so an
// account's running metered servers count toward its runway. Must be called
// before Run (no locking).
func (f *FlatBiller) SetMeteredRate(rateMicrosPerGBHour int64) { f.meteredRate = rateMicrosPerGBHour }

// SetNotify wires the low-balance warning hook: once per account per sweep
// while the account's runway is under lowRunwayWindow (the producer dedups
// by tier and run-out day). Must be called before Run (no locking). nil = off.
func (f *FlatBiller) SetNotify(fn func(ctx context.Context, n LowBalanceNotice)) { f.notify = fn }

// SetOnEnforceStop wires a hook that fires once the biller has stopped a
// server for a balance at or under $0 (only when the stop succeeded). Must be
// called before Run (no locking). nil = off.
func (f *FlatBiller) SetOnEnforceStop(fn func(ctx context.Context, accountID, serverID string)) {
	f.onEnforceStop = fn
}

// dailyMicros is the per-day charge — delegates to the exported DailyMicros
// so the biller and the API resize/quote paths share one price formula.
func (f *FlatBiller) dailyMicros(ramMB int) int64 {
	return DailyMicros(ramMB, f.rate)
}

// tick charges every running flat server for the current UTC day (idempotent
// per day via the store's eventID dedup) and hibernates any whose balance is
// <=0 — including when today's charge was a duplicate (charged=false), so a
// flat server woken with an empty wallet never runs free.
func (f *FlatBiller) tick(ctx context.Context) {
	servers, err := f.store.ListRunningServers(ctx)
	if err != nil {
		log.Printf("flat biller: list: %v", err)
		return
	}
	day := f.now().UTC().Format("2006-01-02")
	// Partner discounts (ADR-0076), one read per sweep. A failed read aborts
	// the sweep rather than charging list price: the hourly loop retries and
	// the day's dedup key is still unclaimed, so nothing is lost — while a
	// partner charged full price would be a wrong number on their statement.
	discounts, err := f.store.ListActiveDiscounts(ctx, f.now())
	if err != nil {
		log.Printf("flat biller: discounts: %v (sweep aborted)", err)
		return
	}
	// Runway inputs, once per sweep: every account's spend rate from what is
	// running now, skipping servers on a down node (not charged right now).
	now := f.now()
	// Last sweep's $0 stops whose call returned an error: announce the ones
	// now seen stopped (stopFollowUp), before this sweep's own checks.
	f.stops.settle(ctx, now, servers, f.announceStop)
	var burns map[string]burn
	if f.notify != nil {
		burns = burnByAccount(servers, discounts, f.meteredRate, f.rate,
			func(s store.Server) bool { return f.nodeDown != nil && f.nodeDown(s.NodeID) })
	}
	// after[acct] is the account's balance after its last charge this sweep:
	// the runway is judged once all of today's charges have landed, or an
	// account whose second server's charge is still to come looks safer than
	// it is.
	type lastCharge struct {
		serverID string // the account's first charged server, named in the notice
		balance  int64
	}
	after := map[string]*lastCharge{}
	var order []string // accounts in charge order, for a deterministic sweep
	for _, srv := range servers {
		if srv.Plan != "flat" {
			continue
		}
		// Honest billing: if the node running this server is currently unreachable
		// (heartbeat timeout), skip both charge and enforce. We cannot verify the
		// server is actually running, so we don't charge — and we don't hibernate
		// it either, since the agent can't receive the instruction.
		if f.nodeDown != nil && f.nodeDown(srv.NodeID) {
			continue
		}
		// Frozen-account skip (admin-ops, slice 3): a suspended account gets no
		// service, so no charge either (honesty) — and no enforce, since there's
		// nothing to hibernate on its behalf.
		if f.frozen != nil && f.frozen(ctx, srv.AccountID) {
			continue // suspended account: no service, no charge (honesty)
		}
		// Comped account (100 %, store.CompBps): no charge and no stop at a
		// $0 wallet — same rule as the meter.
		if store.IsComp(discounts[srv.AccountID]) {
			continue
		}
		list := f.dailyMicros(srv.RamMB)
		charge := Discounted(list, discounts[srv.AccountID])
		if charge <= 0 {
			// Two very different faults land here and the log must not blame the
			// wrong one. list == 0 means the PRICE formula produced nothing —
			// flatRatePerGbMonthUsd missing or zero in the config, in which case
			// every flat server on this box is running free and no discount is
			// involved at all. Only with a real list price can the discount be
			// what ate the charge, and a comp (bps >= 10000) is skipped above. Either way: skip rather than write a
			// zero charge row.
			if list <= 0 {
				log.Printf("flat biller: %s: list price is 0 (check flatRatePerGbMonthUsd) — skipped", srv.ID)
			} else {
				log.Printf("flat biller: %s: discounted charge is 0 (bps %d) — skipped", srv.ID, discounts[srv.AccountID])
			}
			continue
		}
		ev := fmt.Sprintf("flat-day:%s:%s", srv.ID, day)
		charged, bal, err := f.store.ProcessFlatCharge(ctx, ev, srv.AccountID, srv.ID, charge, list)
		if err != nil {
			log.Printf("flat biller: charge %s: %v", srv.ID, err)
			continue
		}
		if charged {
			log.Printf("flat biller: charged %s for %s, balance %d µ$", srv.ID, day, bal)
		}
		if c, ok := after[srv.AccountID]; ok {
			c.balance = bal
		} else {
			after[srv.AccountID] = &lastCharge{serverID: srv.ID, balance: bal}
			order = append(order, srv.AccountID)
		}
		if bal <= 0 {
			if err := f.hib.Hibernate(ctx, srv.ID); err != nil {
				log.Printf("flat biller: stop %s at balance %d µ$: %v (retried next sweep while it runs)", srv.ID, bal, err)
				f.stops.note(srv, stopZeroBalance, "", now)
			} else if f.onEnforceStop != nil {
				f.onEnforceStop(ctx, srv.AccountID, srv.ID)
			}
		}
	}
	// Warn only while the balance is still positive: a stop has its own
	// notice, and warning on top of it would notify twice.
	for _, acct := range order {
		c := after[acct]
		if burns == nil || c.balance <= 0 {
			continue
		}
		if d, ok := runOut(c.balance, burns[acct], now, lowRunwayWindow, flatSweepEvery); ok {
			f.notify(ctx, LowBalanceNotice{AccountID: acct, ServerID: c.serverID,
				BalanceMicros: c.balance, Runway: d, Tier: lowRunwayTier(d), At: now})
		}
	}
	// Dead-man-switch: the daily sweep completed — signal liveness (ADR-0030).
	if f.onTick != nil {
		f.onTick()
	}
}

// flatSweepEvery is the flat biller's sweep period. A UTC day's charge lands
// on the first sweep at or after 00:00, which is also when the runway
// estimate places it (runOut's flatSweep).
const flatSweepEvery = time.Hour

// Run ticks hourly until ctx is cancelled, with an immediate first tick. The
// per-day dedup makes the frequency safe, and hourly keeps the "woke with an
// empty wallet" window short.
func (f *FlatBiller) Run(ctx context.Context) {
	t := time.NewTicker(flatSweepEvery)
	defer t.Stop()
	f.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.tick(ctx)
		}
	}
}
