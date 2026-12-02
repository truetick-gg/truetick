package billing

import (
	"context"
	"log"
	"time"

	"mchost/internal/store"
)

// BillingStore is the subset of *store.Store the meter needs.
type BillingStore interface {
	ListRunningServers(ctx context.Context) ([]store.Server, error)
	DebitAndLog(ctx context.Context, accountID, serverID string, amountMicros, listMicros int64) (newBalance int64, err error)
	GetWallet(ctx context.Context, accountID string) (store.Wallet, error)
	// IncrFreeAwakeAndGet adds deltaSeconds to the account's free-tier monthly
	// awake-grant counter (keyed by monthKey, 'YYYY-MM' UTC) and returns the
	// running total for that month. Free-plan servers accrue against this
	// counter instead of the wallet (see tick's free branch).
	IncrFreeAwakeAndGet(ctx context.Context, accountID, monthKey string, deltaSeconds int64) (int64, error)
	// SpendCap returns the account's monthly metered-spend ceiling in µ$
	// (0 = disabled). Metered-only enforcement (see tick's spend-cap block).
	SpendCap(ctx context.Context, accountID string) (int64, error)
	// MonthSpend returns the account's metered accrual spend since the start
	// of the current UTC calendar month, as a positive µ$ figure.
	MonthSpend(ctx context.Context, accountID string) (int64, error)
	// ListActiveDiscounts returns accountID -> bps for partner discounts
	// active at now (ADR-0076).
	ListActiveDiscounts(ctx context.Context, now time.Time) (map[string]int32, error)
}

// Hibernator stops a server (satisfied by *lifecycle.controller).
type Hibernator interface {
	Hibernate(ctx context.Context, id string) error
}

// MeterConfig holds the metering parameters.
type MeterConfig struct {
	Interval time.Duration
	// RateMicrosPerGBHour is the price in µ$ per GB-hour. Kept at GB-HOUR
	// granularity (not GB-second) so the single division happens last in
	// cost() — converting to a per-second integer up front truncates the
	// fractional µ$/sec and silently under-charges (~10% at $0.012/GB-hr).
	RateMicrosPerGBHour int64
	// LowBalanceMicros switches the low-balance warning (Notify): > 0 on,
	// <= 0 off (config lowBalanceMicros: -1). The warning itself goes by
	// runway, not by this amount — see runway.go.
	LowBalanceMicros int64
	// NodeDown is an optional predicate that returns true when a data-plane node
	// is considered unreachable (heartbeat timeout). When non-nil and NodeDown
	// returns true for a server's node, that server is skipped entirely — no
	// debit AND no enforce — so users are not charged for unverifiable uptime.
	// nil → never skip (zero-regression for single-node deployments).
	NodeDown func(nodeID string) bool
	// FreeGrantSeconds is the monthly free-tier awake-seconds grant per
	// account (cmd/controlplane config's FreeGrantHours * 3600). Free-plan
	// servers accrue against this via IncrFreeAwakeAndGet instead of the
	// wallet; reaching or exceeding it hibernates the server + fires
	// onGrantExhausted. The `<= 0` branch below is a DEFENSIVE GUARD only —
	// NOT the feature kill switch. validateLoaded defaults FreeGrantHours
	// 0->20, so 0 should not reach here in normal operation; the actual
	// kill switch for the free tier is dataPlane.freePoolCores=0 (gates
	// server creation and wake admission upstream of the meter).
	FreeGrantSeconds int64
}

// Meter periodically debits running servers' accounts and hibernates
// those whose balance goes non-positive.
type Meter struct {
	st                BillingStore
	hib               Hibernator
	cfg               MeterConfig
	notify            func(ctx context.Context, n LowBalanceNotice)
	onTick            func()
	onEnforceStop     func(ctx context.Context, accountID, serverID string)
	onGrantExhausted  func(ctx context.Context, accountID, serverID, monthKey string)
	onSpendCapReached func(ctx context.Context, accountID, serverID, monthKey string)
	onSpendCapWarning func(ctx context.Context, w SpendCapWarning)
	now               func() time.Time // injectable for tests (free-tier month-key)
	// frozen is an optional predicate reporting that an operator froze the
	// account. Mirrors FlatBiller.frozen deliberately: a frozen account gets no
	// service, so it must get no charge. Without it the two billers answered the
	// same honesty question differently (audit 2026-08-27) — and freezing only
	// hibernates best-effort, so a metered server whose stop did not land kept
	// running AND kept being billed.
	//
	// The predicate is expected to fail OPEN (return false on a store error):
	// a missed freeze must not hand out free compute.
	frozen func(ctx context.Context, accountID string) bool
	// stops follows up the enforcement stops whose call returned an error
	// (SetServerState), so their notice is not lost when the stop lands anyway.
	stops stopFollowUp
}

// SetNotify wires the low-balance warning hook (nil = no notifications). It
// fires once per account per sweep while the account's runway — how long its
// balance lasts at the rate its running servers spend it — is under
// lowRunwayWindow; the producer dedups by tier and run-out day. Accounts running
// a flat server are the FlatBiller's to warn (see burn.flat).
func (m *Meter) SetNotify(fn func(ctx context.Context, n LowBalanceNotice)) {
	m.notify = fn
}

// spendCapWarnPercent is how much of the monthly spend cap has to be used
// before the owner is warned that the cap is close (review 2026-09-22,
// bill-11: the cap used to sleep servers with no warning at all).
const spendCapWarnPercent = 80

// SpendCapWarning is what the meter reports when an account's metered spend
// this UTC month reaches spendCapWarnPercent of its cap without reaching it.
type SpendCapWarning struct {
	AccountID   string
	ServerID    string // the server whose sweep read the spend
	MonthKey    string // monthKeyUTC of the sweep, same as onSpendCapReached's
	SpentMicros int64  // MonthSpend as read
	CapMicros   int64  // SpendCap as read — the cap the warning is about
}

// SetOnSpendCapWarning wires the 80%-of-cap warning hook. It fires at most
// once per account per sweep while spend is at or over spendCapWarnPercent of
// the cap and under the cap itself; nothing is stopped. The cap is only read
// while it is enforced (SetOnSpendCapReached wired), so the warning needs that
// hook too. The producer dedups by account, month and cap, so a raised cap
// can warn again. nil = off.
func (m *Meter) SetOnSpendCapWarning(fn func(ctx context.Context, w SpendCapWarning)) {
	m.onSpendCapWarning = fn
}

// SetOnEnforceStop wires a hook that fires exactly when the meter hibernates a
// server because its balance went non-positive (bal <= 0), i.e. zero-balance
// enforcement — NOT routine idle sleep (handled elsewhere, in lifecycle/idle,
// not in this file). Lets email notifications tell "you ran out of money"
// apart from normal scale-to-zero. nil = no hook (default).
func (m *Meter) SetOnEnforceStop(fn func(ctx context.Context, accountID, serverID string)) {
	m.onEnforceStop = fn
}

// SetOnTick wires a dead-man-switch hook fired at the end of each SUCCESSFUL
// sweep (ADR-0030). A cycle that aborts early (DB unreachable) does not fire it,
// so a Healthchecks monitor trips when the meter loop stalls or errors. nil = off.
func (m *Meter) SetOnTick(fn func()) { m.onTick = fn }

// SetOnGrantExhausted wires a hook that fires exactly when the meter
// hibernates a free-plan server because its monthly awake-grant total
// reached or exceeded FreeGrantSeconds. Distinct from onEnforceStop (wallet
// exhaustion) since free-plan servers never touch the wallet. Idempotence:
// hibernating an already-sleeping server is safe; deduping repeat
// notifications is the notification producer's job (Task 6). monthKey is the
// SAME value (monthKeyUTC(m.now())) the tick already used for this
// iteration's IncrFreeAwakeAndGet call — passed through rather than
// recomputed by the caller, so a dedup key built from it can never disagree
// with the counter it's reporting on (e.g. a near-midnight-UTC recompute
// landing in the next month). nil = no hook.
func (m *Meter) SetOnGrantExhausted(fn func(ctx context.Context, accountID, serverID, monthKey string)) {
	m.onGrantExhausted = fn
}

// SetOnSpendCapReached wires a hook that fires exactly when the meter
// hibernates a metered-plan server because its account's monthly metered
// spend (MonthSpend) reached or exceeded its configured SpendCap. Flat and
// free-plan servers never reach this check (they `continue` earlier in
// tick). monthKey is the SAME value (monthKeyUTC(m.now())) used elsewhere in
// this tick, passed through for dedup consistency (see onGrantExhausted's
// doc for the same rationale). nil = spend-cap enforcement disabled (the
// branch does not execute at all — see tick). Idempotence: hibernating an
// already-sleeping server (e.g. also caught by balance-enforcement this same
// tick) is safe.
func (m *Meter) SetOnSpendCapReached(fn func(ctx context.Context, accountID, serverID, monthKey string)) {
	m.onSpendCapReached = fn
}

// New creates a new Meter with the given dependencies and configuration.
func New(st BillingStore, hib Hibernator, cfg MeterConfig) *Meter {
	return &Meter{st: st, hib: hib, cfg: cfg, now: time.Now}
}

// monthKeyUTC formats t as the free-tier grant's monthly bucket key
// ('YYYY-MM', UTC-normalized so a server's local clock never shifts a
// near-midnight tick into the wrong month's counter).
func monthKeyUTC(t time.Time) string {
	return t.UTC().Format("2006-01")
}

// SetFrozen wires the optional account-frozen predicate. Mirrors
// FlatBiller.SetFrozen; nil (unset) keeps the previous behaviour exactly.
func (m *Meter) SetFrozen(fn func(ctx context.Context, accountID string) bool) {
	m.frozen = fn
}

// cost returns the µ$ cost for ramMB running for one interval.
// (ramMB/1024) GB * (sec/3600) hr * rateMicrosPerGBHour, with the division
// done once at the end so the per-tick rate isn't truncated to an integer.
func (m *Meter) cost(ramMB int) int64 {
	sec := int64(m.cfg.Interval / time.Second)
	return int64(ramMB) * sec * m.cfg.RateMicrosPerGBHour / (1024 * 3600)
}

// tick charges all running servers once and hibernates any whose account balance went <= 0.
func (m *Meter) tick(ctx context.Context) {
	running, err := m.st.ListRunningServers(ctx)
	if err != nil {
		return
	}
	discounts, err := m.st.ListActiveDiscounts(ctx, m.now())
	if err != nil {
		log.Printf("meter: discounts: %v (tick skipped)", err)
		return
	}
	// Runway inputs, once per sweep: every account's spend rate from what is
	// running now, skipping what this sweep will not charge (a down node).
	// Accounts that run a flat server are the flat biller's to estimate (see
	// burn.flat), so the flat price does not matter here.
	now := m.now()
	// Last sweep's stops whose call returned an error: announce the ones now
	// seen stopped (stopFollowUp), before this sweep's own checks.
	m.stops.settle(ctx, now, running, m.announceStop)
	var burns map[string]burn
	if m.cfg.LowBalanceMicros > 0 && m.notify != nil {
		burns = burnByAccount(running, discounts, m.cfg.RateMicrosPerGBHour, 0,
			func(s store.Server) bool { return m.cfg.NodeDown != nil && m.cfg.NodeDown(s.NodeID) })
	}
	runwayChecked := map[string]bool{} // one runway check per account per sweep
	capWarned := map[string]bool{}     // one 80%-of-cap warning per account per sweep
	for _, srv := range running {
		// Flat-plan servers pay a daily rate via the FlatBiller, not GB-hours;
		// accruing here too would double-bill them.
		if srv.Plan == "flat" {
			continue
		}
		// Honest billing: if the node running this server is currently unreachable
		// (heartbeat timeout), skip both debit and enforce. We cannot verify the
		// server is actually running, so we don't charge — and we don't hibernate
		// it either, since the agent can't receive the instruction. The node-down
		// ticker will flip the node back to active once the agent recovers.
		if m.cfg.NodeDown != nil && m.cfg.NodeDown(srv.NodeID) {
			continue
		}
		// Same rule as the node-down gate above, for a different reason: a frozen
		// account is not being served, so it is not charged. Placed before the
		// free-plan branch so it covers every plan.
		if m.frozen != nil && m.frozen(ctx, srv.AccountID) {
			continue
		}
		// Free-plan servers accrue against the monthly awake-grant counter
		// instead of the wallet — never DebitAndLog/GetWallet for them.
		if srv.Plan == "free" {
			if m.cfg.FreeGrantSeconds <= 0 {
				// Defensive guard only (see MeterConfig.FreeGrantSeconds doc) —
				// NOT the feature kill switch.
				continue
			}
			intervalSeconds := int64(m.cfg.Interval / time.Second)
			monthKey := monthKeyUTC(m.now())
			total, err := m.st.IncrFreeAwakeAndGet(ctx, srv.AccountID, monthKey, intervalSeconds)
			if err != nil {
				// Fail-open: don't block the sweep on a counter-write hiccup.
				log.Printf("meter: free-tier incr for %s: %v", srv.ID, err)
				continue
			}
			if total >= m.cfg.FreeGrantSeconds {
				if err := m.hib.Hibernate(ctx, srv.ID); err != nil {
					m.stopErrored(srv, stopFreeGrant, monthKey, now, err)
				} else if m.onGrantExhausted != nil {
					m.onGrantExhausted(ctx, srv.AccountID, srv.ID, monthKey)
				}
			}
			continue
		}
		// Comped account (100 % discount, store.CompBps): nothing to charge,
		// and its wallet — empty or negative — is not a reason to stop it.
		// The flat biller skips it the same way (zero discounted charge).
		if store.IsComp(discounts[srv.AccountID]) {
			continue
		}
		list := m.cost(srv.RamMB)
		c := Discounted(list, discounts[srv.AccountID])
		var bal int64
		if c > 0 {
			var err error
			bal, err = m.st.DebitAndLog(ctx, srv.AccountID, srv.ID, c, list)
			if err != nil {
				continue
			}
		} else {
			// cost rounded below 1 µ$ this tick: don't charge (house eats the
			// fraction) but still read the balance so a non-positive wallet
			// can't ride free on tiny-RAM tiers.
			w, err := m.st.GetWallet(ctx, srv.AccountID)
			if err != nil {
				continue
			}
			bal = w.BalanceMicros
		}
		// Low-balance warning only for a still-positive wallet: a wallet at or
		// under zero is stopped below, and that stop has its own notice
		// (onEnforceStop) — warning here too would notify twice for one event.
		if bal > 0 && burns != nil && !burns[srv.AccountID].flat && !runwayChecked[srv.AccountID] {
			runwayChecked[srv.AccountID] = true
			if d, ok := runOut(bal, burns[srv.AccountID], now, lowRunwayWindow, 0); ok {
				m.notify(ctx, LowBalanceNotice{AccountID: srv.AccountID, ServerID: srv.ID,
					BalanceMicros: bal, Runway: d, Tier: lowRunwayTier(d), At: now})
			}
		}
		if bal <= 0 {
			if err := m.hib.Hibernate(ctx, srv.ID); err != nil {
				m.stopErrored(srv, stopZeroBalance, "", now, err)
			} else if m.onEnforceStop != nil {
				m.onEnforceStop(ctx, srv.AccountID, srv.ID)
			}
		}
		// Monthly spend cap (spec 2026-07-07): metered-only, fail-OPEN (a cap is a
		// user convenience, not a security gate — a read error must never punish the
		// user by sleeping their server). Computed state: cap>0 && monthSpend>=cap.
		if m.onSpendCapReached != nil { // wired only in control mode
			cap, err := m.st.SpendCap(ctx, srv.AccountID)
			if err != nil {
				log.Printf("spendcap: cap read %s: %v", srv.AccountID, err)
			} else if cap > 0 {
				spent, err := m.st.MonthSpend(ctx, srv.AccountID)
				if err != nil {
					log.Printf("spendcap: month spend %s: %v", srv.AccountID, err)
				} else if spent >= cap {
					mk := monthKeyUTC(m.now())
					if herr := m.hib.Hibernate(ctx, srv.ID); herr != nil {
						m.stopErrored(srv, stopSpendCap, mk, now, herr)
					} else {
						m.onSpendCapReached(ctx, srv.AccountID, srv.ID, mk)
					}
				} else if m.onSpendCapWarning != nil && !capWarned[srv.AccountID] && spent*100 >= cap*spendCapWarnPercent {
					capWarned[srv.AccountID] = true
					m.onSpendCapWarning(ctx, SpendCapWarning{AccountID: srv.AccountID, ServerID: srv.ID,
						MonthKey: monthKeyUTC(m.now()), SpentMicros: spent, CapMicros: cap})
				}
			}
		}
	}
	// Dead-man-switch: the sweep completed — signal liveness (ADR-0030).
	if m.onTick != nil {
		m.onTick()
	}
}

// Run ticks every Interval until ctx is cancelled.
func (m *Meter) Run(ctx context.Context) {
	t := time.NewTicker(m.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.tick(ctx)
		}
	}
}
