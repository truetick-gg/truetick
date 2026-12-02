// Package limbo hosts the in-game wake-limbo engine: parking an eligible
// joining player inside a synthetic world while their server wakes, instead
// of holding them on the login screen (spec 2026-07-14). Engine.Start (Task
// E6) is the real behavior behind the contract Plan 1 wired into
// internal/proxy — a protocol/per-IP gate followed by the full limbo session
// (login -> configuration -> play join -> wait loop, session.go/play.go).
// limbo imports proxy (for Target/EnsureResult); proxy must never import
// limbo — the gate goes through the Deps.StartLimbo closure field, so there
// is no import cycle.
package limbo

import (
	"crypto/rand"
	"log"
	"net"
	"sync"
	"time"

	"mchost/internal/limbo/gen"
	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// Config holds the operator-tunable limits for the limbo engine (cmd/controlplane
// config.go's `limbo` block, Task 1), plus the wait-loop's internal timing
// knobs (KeepAliveEvery/TickEvery/ReadyPause). The latter three are NOT
// exposed in cmd/controlplane's config — they exist so tests can run the
// wait loop at ms-scale instead of real seconds; production always gets the
// zero-value defaults applied by keepAliveEvery/tickEvery/readyPause below.
type Config struct {
	Enabled          bool
	MaxWait          time.Duration
	MaxSessionsPerIP int

	// KeepAliveEvery, TickEvery, ReadyPause: wait-loop internals (Task E5).
	// Zero → defaults 10s / 1s / 1s, applied where the session reads them
	// (not here, so a zero-value Config used directly in a test still needs
	// the helpers below rather than silently running with a 0 ticker).
	KeepAliveEvery time.Duration
	TickEvery      time.Duration
	ReadyPause     time.Duration

	// PreplayDeadline bounds the total time the login+configuration phases
	// may take together (Task E6, carried in from the E3 review): without an
	// overall bound, a client that keeps sending packets fast enough to beat
	// every individual per-read timeout (loginPhase/awaitPacket's 10s) could
	// hold a per-IP session slot forever. Not exposed in cmd/controlplane's
	// config (same reasoning as the wait-loop knobs above — tests need a
	// ms-scale value); production always gets the zero-value default applied
	// by preplayDeadline() below.
	PreplayDeadline time.Duration

	// WriteTimeout bounds every individual clientbound send once the session
	// is in the play/wait-loop phase (Fix 1, final-review fix wave
	// 2026-07-14 — session.go's sendPacket doc): keepalive, actionbar,
	// boss-bar, sound, Transfer, and Disconnect kicks all arm this as a fresh
	// write deadline before each send, so a client that stops reading
	// mid-wait can't block a send (and thus the whole session, holding a
	// per-IP slot and the woken server's Track(+1)) forever. Deliberately
	// NOT floored at PreplayDeadline/phaseDeadline — that bound only covers
	// the pre-play total and may already be long past by the time a
	// long-MaxWait session reaches the wait loop. Not exposed in
	// cmd/controlplane's config (same reasoning as the other wait-loop
	// knobs); production always gets the zero-value default applied by
	// writeTimeout() below.
	WriteTimeout time.Duration
}

// keepAliveEvery returns c.KeepAliveEvery, defaulting to 10s when unset.
func (c Config) keepAliveEvery() time.Duration {
	if c.KeepAliveEvery > 0 {
		return c.KeepAliveEvery
	}
	return 10 * time.Second
}

// tickEvery returns c.TickEvery, defaulting to 1s when unset.
func (c Config) tickEvery() time.Duration {
	if c.TickEvery > 0 {
		return c.TickEvery
	}
	return time.Second
}

// readyPause returns c.ReadyPause, defaulting to 1s when unset.
func (c Config) readyPause() time.Duration {
	if c.ReadyPause > 0 {
		return c.ReadyPause
	}
	return time.Second
}

// preplayDeadline returns c.PreplayDeadline, defaulting to 30s when unset.
func (c Config) preplayDeadline() time.Duration {
	if c.PreplayDeadline > 0 {
		return c.PreplayDeadline
	}
	return 30 * time.Second
}

// writeTimeout returns c.WriteTimeout, defaulting to 10s when unset.
func (c Config) writeTimeout() time.Duration {
	if c.WriteTimeout > 0 {
		return c.WriteTimeout
	}
	return 10 * time.Second
}

// Engine is the limbo takeover engine. The zero value is not useful; construct
// with New.
type Engine struct {
	cfg Config

	// sessionID identifies this engine in every Login Success it sends from
	// protocol 776 on — the equivalent of the random UUID a vanilla server
	// makes once per process (ServerConnectionListener.getSessionId).
	sessionID [16]byte

	mu    sync.Mutex
	perIP map[string]int // clientIP -> in-flight limbo session count, enforces cfg.MaxSessionsPerIP
}

// New constructs an Engine from cfg.
func New(cfg Config) *Engine {
	return &Engine{cfg: cfg, sessionID: newSessionID(), perIP: map[string]int{}}
}

// newSessionID returns a random version-4 UUID, like java.util.UUID.randomUUID
// — what a vanilla server uses for its session id.
func newSessionID() [16]byte {
	var id [16]byte
	_, _ = rand.Read(id[:])   // never fails since Go 1.24 (it aborts the process instead)
	id[6] = id[6]&0x0f | 0x40 // version 4
	id[8] = id[8]&0x3f | 0x80 // IETF variant
	return id
}

// Start is the real wake-limbo takeover (Task E6). It declines fast (false,
// conn never touched) in four cases, checked in order: the engine is
// disabled; the client's protocol hasn't been QA-verified
// (gen.Supported — this also closes off a RegistryBlob-nil zero-write edge,
// since configPhase would otherwise write nothing for a generated-but-unQA'd
// protocol); the protocol has no generated packet-id table at all
// (gen.IDs); or the per-IP session cap (cfg.MaxSessionsPerIP, 0 = no cap) is
// already held by clientIP. Past all four gates it runs the full limbo
// session (session.run: login -> configuration -> play join -> wait loop)
// and BLOCKS until it ends, per proxy.Deps.StartLimbo's doc comment. The
// caller (proxy.Handle) relies on that block: on a true return it just
// returns, and its own `defer conn.Close()` only fires once Start has
// already returned — closing conn out from under a still-running session
// would cut the player off mid-limbo, so the blocking contract is load
// bearing, not incidental.
func (e *Engine) Start(conn net.Conn, hs *protocol.Handshake, t proxy.Target, res <-chan proxy.EnsureResult, clientIP string) bool {
	if !e.cfg.Enabled {
		return false
	}
	// A declined join is invisible to the player (it just falls back to the
	// login-screen hold), so the reason has to reach the operator: without it,
	// "why did the limbo not show up?" is unanswerable from the logs alone.
	if !gen.Supported(hs.ProtocolVersion) {
		log.Printf("limbo: %s: declined (client protocol %d is not in the supported set)", t.ID, hs.ProtocolVersion)
		return false
	}
	ids, ok := gen.IDs(hs.ProtocolVersion)
	if !ok {
		return false
	}

	e.mu.Lock()
	if e.cfg.MaxSessionsPerIP > 0 && e.perIP[clientIP] >= e.cfg.MaxSessionsPerIP {
		e.mu.Unlock()
		log.Printf("limbo: per-IP cap for %q on %s", clientIP, t.ID)
		return false
	}
	e.perIP[clientIP]++
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		if e.perIP[clientIP]--; e.perIP[clientIP] <= 0 {
			delete(e.perIP, clientIP)
		}
		e.mu.Unlock()
	}()

	s := &session{
		conn:          conn,
		hs:            hs,
		t:             t,
		res:           res,
		ids:           ids,
		cfg:           e.cfg,
		start:         time.Now(),
		phaseDeadline: time.Now().Add(e.cfg.preplayDeadline()),
		sessionID:     e.sessionID,
	}
	s.run() // blocks: login -> config -> play -> wait (session.go)

	// res-drain: defensive tidiness. res is buffered(1) and the proxy sends
	// exactly once, so the send can never block (no leak possible) — or, once
	// this join has left a wake that is still running, closes res instead
	// (proxy.leaveWake), which ends this goroutine without waiting out the
	// boot. The drain goroutine keeps the channel empty and documents
	// ownership of res after takeover — the proxy never drains when
	// StartLimbo returned true.
	if !s.resConsumed {
		go func() {
			<-res
		}()
	}
	return true
}
