package billing

import (
	"context"
	"log"
	"time"

	"mchost/internal/store"
)

// stopKind is the notice a biller's enforcement stop owes the owner.
type stopKind int

const (
	stopZeroBalance stopKind = iota // onEnforceStop (meter and flat biller)
	stopFreeGrant                   // Meter.onGrantExhausted
	stopSpendCap                    // Meter.onSpendCapReached
)

// pendingKey names one owed notice: a server can be stopped for its $0
// balance and for its spend cap in the same sweep, and each has its own.
type pendingKey struct {
	serverID string
	kind     stopKind
}

// pendingStop is an enforcement stop whose call returned an error.
type pendingStop struct {
	accountID string
	monthKey  string // the stopping sweep's monthKeyUTC (grant and spend-cap notices)
	since     time.Time
}

// pendingStopTTL bounds how long a follow-up waits for its server to be seen
// stopped. A stop the node finishes after the call gave up lands within
// minutes — a wait for the server's lock behind a boot (the agent's start
// timeout), then cluster.AgentStopBudget — and the flat biller looks only
// once an hour; two hours outlasts both.
const pendingStopTTL = 2 * time.Hour

// stopFollowUp follows up the enforcement stops whose call returned an error.
//
// A biller's notice ("$0, server stopped", the free-grant and spend-cap ones)
// fires when its stop call returns nil. A stop on an agent node can outlast
// the call — queued behind the server's lifecycle lock, or its answer lost
// with the connection — and still land, and then the server leaves the
// running list: no sweep stops it again, and the owner was never told why it
// stopped (DELTA review 2026-09-23, biller-notice-lost-on-unconfirmed-stop).
// The error itself proves nothing either way, so nothing is sent on it: the
// stop is noted, and the next sweeps look at what became of the server.
//
// Owned by one biller's sweep goroutine (tick): no lock.
type stopFollowUp struct {
	// stateOf returns the server's state as the control plane records it;
	// ok=false means the server is gone. nil: nothing is followed up.
	stateOf func(ctx context.Context, id string) (state string, ok bool)
	pending map[pendingKey]pendingStop
}

// note records srv's stop, whose call returned an error.
func (s *stopFollowUp) note(srv store.Server, kind stopKind, monthKey string, now time.Time) {
	if s.stateOf == nil {
		return
	}
	if s.pending == nil {
		s.pending = map[pendingKey]pendingStop{}
	}
	s.pending[pendingKey{srv.ID, kind}] = pendingStop{accountID: srv.AccountID, monthKey: monthKey, since: now}
}

// settle runs at the start of a sweep, on the sweep's running list:
//   - a server listed running again is dropped: its stop did not happen (or it
//     was started since), and this sweep's own check decides afresh — its
//     stop, when it lands, announces itself;
//   - a server the control plane records hibernated is announced, if announce
//     finds the reason still true, and dropped (announce returns false only
//     when it could not read what it needs: kept for the next sweep);
//   - a server gone from the control plane is dropped; one in any other state
//     (still stopping) is looked at again next sweep, up to pendingStopTTL.
func (s *stopFollowUp) settle(ctx context.Context, now time.Time, running []store.Server, announce func(ctx context.Context, serverID string, kind stopKind, p pendingStop) (done bool)) {
	if len(s.pending) == 0 {
		return
	}
	listed := make(map[string]bool, len(running))
	for _, srv := range running {
		listed[srv.ID] = true
	}
	for k, p := range s.pending {
		if listed[k.serverID] || now.Sub(p.since) > pendingStopTTL {
			delete(s.pending, k)
			continue
		}
		state, ok := s.stateOf(ctx, k.serverID)
		switch {
		case !ok:
			delete(s.pending, k)
		case state == "hibernated":
			if announce(ctx, k.serverID, k.kind, p) {
				delete(s.pending, k)
			}
		}
	}
}

// SetServerState wires the lookup that follows up a stop whose call returned
// an error (see stopFollowUp): the server's state as the control plane
// records it, ok=false when it is gone. nil (the default) sends nothing for
// such a stop, as before. Must be called before Run (no locking).
func (m *Meter) SetServerState(fn func(ctx context.Context, id string) (state string, ok bool)) {
	m.stops.stateOf = fn
}

// stopErrored logs an enforcement stop whose call returned an error and notes
// it for the follow-up: the node may still be stopping the server.
func (m *Meter) stopErrored(srv store.Server, kind stopKind, monthKey string, now time.Time, err error) {
	log.Printf("meter: enforcement stop of %s: %v (retried next sweep while it runs)", srv.ID, err)
	m.stops.note(srv, kind, monthKey, now)
}

// announceStop sends the notice an errored stop owes, now that the server is
// seen stopped — if its reason still holds: the wallet still at or under $0,
// the same month's grant or spend cap still reached. A read error keeps it
// for the next sweep (done=false).
func (m *Meter) announceStop(ctx context.Context, serverID string, kind stopKind, p pendingStop) (done bool) {
	switch kind {
	case stopZeroBalance:
		w, err := m.st.GetWallet(ctx, p.accountID)
		if err != nil {
			return false
		}
		if w.BalanceMicros <= 0 && m.onEnforceStop != nil {
			m.onEnforceStop(ctx, p.accountID, serverID)
		}
	case stopFreeGrant:
		// The month's awake counter only grows, so the same month's grant is
		// still used up.
		if monthKeyUTC(m.now()) == p.monthKey && m.onGrantExhausted != nil {
			m.onGrantExhausted(ctx, p.accountID, serverID, p.monthKey)
		}
	case stopSpendCap:
		if monthKeyUTC(m.now()) != p.monthKey || m.onSpendCapReached == nil {
			return true
		}
		cap, err := m.st.SpendCap(ctx, p.accountID)
		if err != nil {
			return false
		}
		spent, err := m.st.MonthSpend(ctx, p.accountID)
		if err != nil {
			return false
		}
		if cap > 0 && spent >= cap {
			m.onSpendCapReached(ctx, p.accountID, serverID, p.monthKey)
		}
	}
	return true
}

// SetServerState wires the follow-up of a stop whose call returned an error —
// Meter.SetServerState's twin. Must be called before Run (no locking).
func (f *FlatBiller) SetServerState(fn func(ctx context.Context, id string) (state string, ok bool)) {
	f.stops.stateOf = fn
}

// announceStop sends the "$0, server stopped" notice an errored stop owes,
// now that the server is seen stopped, if the wallet is still at or under $0.
func (f *FlatBiller) announceStop(ctx context.Context, serverID string, _ stopKind, p pendingStop) (done bool) {
	w, err := f.store.GetWallet(ctx, p.accountID)
	if err != nil {
		return false
	}
	if w.BalanceMicros <= 0 && f.onEnforceStop != nil {
		f.onEnforceStop(ctx, p.accountID, serverID)
	}
	return true
}
