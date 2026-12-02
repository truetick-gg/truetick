package main

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"mchost/internal/billing"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// billingNoticeStore is the outbox surface the billing notices need.
type billingNoticeStore interface {
	InsertNotification(ctx context.Context, n store.Notification) error
	SpendCap(ctx context.Context, accountID string) (int64, error)
}

// billingNotices turns the billers' owner-facing hooks (internal/billing:
// Meter and FlatBiller) into notifications outbox rows, delivered by email
// (notify.go) and by the discordbot process. Each method is synchronous so a
// test can drive it; main.go runs them off the billing sweep with goNotice.
// Every row carries a dedup key: the billers report on every sweep, and the
// outbox's ON CONFLICT (dedup_key) DO NOTHING keeps the first.
type billingNotices struct {
	st     billingNoticeStore
	server func(ctx context.Context, id string) (store.Server, bool)
	now    func() time.Time
}

// goNotice runs fn off the caller's goroutine with its own 5 s budget: a slow
// lookup or INSERT must not serialize a billing sweep, and a dropped notice
// is logged, never retried (best-effort outbox).
func goNotice(fn func(ctx context.Context)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		fn(ctx)
	}()
}

// lowBalance records a low-balance warning, one per account per warning tier
// (24h, 2h) per run-out: the key is the UTC day the balance is projected to
// run out (At + Runway), so the billers' repeated reports about one run-out —
// including warnings on both sides of 00:00 UTC — collapse into one row,
// while a run-out moved to another day (a top-up) warns again. The payload
// carries the balance and the runway computed together, so the email and the
// DM show one consistent pair — both render the µ$, rounded to the cent the
// same way. balanceUsd (float "%.2f", which can be a cent lower) keeps the
// payload's older shape; no current renderer reads it for a row that has
// balanceMicros.
func (b billingNotices) lowBalance(ctx context.Context, n billing.LowBalanceNotice) {
	srv, _ := b.server(ctx, n.ServerID)
	at := n.At
	if at.IsZero() { // no biller clock: a year-1 key would swallow every later warning
		at = b.now()
	}
	day := at.Add(n.Runway).UTC().Format("2006-01-02")
	tier := fmt.Sprintf("%dh", int(n.Tier/time.Hour))
	if err := b.st.InsertNotification(ctx, store.Notification{
		AccountID: n.AccountID,
		Kind:      "low_balance",
		ServerID:  n.ServerID,
		Payload: map[string]string{
			"hostname":      srv.Hostname,
			"balanceUsd":    fmt.Sprintf("%.2f", float64(n.BalanceMicros)/1_000_000),
			"balanceMicros": strconv.FormatInt(n.BalanceMicros, 10),
			"runwayMinutes": strconv.FormatInt(int64(n.Runway/time.Minute), 10),
		},
		DedupKey: "low_balance:" + n.AccountID + ":" + day + ":" + tier,
	}); err != nil {
		log.Printf("notify low_balance %s: %v", n.AccountID, err)
	}
}

// stoppedNoBalance records that a biller stopped a server because the balance
// reached $0 — distinct from an idle sleep, which is not money-related. The
// payload names the server and says whether a player joining can start it
// again (wake-on-join), which is what the stop copy has to get right. One row
// per server per UTC hour — the bucket server_slept uses — so a stop reported
// twice collapses, while a later stop the same day (after a small top-up and
// a restart) is announced too: it gets no server_slept DM either.
func (b billingNotices) stoppedNoBalance(ctx context.Context, accountID, serverID string) {
	payload := map[string]string{}
	if srv, ok := b.server(ctx, serverID); ok {
		payload["hostname"] = srv.Hostname
		payload["wakeOnJoin"] = strconv.FormatBool(srv.WakeOnJoin)
	}
	hour := b.now().UTC().Format("2006-01-02T15")
	if err := b.st.InsertNotification(ctx, store.Notification{
		AccountID: accountID,
		Kind:      "server_stopped_no_balance",
		ServerID:  serverID,
		Payload:   payload,
		DedupKey:  "stopped:" + serverID + ":" + hour,
	}); err != nil {
		log.Printf("notify server_stopped_no_balance %s: %v", accountID, err)
	}
}

// spendCapReached records that the meter stopped an account's metered
// servers at its monthly spend cap — a user-set ceiling, checked
// independently of the wallet balance. The cap is account-scoped
// (store.SpendCap/MonthSpend key on accountID), so the row is too: several
// servers stopped in one sweep are one event, and no single hostname belongs
// in the payload (email.SpendCapReachedContent's copy is account-level
// plural). monthKey is the meter's own (monthKeyUTC of the sweep), so the key
// can never disagree with the spend it reports on. The hook carries no cap,
// so it is re-read here; a read error means we don't honestly know the cap
// right now, so nothing is sent rather than an invented or stale figure.
func (b billingNotices) spendCapReached(ctx context.Context, accountID, serverID, monthKey string) {
	cap, err := b.st.SpendCap(ctx, accountID)
	if err != nil {
		log.Printf("notify spend_cap_reached %s: cap read: %v", accountID, err)
		return
	}
	if cap <= 0 {
		// Cap cleared between the meter's check and this re-read (a benign
		// race, not an error) — nothing honest to show.
		return
	}
	if err := b.st.InsertNotification(ctx, store.Notification{
		AccountID: accountID,
		Kind:      "spend_cap_reached",
		ServerID:  serverID,
		Payload: map[string]string{
			"capMicros": strconv.FormatInt(cap, 10),
			"capUsd":    fmt.Sprintf("%.2f", float64(cap)/1_000_000),
		},
		// The cap is part of the key: once an owner raises a reached cap,
		// reaching the new one is a new event, not a repeat of the first.
		DedupKey: "spendcap:" + accountID + ":" + monthKey + ":" + strconv.FormatInt(cap, 10),
	}); err != nil {
		log.Printf("notify spend_cap_reached %s: %v", accountID, err)
	}
}

// spendCapWarning records that an account's metered spend this month reached
// 80% of its spend cap (billing.SpendCapWarning) — nothing was stopped. One
// row per account, month and cap, so raising the cap can warn again. Spend
// and cap are the figures the meter read, carried as µ$ — which the email
// and the DM render, to the same cent — and pre-formatted like
// spend_cap_reached's older rows.
func (b billingNotices) spendCapWarning(ctx context.Context, w billing.SpendCapWarning) {
	if err := b.st.InsertNotification(ctx, store.Notification{
		AccountID: w.AccountID,
		Kind:      "spend_cap_warning",
		ServerID:  w.ServerID,
		Payload: map[string]string{
			"spentMicros": strconv.FormatInt(w.SpentMicros, 10),
			"spentUsd":    fmt.Sprintf("%.2f", float64(w.SpentMicros)/1_000_000),
			"capMicros":   strconv.FormatInt(w.CapMicros, 10),
			"capUsd":      fmt.Sprintf("%.2f", float64(w.CapMicros)/1_000_000),
		},
		DedupKey: "spendcap-warn:" + w.AccountID + ":" + w.MonthKey + ":" + strconv.FormatInt(w.CapMicros, 10),
	}); err != nil {
		log.Printf("notify spend_cap_warning %s: %v", w.AccountID, err)
	}
}

// billingStops remembers which servers a biller is stopping right now, so the
// lifecycle's OnTransition hook can tell an enforcement stop from an idle
// sleep. A $0-balance, spend-cap or free-grant stop has its own notice saying
// why and what brings the server back; the idle-sleep DM (server_slept) would
// add "it wakes on the next join", which the wake gate refuses until then.
type billingStops struct {
	mu  sync.Mutex
	ids map[string]int // server id -> billing stop calls in flight
}

// hibernator wraps the billers' Hibernator. A server counts as billing-stopped
// for exactly as long as the stop call runs, which covers the controller's
// OnTransition(HIBERNATED): it fires synchronously inside Hibernate
// (lifecycle stopLocked) for servers on this node. Agent-node servers report
// their state instead and never get a server_slept DM, so they need no mark.
func (b *billingStops) hibernator(inner billing.Hibernator) billing.Hibernator {
	return billingStopHibernator{inner: inner, stops: b}
}

// active reports whether a biller's stop of id is in flight.
func (b *billingStops) active(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ids[id] > 0
}

func (b *billingStops) begin(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ids == nil {
		b.ids = map[string]int{}
	}
	b.ids[id]++
}

func (b *billingStops) end(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ids[id] <= 1 {
		delete(b.ids, id)
		return
	}
	b.ids[id]--
}

type billingStopHibernator struct {
	inner billing.Hibernator
	stops *billingStops
}

func (h billingStopHibernator) Hibernate(ctx context.Context, id string) error {
	h.stops.begin(id)
	defer h.stops.end(id)
	return h.inner.Hibernate(ctx, id)
}

// transitionStore is the store surface of the lifecycle transition notices.
type transitionStore interface {
	InsertNotification(ctx context.Context, n store.Notification) error
	RecordServerEvent(ctx context.Context, e store.ServerEvent) error
}

// transitionNotices is the lifecycle controller's OnTransition hook for
// servers on this node: a wake (RUNNING) or a sleep (HIBERNATED) becomes a
// server_woke / server_slept outbox row — Discord only (notify.go) — and a
// forensic state.running / state.hibernated admin-timeline event. A stop made
// by a biller (billingStops) gets the event but no server_slept row.
type transitionNotices struct {
	st     transitionStore
	server func(ctx context.Context, id string) (store.Server, bool)
	stops  *billingStops // the servers the meter / flat biller are stopping
	now    func() time.Time
	// spawn runs the store work off the controller's per-server lock, which
	// is held while OnTransition fires (readyLoop / Hibernate): a slow lookup
	// or INSERT must not stall start/stop on the hot path. goNotice in main.
	spawn func(fn func(ctx context.Context))
}

// hook is lifecycle.ControllerConfig.OnTransition.
func (t transitionNotices) hook(id string, to lifecycle.State) {
	// Read now, not in spawn: a biller's stop is marked only while its
	// Hibernate call — the one firing this hook — runs, and spawn's work may
	// run after that call has returned (TestBillingStopSendsNoSleepDM).
	billingStop := to == lifecycle.StateHibernated && t.stops.active(id)
	t.spawn(func(ctx context.Context) { t.record(ctx, id, to, billingStop) })
}

// record writes the notice and the forensic event. Best-effort: a failed
// insert only drops a notification or a timeline entry, never lifecycle.
func (t transitionNotices) record(ctx context.Context, id string, to lifecycle.State, billingStop bool) {
	srv, ok := t.server(ctx, id)
	if !ok {
		return
	}
	var kind, evKind string
	switch to {
	case lifecycle.StateRunning:
		kind, evKind = "server_woke", "state.running"
	case lifecycle.StateHibernated:
		kind, evKind = "server_slept", "state.hibernated"
	default:
		return
	}
	if billingStop {
		// The biller's own notice says why it stopped and what brings it
		// back; server_slept would promise a wake on the next join that the
		// wake gate refuses (review 2026-09-22, bill-06).
	} else if err := t.st.InsertNotification(ctx, store.Notification{
		AccountID: srv.AccountID,
		Kind:      kind,
		ServerID:  srv.ID,
		// wakeOnJoin: the sleep DM promises a join wake only when on.
		Payload: map[string]string{"hostname": srv.Hostname, "wakeOnJoin": strconv.FormatBool(srv.WakeOnJoin)},
		// Coalesce start/stop flapping: dedup per kind per server within an
		// hourly UTC bucket, so rapid wake/sleep churn sends at most one DM
		// per hour for each transition kind, while a genuine later
		// transition (next hour) still notifies.
		DedupKey: kind + ":" + srv.ID + ":" + t.now().UTC().Format("2006-01-02T15"),
	}); err != nil {
		log.Printf("notify %s %s: %v", kind, id, err)
	}
	// Forensics (admin timeline): the same local transition as a
	// server_events row. Region plumbing deferred (no Region field on
	// store.Server; it lives on the node row).
	if err := t.st.RecordServerEvent(ctx, store.ServerEvent{
		ServerID: srv.ID, AccountID: srv.AccountID, Kind: evKind,
	}); err != nil {
		log.Printf("forensic event %s %s: %v", evKind, id, err)
	}
}
