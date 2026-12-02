package idle

import (
	"context"
	"log"
	"sync"
	"time"
)

// Hibernator is satisfied by any type with Hibernate(ctx, id) — including
// lifecycle.Controller. Defined here so idle has no internal imports.
type Hibernator interface {
	Hibernate(ctx context.Context, id string) error
}

type entry struct {
	conns      int
	idleFor    time.Duration
	timeout    time.Duration // per-server idle timeout override; 0 = use Monitor.timeout
	sleeping   bool          // already hibernated; don't fire again
	flat       bool          // flat-plan (24/7): exempt from idle hibernation
	graceUntil time.Duration // snapshot-mode: wake grace; >0 means "do not idle yet"
	loginGrace time.Duration // snapshot-mode: login window (NoteLogin); >0 may hold an expired countdown, bounded
}

// Monitor tracks active connection counts per server and hibernates servers
// that have been idle (zero connections) for longer than timeout.
type Monitor struct {
	mu      sync.Mutex
	hib     Hibernator
	timeout time.Duration
	servers map[string]*entry

	// snapshot mode (edge-split): when enabled, connection counts arrive via
	// ApplySnapshot instead of Track, hibernation is gated on snapshot freshness,
	// and Wake grants a per-server grace window after a wake.
	snapshotMode bool
	grace        time.Duration
	staleAfter   time.Duration
	sinceSnap    time.Duration // time accumulated since last ApplySnapshot
	gotSnapshot  bool

	// players, when set, reports the real player count from RCON `list` per server
	// (n, known). It is AUTHORITATIVE over the raw connection count: a held TCP
	// connection with no real player must not keep a server awake (denial-of-wallet,
	// ADR-0036). When the signal is unknown (RCON unreachable / no fresh sample) we
	// fall back to the connection count so a session we can't observe is not severed.
	// nil → connection-count behaviour (backward compatible).
	players func(id string) (n int, known bool)
}

// New creates a Monitor with the given Hibernator and idle timeout.
func New(hib Hibernator, timeout time.Duration) *Monitor {
	return &Monitor{
		hib:     hib,
		timeout: timeout,
		servers: map[string]*entry{},
	}
}

// Track adjusts the active connection count for a server (+1 join, -1 leave).
// When count drops to zero, idle time begins accumulating.
// When a player joins (count > 0), idle time is reset and sleeping flag cleared.
//
// Track is the in-process proxy path and is not wired in production: the edge
// feeds ApplySnapshot. Unlike ApplySnapshot, a join here resets the countdown
// whatever RCON says (it doubles as the cold-wake re-arm, there being no Wake
// in this mode), so wiring Track to a public proxy would reopen wake-01.
func (m *Monitor) Track(id string, delta int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.servers[id]
	if e == nil {
		e = &entry{}
		m.servers[id] = e
	}
	e.conns += delta
	if e.conns < 0 {
		e.conns = 0
	}
	if e.conns > 0 {
		e.idleFor = 0
		e.sleeping = false
	}
}

// Seed registers a server observed RUNNING outside the proxy path (panel
// start, control-plane restart survivor, reconcile keep). Absent entry: create
// it so the idle countdown starts. Entry that already fired (sleeping): the
// server was started again since, so re-arm the timer. Entry mid-countdown or
// with active connections: untouched (except the flat flag and per-server
// timeout, which always track current state — the periodic re-seed propagates
// plan switches and timeout changes). timeout is the per-server idle timeout
// (0 = use the Monitor's global default); flat servers are exempt from idling
// regardless.
func (m *Monitor) Seed(id string, flat bool, timeout time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.servers[id]
	if e == nil {
		m.servers[id] = &entry{flat: flat, timeout: timeout}
		return
	}
	e.flat = flat
	e.timeout = timeout
	if e.sleeping {
		e.sleeping = false
		e.idleFor = 0
	}
}

// Forget drops a server's idle entry (called when the server is deleted) so the
// map can't grow without bound across create/delete churn and a late Track(-1)
// can't resurrect a zombie entry for an id that no longer exists.
func (m *Monitor) Forget(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.servers, id)
}

// len reports the number of tracked entries (test-only: distinguishes a
// forgotten server from one merely sitting at zero connections).
func (m *Monitor) len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.servers)
}

// Active reports whether the server currently has tracked connections.
func (m *Monitor) Active(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.servers[id]
	return e != nil && e.conns > 0
}

// UseSnapshots switches the monitor to edge-snapshot mode: counts come from
// ApplySnapshot, Wake grants a grace window, and a silent edge (no snapshot
// within staleAfter) pauses hibernation for servers whose player signal is
// unknown — a known RCON count still rules (occupancy). Call once at startup.
func (m *Monitor) UseSnapshots(grace, staleAfter time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshotMode = true
	m.grace = grace
	m.staleAfter = staleAfter
}

// SetPlayerSource wires the authoritative real-player signal (RCON `list`, via
// serverstats). Once set, hibernation is gated on real players rather than raw
// connection count: a held connection with no real player no longer keeps a
// server awake (ADR-0036). Call once at startup; nil keeps connection-count
// behaviour.
func (m *Monitor) SetPlayerSource(fn func(id string) (n int, known bool)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.players = fn
}

// Wake grants a server a grace window so the idle tick won't hibernate it
// between the wake and the first session snapshot that includes it.
func (m *Monitor) Wake(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.servers[id]
	if e == nil {
		e = &entry{}
		m.servers[id] = e
	}
	e.graceUntil = m.grace
	e.idleFor = 0
	e.sleeping = false
}

// NoteLogin records that a login to an already-RUNNING server has begun: the
// edge's EnsureRunning found it up, so no cold-wake grace applies (Wake). A
// login is not a player until RCON `list` counts it (ADR-0036), so this never
// resets the countdown. It only opens a window (the wake grace's length) in
// which a countdown that runs out is held (loginHeld), so a real player still
// authenticating — online-mode session check, a modpack's configuration phase —
// is not hibernated moments before `list` sees them. The hold never reaches past
// one grace beyond the timeout: logins can delay a sleep, never prevent it.
// The window is counted in idle ticks and the player is seen through the RCON
// poll, so on the production cadence a lone login leaves the player 45-60s from
// its start to reach `list` (TestLoginHoldBudgetOnProductionCadence).
// Unknown ids are ignored — there is no countdown to hold.
func (m *Monitor) NoteLogin(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.servers[id]; e != nil {
		e.loginGrace = m.grace
	}
}

// ApplySnapshot sets absolute connection counts from the edge. Tracked servers
// absent from counts drop to zero (idle). Marks snapshot freshness.
//
// It only records the counts: whether a server is occupied is decided in tick
// (occupancy), where the RCON player signal is authoritative and connections
// are merely the fallback while that signal is unknown. Resetting the countdown
// here on any n>0 let a held unauthenticated socket, or one login attempt per
// idle timeout, keep a metered server awake and billing forever (wake-01,
// ADR-0036).
func (m *Monitor) ApplySnapshot(counts map[string]int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sinceSnap = 0
	m.gotSnapshot = true
	for id, e := range m.servers {
		e.conns = counts[id]
	}
	// Counts may reference a not-yet-seeded server (woken just now): create it.
	for id, n := range counts {
		if _, ok := m.servers[id]; !ok {
			m.servers[id] = &entry{conns: n}
		}
	}
}

// occupancy reports whether a server should be kept awake (occupied), and
// whether that can be observed at all. The real-player signal (RCON `list`) is
// authoritative when known — a held connection with no real player must NOT keep
// the server awake (denial-of-wallet, ADR-0036). It is read from the server
// itself, not through the edge, so a known count still rules when the edge has
// gone stale: a known zero idles the server out even then (mn-07). When the
// signal is unknown (RCON unreachable / no fresh sample) we fall back to the
// edge's connection count so a session we cannot observe is never severed — but
// that fallback goes blind with the edge, so stale plus an unknown signal is
// unobservable (observable=false) and the caller pauses instead. Caller holds
// m.mu.
func (m *Monitor) occupancy(id string, e *entry, stale bool) (occupied, observable bool) {
	if m.players != nil {
		if n, known := m.players(id); known {
			return n > 0, true
		}
	}
	if stale {
		return false, false
	}
	return e.conns > 0, true
}

// idleTimeout is the entry's per-server idle timeout, or the Monitor's default.
func (m *Monitor) idleTimeout(e *entry) time.Duration {
	if e.timeout > 0 {
		return e.timeout
	}
	return m.timeout
}

// loginHeld reports whether a countdown that has run out is held for a login in
// progress (NoteLogin): only while that login's window lasts, and never once
// the countdown is a full grace past the timeout, so logins can delay a sleep
// but never prevent it. Caller holds m.mu.
func (m *Monitor) loginHeld(e *entry) bool {
	return e.loginGrace > 0 && e.idleFor < m.idleTimeout(e)+m.grace
}

// tick advances idle timers by d and hibernates any server that has been idle
// for >= timeout. Called by Run on each interval tick; also injectable in tests
// for deterministic behavior.
func (m *Monitor) tick(d time.Duration) {
	m.mu.Lock()
	// snapshot mode: the edge has gone silent. That blinds only the connection
	// count, so it pauses hibernation only where the player signal is unknown too
	// (occupancy).
	stale := m.snapshotMode && m.gotSnapshot && (m.sinceSnap+d) > m.staleAfter
	if m.snapshotMode {
		m.sinceSnap += d
	}
	var toSleep []string
	for id, e := range m.servers {
		if e.graceUntil > 0 { // decay wake grace
			e.graceUntil -= d
			if e.graceUntil < 0 {
				e.graceUntil = 0
			}
		}
		if e.loginGrace > 0 { // decay login window
			e.loginGrace -= d
			if e.loginGrace < 0 {
				e.loginGrace = 0
			}
		}
		if e.flat || e.graceUntil > 0 {
			// Flat plan = 24/7: the server is only brought down by billing
			// enforcement or an explicit stop, never by idling out.
			// Grace window: just woken, waiting for first snapshot.
			continue
		}
		occupied, observable := m.occupancy(id, e, stale)
		if !observable {
			// Stale edge and no player signal: neither sessions nor players can
			// be seen — pause rather than sever a session we can't observe.
			continue
		}
		if occupied {
			// Occupied (real players, or connections when the signal is absent):
			// re-arm the countdown so a repopulated server doesn't carry stale idle.
			e.idleFor = 0
			e.sleeping = false
			continue
		}
		if !e.sleeping {
			e.idleFor += d
			if e.idleFor >= m.idleTimeout(e) && !m.loginHeld(e) {
				e.sleeping = true
				toSleep = append(toSleep, id)
			}
		}
	}
	m.mu.Unlock()

	for _, id := range toSleep {
		m.mu.Lock()
		e := m.servers[id]
		// Re-check just before the stop (each server ahead in toSleep took a
		// docker stop): re-armed since we decided to sleep — real players
		// appeared, the wake grace re-opened, or (no player signal) a connection
		// arrived — or held: a login began (NoteLogin), or the signal went dark
		// on a stale edge. A held entry must not stay marked sleeping without
		// having slept, or it idles on until a reconcile re-arms a whole new
		// countdown: clear the flag so the next tick decides again from the
		// countdown it has. Occupied re-arms a whole new countdown, as in tick:
		// on the expired one, the first tick that misses the player (they left,
		// or RCON flapped to unknown with no edge connection to fall back on)
		// would sleep the server at once.
		skip := e == nil || e.graceUntil > 0
		conns := 0
		if !skip {
			occupied, observable := m.occupancy(id, e, stale)
			if occupied {
				e.idleFor = 0
			}
			skip = occupied || !observable || m.loginHeld(e)
			conns = e.conns
		}
		if skip && e != nil {
			e.sleeping = false
		}
		m.mu.Unlock()
		if skip {
			continue
		}
		if conns > 0 {
			// Only a known RCON zero sleeps a server with connections open on it
			// (occupancy). Against a held socket that is the point (denial-of-
			// wallet, ADR-0036); against a real player whom a plugin's /list
			// leaves out of its count it is a misfire, and the two look alike
			// here. Nothing downstream records the connections (the control
			// node's idle.stop event carries only the timeout, an agent node
			// records none), so say it here, for both binaries. On a silent edge
			// the count is its last report, not a live one.
			if stale {
				log.Printf("idle: hibernating %s with %d connection(s) in the silent edge's last report; RCON list reports 0 players", id, conns)
			} else {
				log.Printf("idle: hibernating %s with %d live connection(s); RCON list reports 0 players", id, conns)
			}
		}
		if err := m.hib.Hibernate(context.Background(), id); err != nil {
			// Stop failed (docker hiccup, lock contention): the container is
			// almost certainly still running and billing. Clear the sleeping
			// flag so the next tick retries instead of giving up forever.
			// idleFor stays past the timeout, so the retry fires immediately.
			log.Printf("idle: hibernate %s: %v (will retry)", id, err)
			m.mu.Lock()
			if e := m.servers[id]; e != nil {
				e.sleeping = false
			}
			m.mu.Unlock()
		}
	}
}

// Run ticks every interval until ctx is cancelled.
func (m *Monitor) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.tick(interval)
		}
	}
}
