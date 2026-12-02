package idle

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"
)

type fakeHibernator struct{ called map[string]int }

func (h *fakeHibernator) Hibernate(_ context.Context, id string) error {
	h.called[id]++
	return nil
}

// flakyHibernator fails the first failFirst Hibernate calls, then succeeds.
type flakyHibernator struct {
	called    int
	failFirst int
}

func (h *flakyHibernator) Hibernate(_ context.Context, _ string) error {
	h.called++
	if h.called <= h.failFirst {
		return errors.New("stop failed")
	}
	return nil
}

func TestHibernatesAfterIdle(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)

	m.Track("s1", +1) // one player joins
	m.Track("s1", -1) // player leaves -> idle starts

	// Not yet past timeout.
	m.tick(15 * time.Second)
	if h.called["s1"] != 0 {
		t.Fatal("hibernated too early")
	}
	// Past timeout.
	m.tick(20 * time.Second)
	if h.called["s1"] != 1 {
		t.Fatalf("expected 1 hibernate, got %d", h.called["s1"])
	}
	// Should not hibernate twice.
	m.tick(60 * time.Second)
	if h.called["s1"] != 1 {
		t.Fatalf("hibernated again: %d", h.called["s1"])
	}
}

func TestActiveServerNotHibernated(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Track("s1", +1) // still has a player
	m.tick(120 * time.Second)
	if h.called["s1"] != 0 {
		t.Fatal("hibernated an active server")
	}
}

func TestReArmsAfterRejoin(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Track("s1", +1)
	m.Track("s1", -1)
	m.tick(40 * time.Second) // first hibernate
	if h.called["s1"] != 1 {
		t.Fatalf("expected 1 hibernate, got %d", h.called["s1"])
	}
	m.Track("s1", +1) // player rejoins (re-arm)
	m.Track("s1", -1) // leaves again
	m.tick(40 * time.Second)
	if h.called["s1"] != 2 {
		t.Fatalf("expected re-hibernate (2), got %d", h.called["s1"])
	}
}

// Seed registers a server observed running outside the proxy path (panel
// start, restart survivor): with no joins it must idle out normally.
func TestSeedStartsIdleCountdown(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Seed("s1", false, 0)
	m.tick(40 * time.Second)
	if h.called["s1"] != 1 {
		t.Fatalf("expected 1 hibernate, got %d", h.called["s1"])
	}
}

// Seeding an entry mid-countdown must not reset its accumulated idle time
// (the periodic reconcile tick re-seeds every running server).
func TestSeedDoesNotResetCountdown(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Track("s1", +1)
	m.Track("s1", -1)
	m.tick(20 * time.Second)
	m.Seed("s1", false, 0) // periodic re-seed while counting down
	m.tick(15 * time.Second)
	if h.called["s1"] != 1 {
		t.Fatalf("expected hibernate at 35s cumulative, got %d", h.called["s1"])
	}
}

// A server the monitor already hibernated and that is observed running again
// (panel start) must be re-armed, not skipped by the sleeping flag.
func TestSeedReArmsSleptServer(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Track("s1", +1)
	m.Track("s1", -1)
	m.tick(40 * time.Second)
	if h.called["s1"] != 1 {
		t.Fatalf("expected 1 hibernate, got %d", h.called["s1"])
	}
	m.Seed("s1", false, 0) // panel started it again, no joins
	m.tick(40 * time.Second)
	if h.called["s1"] != 2 {
		t.Fatalf("expected re-hibernate (2), got %d", h.called["s1"])
	}
}

// Seeding must not affect a server with active connections.
func TestSeedDoesNotTouchActiveServer(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Track("s1", +1)
	m.Seed("s1", false, 0)
	m.tick(120 * time.Second)
	if h.called["s1"] != 0 {
		t.Fatal("hibernated an active server")
	}
}

// A flat-plan (24/7) server must never be hibernated by the idle monitor,
// no matter how long it sits idle; a metered server in the same monitor
// still idles out (regression guard).
func TestFlatServerNeverIdledOut(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Seed("flat1", true, 0)
	m.Seed("met1", false, 0)
	m.tick(120 * time.Second)
	if h.called["flat1"] != 0 {
		t.Fatalf("flat server hibernated by idle monitor: %d", h.called["flat1"])
	}
	if h.called["met1"] != 1 {
		t.Fatalf("metered server: expected 1 hibernate, got %d", h.called["met1"])
	}
}

// A flat server whose entry was first created by the proxy path (Track) and
// only then seeded with its plan must also be exempt after players leave.
func TestFlatServerExemptAfterPlayersLeave(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.Track("flat1", +1)
	m.Seed("flat1", true, 0) // periodic re-seed stamps the plan onto the entry
	m.Track("flat1", -1)     // last player leaves
	m.tick(120 * time.Second)
	if h.called["flat1"] != 0 {
		t.Fatalf("flat server hibernated after players left: %d", h.called["flat1"])
	}
}

// A per-server idle timeout overrides the monitor's global default; 0 falls
// back to the global. "fast" sleeps after its 2m override; "slow" (0) is still
// counting toward the 10m global at the same elapsed time.
func TestPerServerTimeoutOverridesGlobal(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 10*time.Minute)          // global default 10m
	m.Seed("fast", false, 2*time.Minute) // per-server: sleeps after 2m
	m.Seed("slow", false, 0)             // 0 => use global 10m
	m.tick(3 * time.Minute)              // 3m elapsed
	if h.called["fast"] != 1 {
		t.Fatalf("fast server should hibernate after its 2m per-server timeout, got %d", h.called["fast"])
	}
	if h.called["slow"] != 0 {
		t.Fatalf("slow server should not hibernate yet (global 10m), got %d", h.called["slow"])
	}
}

// A failed Hibernate (e.g. docker stop hiccup) must not stick the sleeping
// flag: the server is still running and billing, so the monitor must retry on
// the next tick instead of giving up forever.
func TestRetriesHibernateAfterFailure(t *testing.T) {
	h := &flakyHibernator{failFirst: 1}
	m := New(h, 30*time.Second)
	m.Track("s1", +1)
	m.Track("s1", -1)

	m.tick(40 * time.Second) // crosses timeout; first attempt fails
	if h.called != 1 {
		t.Fatalf("expected 1 hibernate attempt, got %d", h.called)
	}
	m.tick(10 * time.Second) // must retry the failed hibernate
	if h.called != 2 {
		t.Fatalf("expected retry after failed hibernate, got %d attempts", h.called)
	}
	m.tick(60 * time.Second) // succeeded last time; must not fire again
	if h.called != 2 {
		t.Fatalf("hibernated again after success: %d attempts", h.called)
	}
}

// --- Player-gated idle tests (ADR-0036, H-1 denial-of-wallet) ---

// A running server with a real player (RCON `list`) must never be idled out,
// even with zero proxy connections tracked and well past the timeout — the
// player signal is authoritative when known.
func TestRealPlayersKeepServerAwake(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 1, true })
	m.Seed("s1", false, 0)
	m.tick(120 * time.Second)
	if h.called["s1"] != 0 {
		t.Fatalf("server with a real player must not hibernate, got %d", h.called["s1"])
	}
}

// THE FIX: an attacker holds a TCP connection open (conns>0) but never becomes a
// real player (online-mode: can't auth → absent from `list`). With the player
// signal known-zero, the held connection must NOT keep the server awake —
// otherwise it drains the owner's wallet (denial-of-wallet, H-1).
func TestHeldConnectionWithoutRealPlayersHibernates(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true }) // RCON: zero players
	m.Track("s1", +1)                                              // held connection
	m.tick(40 * time.Second)
	if h.called["s1"] != 1 {
		t.Fatalf("held connection with no real player must hibernate (denial-of-wallet fix), got %d", h.called["s1"])
	}
}

// When the player signal is unknown (RCON unreachable / no fresh sample), fall
// back to the connection count so we never sever a session we can't observe
// (availability over the security guarantee under RCON failure).
func TestUnknownPlayerSignalFallsBackToConnections(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, false }) // unknown
	m.Track("s1", +1)                                               // active connection
	m.tick(120 * time.Second)
	if h.called["s1"] != 0 {
		t.Fatalf("unknown player signal must fall back to conns and keep the active server awake, got %d", h.called["s1"])
	}
}

// A running server with zero players and zero connections must idle out normally
// even with the player source wired (known-zero == idle).
func TestKnownZeroPlayersHibernatesWithoutConns(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true })
	m.Seed("s1", false, 0)
	m.tick(40 * time.Second)
	if h.called["s1"] != 1 {
		t.Fatalf("running server with zero players and no conns must hibernate, got %d", h.called["s1"])
	}
}

// A player appearing mid-countdown re-arms the idle timer: a server that was
// counting down toward hibernation must not sleep once a real player shows up.
func TestRealPlayerResetsIdleCountdown(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	players := 0
	m := New(h, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return players, true })
	m.Seed("s1", false, 0)
	m.tick(20 * time.Second) // idle accruing (no players yet)
	players = 1              // a real player joins
	m.tick(20 * time.Second) // would cross 40s if not reset
	if h.called["s1"] != 0 {
		t.Fatalf("a player joining mid-countdown must reset idle, got %d", h.called["s1"])
	}
	players = 0              // player leaves
	m.tick(40 * time.Second) // idle accrues afresh, crosses timeout
	if h.called["s1"] != 1 {
		t.Fatalf("after the player leaves the server must idle out, got %d", h.called["s1"])
	}
}

// --- Snapshot mode tests ---

// ApplySnapshot sets absolute counts; servers absent from the snapshot drop to
// zero (idle), while servers present get their count updated.
func TestApplySnapshotZeroesAbsentTrackedServers(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, time.Minute)
	m.UseSnapshots(time.Minute, 30*time.Second)
	m.Seed("a", false, 0)
	m.Seed("b", false, 0)

	// snapshot says only "a" has players; "b" must drop to zero.
	m.ApplySnapshot(map[string]int{"a": 2})
	if !m.Active("a") {
		t.Fatal("a should be active (2 conns)")
	}
	if m.Active("b") {
		t.Fatal("b should be idle (absent from snapshot)")
	}
}

// Wake grants a server a grace window: even well past the idle timeout, the
// monitor must not hibernate it while the grace is active.
func TestWakeGracePreventsImmediateHibernate(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, time.Minute)
	m.UseSnapshots(3*time.Minute, 30*time.Second) // a grace that outlasts the 1m timeout
	m.Seed("a", false, 0)
	m.ApplySnapshot(map[string]int{}) // a at zero, idle accruing
	m.Wake("a")                       // just woken, grace active

	// Well past idle timeout, on the 10s tick with fresh snapshots. A single 2m
	// tick passed on the stale-edge pause alone: it spent the whole grace at once.
	for i := 0; i < 12; i++ {
		m.ApplySnapshot(map[string]int{})
		m.tick(10 * time.Second)
	}
	if len(h.called) != 0 {
		t.Fatalf("server within wake grace must not hibernate, got %v", h.called)
	}
}

// When no snapshot has arrived within staleAfter, hibernation must pause
// (fail-safe: don't terminate sessions when the edge is silent / down).
func TestStaleSnapshotPausesHibernation(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, time.Minute)
	m.UseSnapshots(time.Minute, 30*time.Second)
	m.Seed("a", false, 0)
	m.ApplySnapshot(map[string]int{}) // a idle
	// No further snapshots: simulate edge gone. Advance staleness past staleAfter.
	m.advanceSnapshotClock(-time.Hour) // make lastSnapshot look ancient (test hook)

	m.tick(2 * time.Minute)
	if len(h.called) != 0 {
		t.Fatalf("stale snapshots (edge down) must pause hibernation, got %v", h.called)
	}
}

// Forget drops a deleted server's entry so the map can't grow without bound
// across create/delete churn and a late Track(-1) can't resurrect a zombie.
func TestForgetRemovesEntry(t *testing.T) {
	m := New(&fakeHibernator{called: map[string]int{}}, time.Minute)
	m.Track("s1", +1)
	if m.len() != 1 {
		t.Fatalf("expected 1 entry after Track, got %d", m.len())
	}
	m.Forget("s1")
	if m.len() != 0 {
		t.Fatalf("entry should be gone after Forget, got %d", m.len())
	}
	if m.Active("s1") {
		t.Fatal("forgotten server must not be active")
	}
}

// Active reports whether a server currently has proxied connections — the
// bake worker checks it before hibernating a freshly baked server.
func TestActiveReflectsConnections(t *testing.T) {
	m := New(&fakeHibernator{called: map[string]int{}}, 30*time.Second)
	if m.Active("s1") {
		t.Fatal("unknown server must not be active")
	}
	m.Track("s1", +1)
	if !m.Active("s1") {
		t.Fatal("server with a connection must be active")
	}
	m.Track("s1", -1)
	if m.Active("s1") {
		t.Fatal("server with zero connections must not be active")
	}
}

func TestWakeGraceExpiresThenHibernates(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, time.Minute)
	m.UseSnapshots(30*time.Second, time.Hour) // grace=30s; staleAfter huge so staleness never pauses
	m.Seed("a", false, 0)
	m.ApplySnapshot(map[string]int{}) // a at zero
	m.Wake("a")                       // grace window 30s

	m.tick(20 * time.Second) // within grace: must not hibernate
	if len(h.called) != 0 {
		t.Fatalf("within grace must not hibernate, got %v", h.called)
	}

	m.ApplySnapshot(map[string]int{}) // keep snapshots fresh (no staleness pause)
	m.tick(80 * time.Second)          // grace decays to 0, idle accrues past 1m timeout
	if h.called["a"] != 1 {
		t.Fatalf("after grace expiry the idle server must hibernate, got %d", h.called["a"])
	}
}

// --- Production cadence (edge snapshots + idle tick) ---

// driveProdCadence advances the simulated clock *now one second at a time until
// it reaches until, on the production wiring's cadence: the edge ships a session
// snapshot every 4s (edge.go; SessionReportInterval defaults to 4s) and the idle
// monitor ticks every 10s (main.go / agent.go: mon.Run(ctx, 10*time.Second)).
// snapshot returns the edge's live-session counts at that moment. A test scripts
// events (logins, RCON answers) between calls.
func driveProdCadence(m *Monitor, now *time.Duration, until time.Duration, snapshot func() map[string]int) {
	for *now < until {
		*now += time.Second
		if *now%(4*time.Second) == 0 {
			m.ApplySnapshot(snapshot())
		}
		if *now%(10*time.Second) == 0 {
			m.tick(10 * time.Second)
		}
	}
}

// wake-01: the snapshot-mode twin of TestHeldConnectionWithoutRealPlayersHibernates,
// on the production wiring (UseSnapshots(60s, 3×4s), 8m idle timeout, a snapshot
// every 4s, a tick every 10s). A socket held open with no real player behind it
// (RCON: known zero) must not keep a metered server awake. ApplySnapshot used to
// zero the countdown on every snapshot with n>0, so it never reached 8m.
func TestHeldConnectionWithoutRealPlayersHibernatesInSnapshotMode(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 8*time.Minute)
	m.UseSnapshots(60*time.Second, 12*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true }) // RCON: zero players
	m.Seed("s1", false, 0)                                         // running, observed by reconcile

	var now time.Duration
	driveProdCadence(m, &now, 9*time.Minute, func() map[string]int { return map[string]int{"s1": 1} })
	if h.called["s1"] != 1 {
		t.Fatalf("a held connection with no real player must hibernate exactly once within 9m of snapshots, got %d", h.called["s1"])
	}
}

// The flip side on the same wiring: while the player signal is unknown (RCON
// unreachable, no fresh sample) the edge's connection count stays the fallback,
// so a server with broken RCON keeps its connection-based behaviour — a session
// we cannot observe is never severed (ADR-0036).
func TestUnknownPlayerSignalFallsBackToSnapshotConnections(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 8*time.Minute)
	m.UseSnapshots(60*time.Second, 12*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, false }) // RCON: no answer
	m.Seed("s1", false, 0)

	var now time.Duration
	driveProdCadence(m, &now, 30*time.Minute, func() map[string]int { return map[string]int{"s1": 1} })
	if h.called["s1"] != 0 {
		t.Fatalf("with no player signal a live connection must keep the server awake, got %d hibernates", h.called["s1"])
	}
}

// --- Stale edge vs the RCON player signal (mn-07) ---

// A silent edge (no snapshot within staleAfter) used to pause hibernation for
// every server on the node even when RCON reported zero players, so metered
// servers kept billing while nobody could even join through the dead edge. The
// player count is read from the server itself, not through the edge, so a known
// count still rules when the edge is stale: known zero idles the server out,
// whatever connection count the edge last reported.
func TestStaleSnapshotsStillSleepWhenRCONSaysEmpty(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, time.Minute)
	m.UseSnapshots(time.Minute, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true }) // RCON: zero players
	m.Seed("a", false, 0)
	m.ApplySnapshot(map[string]int{"a": 1}) // the edge's last word: one session, then silence
	m.advanceSnapshotClock(-time.Hour)      // edge gone: snapshots are stale

	m.tick(2 * time.Minute)
	if h.called["a"] != 1 {
		t.Fatalf("a stale edge must not keep a server that RCON reports empty awake, got %d", h.called["a"])
	}
}

// What remains of the fail-safe: stale edge AND no player signal. Neither
// sessions nor players are observable then, so hibernation pauses rather than
// sever a session we cannot see. TestStaleSnapshotPausesHibernation covers a
// monitor with no player source wired; this covers a wired source with no answer.
func TestStaleSnapshotsPauseWhenPlayerSignalUnknown(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, time.Minute)
	m.UseSnapshots(time.Minute, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, false }) // RCON: no answer
	m.Seed("a", false, 0)
	m.ApplySnapshot(map[string]int{}) // the edge's last word: no sessions
	m.advanceSnapshotClock(-time.Hour)

	m.tick(2 * time.Minute)
	if len(h.called) != 0 {
		t.Fatalf("a stale edge with no player signal must pause hibernation, got %v", h.called)
	}
}

// hibernatorFunc adapts a func to Hibernator, so a test can act at the moment a
// hibernate happens (e.g. change another server's signals mid-tick).
type hibernatorFunc func(ctx context.Context, id string) error

func (f hibernatorFunc) Hibernate(ctx context.Context, id string) error { return f(ctx, id) }

// otherOf maps "a" <-> "b" for the two-server re-check tests below.
func otherOf(id string) string {
	if id == "a" {
		return "b"
	}
	return "a"
}

// tick decides whom to sleep, then hibernates them one by one (each a docker
// stop), re-checking each just before its stop. If a server's player signal goes
// dark on a stale edge in that gap, it is no longer observable: the re-check must
// hold it, like the decision itself would — and must not leave it marked sleeping
// without having slept, or it stays up until a reconcile re-arms a full countdown.
// Once RCON answers again (known zero) it sleeps on the next tick.
func TestSleepRecheckHoldsWhenSignalGoesDarkOnStaleEdge(t *testing.T) {
	known := map[string]bool{"a": true, "b": true}
	var slept []string
	m := New(hibernatorFunc(func(_ context.Context, id string) error {
		if len(slept) == 0 { // first stop of the tick: the other server's RCON goes dark
			known[otherOf(id)] = false
		}
		slept = append(slept, id)
		return nil
	}), time.Minute)
	m.UseSnapshots(time.Minute, 30*time.Second)
	m.SetPlayerSource(func(id string) (int, bool) { return 0, known[id] })
	m.Seed("a", false, 0)
	m.Seed("b", false, 0)
	m.ApplySnapshot(map[string]int{})
	m.advanceSnapshotClock(-time.Hour) // edge silent from here on

	m.tick(2 * time.Minute) // both past the timeout on a known zero
	if len(slept) != 1 {
		t.Fatalf("the server whose signal went dark before its stop must be held, got %v", slept)
	}
	held := otherOf(slept[0])

	known[held] = true // RCON answers again: zero players
	m.tick(10 * time.Second)
	if len(slept) != 2 || slept[1] != held {
		t.Fatalf("the held server must sleep once its signal is back, got %v", slept)
	}
}

// --- Logins to an already-running server (NoteLogin) ---

// A join to a running server no longer gets the wake grace (edgesvc grants it to
// a cold wake only), and a login never resets the countdown. But a real player
// is not in RCON `list` while still authenticating — online-mode session check,
// and a modpack's configuration phase can take tens of seconds — so one who joins
// near the end of an empty server's countdown must be held through it, not
// hibernated moments before `list` counts them. Production cadence and config.
func TestLoginNearIdleDeadlineIsHeldUntilThePlayerShowsUp(t *testing.T) {
	h := &fakeHibernator{called: map[string]int{}}
	players, conns := 0, 0
	m := New(h, 8*time.Minute)
	m.UseSnapshots(60*time.Second, 12*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return players, true })
	m.Seed("s1", false, 0)
	snapshot := func() map[string]int { return map[string]int{"s1": conns} }

	var now time.Duration
	driveProdCadence(m, &now, 475*time.Second, snapshot) // empty for 7m55s of the 8m countdown
	m.NoteLogin("s1")                                    // a player starts logging in (edge EnsureRunning)
	conns = 1
	driveProdCadence(m, &now, 505*time.Second, snapshot) // 30s of login, across the 8m deadline
	players = 1                                          // RCON `list` counts them
	driveProdCadence(m, &now, 20*time.Minute, snapshot)  // and they keep playing
	if h.called["s1"] != 0 {
		t.Fatalf("a player who began logging in 5s before the idle deadline must not be hibernated, got %d", h.called["s1"])
	}
}

// The hold is bounded: logins alone can delay a sleep by at most one grace past
// the timeout and never keep an empty server up. A client that logs in every 20s
// without ever becoming a player (auto-reconnect of a banned or non-whitelisted
// player, a denial-of-wallet attempt) still sees the server hibernated, once, by
// 8m + 60s.
func TestRepeatedLoginsDelaySleepByAtMostOneGrace(t *testing.T) {
	var now time.Duration
	var sleptAt []time.Duration
	m := New(hibernatorFunc(func(context.Context, string) error {
		sleptAt = append(sleptAt, now)
		return nil
	}), 8*time.Minute)
	m.UseSnapshots(60*time.Second, 12*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true }) // never a real player
	m.Seed("s1", false, 0)
	snapshot := func() map[string]int { return map[string]int{"s1": 1} } // a login always in flight

	for now < 12*time.Minute {
		m.NoteLogin("s1")
		driveProdCadence(m, &now, now+20*time.Second, snapshot)
	}
	if len(sleptAt) != 1 {
		t.Fatalf("logins without a player must still hibernate the server exactly once, got %v", sleptAt)
	}
	if sleptAt[0] > 9*time.Minute {
		t.Fatalf("logins may hold the sleep for at most one grace past the 8m timeout, slept at %v", sleptAt[0])
	}
}

// A login can also land between the decision to sleep and the stop (each server
// ahead in the same tick takes a docker stop). The re-check must hold the server
// for it, as the decision would have — the job the old Wake-on-every-join did —
// and the hold stays bounded: with no player showing up, the server still sleeps
// within one grace past its timeout.
func TestLoginDuringSleepDecisionIsHeldThenSleeps(t *testing.T) {
	var now time.Duration
	var slept []string
	var sleptAt []time.Duration
	var m *Monitor
	m = New(hibernatorFunc(func(_ context.Context, id string) error {
		if len(slept) == 0 { // first stop of the tick: a login lands on the other server
			m.NoteLogin(otherOf(id))
		}
		slept = append(slept, id)
		sleptAt = append(sleptAt, now)
		return nil
	}), time.Minute)
	m.UseSnapshots(time.Minute, time.Hour) // grace 60s; staleness never pauses
	m.SetPlayerSource(func(string) (int, bool) { return 0, true })
	m.Seed("a", false, 0)
	m.Seed("b", false, 0)
	m.ApplySnapshot(map[string]int{})

	for now < 3*time.Minute {
		now += 10 * time.Second
		m.tick(10 * time.Second)
	}
	if len(slept) != 2 || slept[1] != otherOf(slept[0]) {
		t.Fatalf("both servers must sleep, each once, got %v", slept)
	}
	if sleptAt[0] != time.Minute {
		t.Fatalf("the first server must sleep at its 1m timeout, slept at %v", sleptAt[0])
	}
	if sleptAt[1] <= time.Minute || sleptAt[1] > 2*time.Minute {
		t.Fatalf("the server with a login mid-decision must be held past 1m but sleep by 1m + 60s grace, slept at %v", sleptAt[1])
	}
}

// A real player can also appear between the decision to sleep and the stop. The
// re-check keeps the server up then, and must re-arm a full countdown, as tick
// does for the same observation. Left on the countdown that had already run out,
// the server would sleep at the very next tick that misses the player: they
// left, or RCON flapped to unknown with no edge connection to fall back on (a
// Bedrock player comes in through Geyser's UDP port, which the edge never sees).
func TestPlayerDuringSleepDecisionReArmsAFullCountdown(t *testing.T) {
	var now time.Duration
	var slept []string
	var sleptAt []time.Duration
	players := map[string]int{}
	m := New(hibernatorFunc(func(_ context.Context, id string) error {
		if len(slept) == 0 { // first stop of the tick: a player joins the other server
			players[otherOf(id)] = 1
		}
		slept = append(slept, id)
		sleptAt = append(sleptAt, now)
		return nil
	}), time.Minute)
	m.UseSnapshots(time.Minute, time.Hour) // staleness never pauses
	m.SetPlayerSource(func(id string) (int, bool) { return players[id], true })
	m.Seed("a", false, 0)
	m.Seed("b", false, 0)
	m.ApplySnapshot(map[string]int{})

	for now < time.Minute { // both reach the 1m timeout in the same tick
		now += 10 * time.Second
		m.tick(10 * time.Second)
	}
	if len(slept) != 1 {
		t.Fatalf("the server a player joined before its stop must stay up, got %v", slept)
	}
	held := otherOf(slept[0])
	players[held] = 0 // the player leaves before the next tick

	for now < 3*time.Minute {
		now += 10 * time.Second
		m.tick(10 * time.Second)
	}
	if len(slept) != 2 || slept[1] != held {
		t.Fatalf("once empty again the held server must sleep, once, got %v", slept)
	}
	if sleptAt[1] < 2*time.Minute {
		t.Fatalf("the player re-armed the countdown at 1m: the server must not sleep before a full 1m timeout, slept at %v", sleptAt[1])
	}
}

// The login window runs out on its own. A login early in a countdown, from a
// client that never becomes a player, must not delay the sleep at all. Were the
// window never to decay, every sleep after any login (a real player who played
// and left included) would come a full grace late: 60s more billed per sleep
// cycle, with nothing to show it. Production cadence and config.
func TestLoginWindowExpiresBeforeTheIdleDeadline(t *testing.T) {
	var now time.Duration
	var sleptAt []time.Duration
	m := New(hibernatorFunc(func(context.Context, string) error {
		sleptAt = append(sleptAt, now)
		return nil
	}), 8*time.Minute)
	m.UseSnapshots(60*time.Second, 12*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true }) // no player, ever
	m.Seed("s1", false, 0)
	snapshot := func() map[string]int { return map[string]int{} }

	driveProdCadence(m, &now, time.Minute, snapshot) // 1m into the 8m countdown
	m.NoteLogin("s1")
	driveProdCadence(m, &now, 12*time.Minute, snapshot)
	if len(sleptAt) != 1 || sleptAt[0] != 8*time.Minute {
		t.Fatalf("a login 7m before the deadline must not delay the sleep: want one hibernate at 8m, got %v", sleptAt)
	}
}

// NoteLogin ignores a server the monitor does not track: there is no countdown
// to hold, and a login notice must not start one. edgesvc notes every login to a
// running server, whatever this monitor knows of it; Seed is what registers a
// running server, with its plan and timeout.
func TestNoteLoginIgnoresAnUnknownServer(t *testing.T) {
	m := New(&fakeHibernator{called: map[string]int{}}, time.Minute)
	m.UseSnapshots(time.Minute, time.Hour)
	m.Seed("s1", false, 0)
	m.NoteLogin("ghost")
	if m.len() != 1 {
		t.Fatalf("NoteLogin on an unknown id must not create an entry, got %d entries", m.len())
	}
}

// The login hold's effective budget on the production cadence, in the worst
// phase (ADR-0036, 2026-09-23 clarification, item 4). The window is the grace's
// 60s counted in 10s idle ticks, so a login that lands just before a tick loses
// 10s of it to that tick. The RCON poll (statsInterval, 5s in every shipped
// config) is a loop of its own: in the worst phase it samples just after each
// idle tick, so the count the monitor reads shows a player up to 5s after they
// reach `list`. The tick that closes the window still checks occupancy before it
// decides to sleep, so nothing else comes off: 60 - 10 - 5 = 45s from the start
// of the login until `list` must count the player. Held at 45s, asleep at 46s.
func TestLoginHoldBudgetOnProductionCadence(t *testing.T) {
	const loginAt = 480 * time.Second // the 8m countdown's last tick
	for _, tc := range []struct {
		inList time.Duration // from the start of the login until `list` counts the player
		sleeps bool
	}{
		{45 * time.Second, false},
		{46 * time.Second, true},
	} {
		h := &fakeHibernator{called: map[string]int{}}
		polled := 0 // the player count in the last RCON poll
		m := New(h, 8*time.Minute)
		m.UseSnapshots(60*time.Second, 12*time.Second)
		m.SetPlayerSource(func(string) (int, bool) { return polled, true })
		m.Seed("s1", false, 0)
		for now := time.Second; now <= 12*time.Minute; now += time.Second {
			if now == loginAt {
				m.NoteLogin("s1") // just before this second's idle tick: the worst phase
			}
			if now%(4*time.Second) == 0 {
				conns := 0
				if now >= loginAt {
					conns = 1 // the login's session
				}
				m.ApplySnapshot(map[string]int{"s1": conns})
			}
			if now%(10*time.Second) == 0 {
				m.tick(10 * time.Second)
			}
			if now%(5*time.Second) == 0 { // just after this second's idle tick: the worst phase
				polled = 0
				if now >= loginAt+tc.inList {
					polled = 1
				}
			}
		}
		if slept := h.called["s1"] == 1; slept != tc.sleeps {
			t.Fatalf("player counted by `list` %v after the login began: hibernated=%v, want %v (%d hibernates)", tc.inList, slept, tc.sleeps, h.called["s1"])
		}
	}
}

// --- The wake grace (cold wakes only, edgesvc) ---

// The wake grace holds a cold-woken server whatever its signals say: the login
// that woke it is still on its way into `list`, and RCON may not answer yet
// (ADR-0036: the grace covers cold start, login and the first RCON probe).
// Production cadence, with a 1m per-server timeout, so that without the grace it
// would sleep at 60s: no hibernate inside the 60s grace, exactly one by grace
// plus timeout.
func TestWakeGraceHoldsAColdWakeOnProductionCadence(t *testing.T) {
	var now time.Duration
	var sleptAt []time.Duration
	m := New(hibernatorFunc(func(context.Context, string) error {
		sleptAt = append(sleptAt, now)
		return nil
	}), 8*time.Minute)
	m.UseSnapshots(60*time.Second, 12*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, false }) // RCON not answering yet
	m.Seed("s1", false, time.Minute)
	m.Wake("s1")

	driveProdCadence(m, &now, 5*time.Minute, func() map[string]int { return map[string]int{} })
	if len(sleptAt) != 1 {
		t.Fatalf("a woken server nobody joins must hibernate exactly once, got %v", sleptAt)
	}
	if sleptAt[0] <= 60*time.Second || sleptAt[0] > 2*time.Minute {
		t.Fatalf("the server must sleep after its 60s wake grace and by grace + its 1m timeout, slept at %v", sleptAt[0])
	}
}

// A cold wake can land between the decision to sleep and the stop too (each
// server ahead in the tick takes a docker stop). The re-check must honour the
// grace it grants, as the decision would have, and the woken server still idles
// out once the grace and a full countdown have passed.
func TestWakeDuringSleepDecisionIsHeld(t *testing.T) {
	var now time.Duration
	var slept []string
	var sleptAt []time.Duration
	var m *Monitor
	m = New(hibernatorFunc(func(_ context.Context, id string) error {
		if len(slept) == 0 { // first stop of the tick: the other server gets a cold wake
			m.Wake(otherOf(id))
		}
		slept = append(slept, id)
		sleptAt = append(sleptAt, now)
		return nil
	}), time.Minute)
	m.UseSnapshots(time.Minute, time.Hour) // grace 60s; staleness never pauses
	m.SetPlayerSource(func(string) (int, bool) { return 0, true })
	m.Seed("a", false, 0)
	m.Seed("b", false, 0)
	m.ApplySnapshot(map[string]int{})

	for now < 4*time.Minute {
		now += 10 * time.Second
		m.tick(10 * time.Second)
	}
	if len(slept) != 2 || slept[1] != otherOf(slept[0]) {
		t.Fatalf("both servers must sleep, each once, got %v", slept)
	}
	if sleptAt[1] <= 2*time.Minute {
		t.Fatalf("the server woken mid-decision at 1m must be held through its 60s grace and a 1m countdown, slept at %v", sleptAt[1])
	}
}

// --- Hibernating a server with connections open on it is logged (ADR-0036) ---

// captureLog sends the standard logger's output to a buffer, without timestamps,
// for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return &buf
}

// A known RCON zero overrules open connections (occupancy), so a server can be
// hibernated with sessions still open on it. Against a held socket that is the
// fix (wake-01). Against a real player whom `list` leaves out of its count (a
// plugin that replaces /list and prints the visible count first) it is a
// misfire, and the monitor cannot tell the two apart. Nothing downstream records
// the connections: the control node's idle.stop event carries only the timeout,
// and an agent node records no idle event at all. So the monitor logs them. A
// server that sleeps with no connections on it stays quiet.
func TestHibernateUnderLiveConnectionsIsLogged(t *testing.T) {
	logs := captureLog(t)
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, 8*time.Minute)
	m.UseSnapshots(60*time.Second, 12*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true }) // RCON: zero players
	m.Seed("held", false, 0)
	m.Seed("empty", false, 0)

	var now time.Duration
	driveProdCadence(m, &now, 9*time.Minute, func() map[string]int { return map[string]int{"held": 2} })
	if h.called["held"] != 1 || h.called["empty"] != 1 {
		t.Fatalf("both servers must hibernate exactly once, got %v", h.called)
	}
	out := logs.String()
	if !strings.Contains(out, "idle: hibernating held with 2 live connection(s); RCON list reports 0 players") {
		t.Fatalf("hibernating a server under live connections must be logged, got %q", out)
	}
	if n := strings.Count(out, "idle: hibernating"); n != 1 {
		t.Fatalf("only the server with open connections may be logged, got %d lines: %q", n, out)
	}
}

// On a silent edge the connection count is the edge's last report, not a live
// one (mn-07: a known RCON zero still idles the server out then). The log must
// not call those connections live: the edge may have died with them.
func TestHibernateOnSilentEdgeLogsTheLastReportedConnections(t *testing.T) {
	logs := captureLog(t)
	h := &fakeHibernator{called: map[string]int{}}
	m := New(h, time.Minute)
	m.UseSnapshots(time.Minute, 30*time.Second)
	m.SetPlayerSource(func(string) (int, bool) { return 0, true }) // RCON: zero players
	m.Seed("a", false, 0)
	m.ApplySnapshot(map[string]int{"a": 1}) // the edge's last word: one session, then silence
	m.advanceSnapshotClock(-time.Hour)      // edge gone: snapshots are stale

	m.tick(2 * time.Minute)
	if h.called["a"] != 1 {
		t.Fatalf("a stale edge must not keep a server that RCON reports empty awake, got %d", h.called["a"])
	}
	if out := logs.String(); !strings.Contains(out, "idle: hibernating a with 1 connection(s) in the silent edge's last report; RCON list reports 0 players") {
		t.Fatalf("the log must say the count is the silent edge's last report, got %q", out)
	}
}
