package proxy

import (
	"errors"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"mchost/internal/protocol"
	"mchost/internal/proxyproto"
)

// brandSuffix rides on the synthetic sleep line of every hibernated server's
// MOTD — the one surface every browsing player sees while the host is doing
// its scale-to-zero job. Appended in code (not config) so every node carries
// it regardless of box-local motd wording.
const brandSuffix = " · truetick.gg"

// manualWakeOffMsg is the honest join-kick for a sleeping server whose owner
// turned wake-on-join off: joining must not wake it, only a manual start can.
const manualWakeOffMsg = "This server is asleep and auto-wake is off.\nA server operator can start it from the panel."

// manualSleepLine replaces the global sleep MOTD line when wake-on-join is off,
// so the server list never promises a join-wake that won't happen. brandSuffix
// is appended by the same rule as the default line.
const manualSleepLine = "Sleeping — auto-wake off"

// Target is what Resolve reports about a hostname: the backend server id plus
// everything Handle needs to know before dialing or synthesizing a status
// response.
type Target struct {
	ID         string
	MOTD       string
	MaxPlayers int
	// WakeBlocked = node-computed "join must not wake this server right now"
	// (owner turned wake-on-join off and it's not already running/starting).
	// fail-open: a stale/error resolve reports false, so an outdated cache
	// never wrongly kicks a player who could otherwise wake the server.
	WakeBlocked bool
	// LimboOK: node says the backend can host a limbo wait.
	LimboOK bool
	// ForwardingSecret is the network's proxy's Velocity modern-forwarding
	// secret, present only for a network-member backend reached via
	// ResolveID/HandleFixed (server-networks phase 1c port-routed path) —
	// the limbo forwarding-handshake verification needs it to authenticate
	// a forwarded session. nil on the Resolve/Handle (hostname) path and for
	// a non-member backend. See edgesvc.Resolved.ForwardingSecret.
	ForwardingSecret []byte
	// FaviconPNG is the server's own server-icon.png (64×64 PNG), read by the
	// node off its disk and delivered only for a server that is not running
	// (ADR-0080). nil = no usable icon → the synthetic ping carries no
	// favicon and the client shows its default, exactly as Paper would.
	FaviconPNG []byte
}

// ErrNoServer is what Deps.Resolve and Deps.ResolveID report when the lookup
// itself worked and nothing routes there: an unknown or mistyped hostname, a
// bare IP, a deleted server, or a private network member — which the hostname
// path must answer for exactly like a missing one, or the reply would let
// anyone enumerate private hosts. Any OTHER error means the lookup failed
// (the node's EdgeService unreachable): the player is then told we can't
// reach the server, never that it does not exist.
var ErrNoServer = errors.New("no server at this address")

// Deps are the collaborators the proxy needs. The Ensure/Resolve/Track fields are
// plain functions so the proxy has no compile-time dependency on the concrete
// registry or lifecycle types (registry.Cache and lifecycle.Controller are only
// wired up in main.go). The lifecycle package itself is imported only to inspect
// sentinel error values for player-facing disconnect messages.
type Deps struct {
	// Resolve maps a routing host (protocol.RoutingHost of the handshake's
	// address) to its target; ErrNoServer when nothing routes there.
	Resolve     func(hostname string) (Target, error)
	Ensure      func(id string) (addr string, err error)
	Track       func(id string, delta int)
	MOTD        string
	DialTimeout time.Duration

	// AllowWake, when set, rate-limits COLD wakes (sleeping→running) by the real
	// client IP: an unauthenticated source must not be able to cold-wake servers
	// without bound (wake-bomb / capacity exhaustion, ADR-0036 layer B). It is
	// consulted ONLY when the target server is not already running, so joins to a
	// running server (legit reconnects, shared NAT) are never throttled. Per-IP
	// keying means an abusive IP can't deny a victim's own wake. nil → no limit.
	// Also enforced on the HandleFixed (network-port) path: a sibling container
	// reachable on the same docker0 bridge could otherwise cold-wake a
	// neighbor's server for free (denial-of-wallet, server-networks phase 1b
	// Global Constraints).
	AllowWake func(clientIP string) bool

	// ResolveID looks up a network-port target by its fixed server id — the
	// port-routed counterpart to Resolve, used exclusively by HandleFixed
	// (server-networks phase 1b, ADR-0050). Unlike Resolve, the lookup key
	// comes from which listener accepted the connection, never from anything
	// the client sent. ErrNoServer when the id is gone.
	ResolveID func(id string) (Target, error)

	// HandshakeTimeout bounds how long we wait to read the handshake/status
	// packets before giving up. Without it a silent client pins a goroutine+FD
	// forever (slowloris DoS on the public Minecraft port). 0 → default.
	HandshakeTimeout time.Duration
	// WakeHoldTimeout bounds how long a joining player is held on the login
	// screen while a sleeping server wakes. Past it the proxy sends an honest
	// login-disconnect ("still waking — rejoin") instead of letting the vanilla
	// client hit its own opaque ~30s "Connection timed out". Kept below that
	// client timeout so the message actually arrives. 0 → default 20s.
	WakeHoldTimeout time.Duration
	// StatusBackend, when set, reports the live backend addr and whether the
	// server is running. On a status ping (next=1) the proxy forwards to a running
	// backend so the server list shows the REAL motd/version/online instead of the
	// synthetic "Sleeping" placeholder. nil or running==false → synthetic. Status
	// never wakes a sleeping server. (F2)
	StatusBackend func(id string) (addr string, running bool)

	// ProxyProtocolIn: an MC-aware DDoS edge prepends a PROXY v2 header to every
	// inbound connection (status pings included); strip it and recover the real
	// client IP (ADR-0023). TrustedEdge, if non-empty, restricts which peers we
	// trust a header from — defence in depth behind the firewall allowlist.
	ProxyProtocolIn bool
	TrustedEdge     []*net.IPNet
	// ProxyProtocolOut: emit a PROXY v2 header to the backend. Only honoured when
	// BackendAcceptsProxyProto(id) is true (Paper/Purpur with the proxy-protocol
	// patch) — other server types would read the header as a corrupt packet.
	// Independent of ProxyProtocolIn: the real client IP comes from the inbound
	// connection directly (player → edge) or from a stripped inbound PROXY header
	// when behind a DDoS edge (ProxyProtocolIn). The edge sets this true and lets
	// BackendAcceptsProxyProto make the per-server decision (ADR-0023).
	ProxyProtocolOut         bool
	BackendAcceptsProxyProto func(id string) bool

	// MaxConns bounds the number of connections handled concurrently (M-10). Past
	// the cap, Accept pauses (kernel backlog absorbs the slack) so a flood can't
	// pile up unbounded goroutines/FDs and exhaust the process. 0 → default. This
	// is ONE budget shared by Serve (public hostname port) and the network-port
	// accept loop (RunNetworkPorts/HandleFixed, server-networks phase 1b, fix
	// wave 1 F1) — it is not per-listener.
	MaxConns int

	// StartLimbo, when set, may take over an eligible joining connection and park
	// the player in an in-game limbo while the wake proceeds. Must return quickly
	// with false to decline (engine disabled, unsupported client protocol, per-IP
	// cap); true = it BLOCKS until the session ends and owns draining res.
	StartLimbo func(conn net.Conn, hs *protocol.Handshake, t Target, res <-chan EnsureResult, clientIP string) bool

	// LimboAllowModded lets clients whose handshake carries a non-vanilla tail
	// (Forge/NeoForge append "\0FML…") into the limbo. Off by default: the limbo
	// speaks plain vanilla, and whether a modded client accepts that was never
	// measured — it was assumed. Modern Forge does join vanilla servers, so the
	// assumption is probably too conservative; this flag exists so a live client
	// can settle it instead of a guess. When off, such a join takes the proven
	// login-screen hold path.
	LimboAllowModded bool
}

// EnsureResult is the outcome of an in-flight Ensure call, delivered on the
// channel Handle hands to StartLimbo so a takeover can keep waiting on the
// same wake instead of racing a second one. The channel gets exactly one
// result, or is closed without one once the join has left while the wake
// still runs (leaveWake) — by then only a drain is reading it.
type EnsureResult struct {
	Addr string
	Err  error
}

type Proxy struct {
	d Deps

	// sem is the single per-Proxy connection-handling budget, sized by
	// d.MaxConns. Shared by Serve (public hostname-routed port) AND the
	// network-port accept loop in RunNetworkPorts (server-networks phase 1b)
	// via Acquire/Release — see their doc comments. Fix wave 1 F1: before this,
	// Serve had its own local semaphore and the network-port path had none at
	// all, so a flood reachable only via docker0 (our own stated threat model
	// for that path) could grow goroutines/FDs unbounded in the same process
	// that serves every public player, even while the hostname path stayed
	// under its cap.
	sem chan struct{}

	// waking holds the one Ensure call this proxy has in flight per server id,
	// with the joins waiting on it (see startEnsure / joinWake / leaveWake).
	wakeMu sync.Mutex
	waking map[string]*wakeFlight
}

// wakeFlight is one Ensure call in progress and the joins waiting on its
// result. Every join to a server this proxy is already waking rides that one
// call rather than starting another: a second EnsureRunning would only park
// behind the first on the node's per-server start lock for the whole boot —
// an RPC on the edge and a goroutine on the node, alive long after the hold
// timeout freed the joiner's connection slot (wake-04, B19 fix round 1).
type wakeFlight struct {
	subs     []chan EnsureResult // one per waiting join; each gets exactly one send
	released bool                // a join stopped waiting before the result
}

func New(d Deps) *Proxy {
	if d.DialTimeout == 0 {
		d.DialTimeout = 5 * time.Second
	}
	if d.HandshakeTimeout == 0 {
		d.HandshakeTimeout = 10 * time.Second
	}
	if d.MaxConns <= 0 {
		d.MaxConns = 2048
	}
	if d.WakeHoldTimeout <= 0 {
		d.WakeHoldTimeout = 20 * time.Second
	}
	return &Proxy{d: d, sem: make(chan struct{}, d.MaxConns), waking: map[string]*wakeFlight{}}
}

// startEnsure delivers the result of Ensure(id) on the returned channel: it
// joins the call already in flight for id, or starts one in the background.
// The channel is buffered and gets exactly one send, so the call never blocks
// on a join that stopped waiting; a join that leaves first (leaveWake) has
// its channel closed instead. While the call runs, ensureInFlight(id) reports
// true.
func (p *Proxy) startEnsure(id string) <-chan EnsureResult {
	p.wakeMu.Lock()
	defer p.wakeMu.Unlock()
	if ch, ok := p.subscribeLocked(id); ok {
		return ch
	}
	f := &wakeFlight{}
	p.waking[id] = f
	ch, _ := p.subscribeLocked(id)
	go p.runFlight(id, f)
	return ch
}

// joinWake subscribes to the Ensure this proxy already has in flight for id;
// ok is false, and nothing is started, when there is none.
func (p *Proxy) joinWake(id string) (<-chan EnsureResult, bool) {
	p.wakeMu.Lock()
	defer p.wakeMu.Unlock()
	return p.subscribeLocked(id)
}

// subscribeLocked adds a waiting join to id's flight, if there is one.
// Caller holds p.wakeMu.
func (p *Proxy) subscribeLocked(id string) (chan EnsureResult, bool) {
	f := p.waking[id]
	if f == nil {
		return nil, false
	}
	ch := make(chan EnsureResult, 1)
	f.subs = append(f.subs, ch)
	return ch, true
}

// runFlight makes the one Ensure call of flight f and hands its result to
// every join still waiting on it. The flight is gone from p.waking before any
// join hears the result, so a join that follows is a cold wake again. A join
// released before the result (hold timeout, limbo session over) is logged
// here once per flight, not by a goroutine per released join left waiting
// out a boot that can take StartTimeoutModded.
func (p *Proxy) runFlight(id string, f *wakeFlight) {
	addr, err := p.d.Ensure(id)
	p.wakeMu.Lock()
	if p.waking[id] == f {
		delete(p.waking, id)
	}
	subs, released := f.subs, f.released
	f.subs = nil
	p.wakeMu.Unlock()
	if released {
		log.Printf("proxy: slow wake %s finished after a player was released: addr=%q err=%v", id, addr, err)
	}
	for _, ch := range subs {
		ch <- EnsureResult{addr, err}
	}
}

// leaveWake takes a join that is done with the wake (for whatever reason: the
// result arrived, the hold timeout released the player, the limbo session
// ended) off the flight it rode. If the flight is still running, its channel
// is removed and closed, so the flight holds only joins that still wait and
// a reader still parked on the channel (limbo's res-drain) is let go. A no-op
// once the flight has delivered.
func (p *Proxy) leaveWake(id string, ch <-chan EnsureResult) {
	p.wakeMu.Lock()
	defer p.wakeMu.Unlock()
	f := p.waking[id]
	if f == nil {
		return
	}
	for i, c := range f.subs {
		if c == ch {
			f.subs = append(f.subs[:i], f.subs[i+1:]...)
			f.released = true
			close(c)
			return
		}
	}
}

// ensureInFlight reports whether this proxy is already waking id.
func (p *Proxy) ensureInFlight(id string) bool {
	p.wakeMu.Lock()
	defer p.wakeMu.Unlock()
	return p.waking[id] != nil
}

// Acquire blocks until a connection-handling budget slot is free, then takes
// it. Release must be called exactly once per successful Acquire, typically
// via defer right after spawning the goroutine that will handle the
// connection — see Serve for the canonical pattern. Exported so
// RunNetworkPorts (a different accept loop over the SAME Proxy-wide budget,
// wired from cmd/controlplane/edge.go) can gate its own goroutine spawns on
// it; callers outside that wiring should not need it.
func (p *Proxy) Acquire() { p.sem <- struct{}{} }

// Release returns a slot acquired via Acquire.
func (p *Proxy) Release() { <-p.sem }

// Serve accepts connections on ln until the listener is closed (M-10).
//
// Resilience: a transient Accept error (e.g. EMFILE when the FD table is briefly
// exhausted under a flood) must NOT tear down the public Minecraft port — that
// would turn momentary pressure into a permanent fleet-wide outage. We back off
// and keep serving, returning only when the listener is closed (net.ErrClosed).
//
// Backpressure: Acquire/Release gate a bounded per-Proxy budget (p.sem, sized by
// d.MaxConns) that caps concurrent Handle goroutines; past the cap, Accept
// pauses and the kernel backlog absorbs the slack, so a connection flood can't
// grow unbounded goroutines/FDs. The SAME budget is shared with the
// network-port accept loop (RunNetworkPorts/HandleFixed, server-networks phase
// 1b, fix wave 1 F1) — a flood on either path draws down the one cap.
func (p *Proxy) Serve(ln net.Listener) error {
	for {
		c, err := acceptRetrying(ln, "proxy")
		if err != nil {
			return err // listener closed — graceful shutdown
		}
		p.Acquire() // acquire a slot (blocks at MaxConns → Accept pauses)
		go func() {
			defer p.Release()
			p.Handle(c)
		}()
	}
}

// acceptRetrying returns ln's next connection, riding out transient Accept
// errors (EMFILE while the FD table is briefly exhausted under a flood) with a
// capped exponential backoff, and returns an error only once ln is closed
// (net.ErrClosed). Shared by Serve and the network-port accept loop, so
// neither turns momentary pressure into a port that stays dead. what prefixes
// the log line.
func acceptRetrying(ln net.Listener, what string) (net.Conn, error) {
	var backoff time.Duration
	for {
		c, err := ln.Accept()
		if err == nil {
			return c, nil
		}
		if errors.Is(err, net.ErrClosed) {
			return nil, err
		}
		if backoff == 0 {
			backoff = 5 * time.Millisecond
		} else {
			backoff *= 2
		}
		if backoff > time.Second {
			backoff = time.Second
		}
		log.Printf("%s: accept error (retrying in %v): %v", what, backoff, err)
		time.Sleep(backoff)
	}
}

// Handle processes one client connection arriving on the public,
// hostname-routed MC port: the target server is whatever Deps.Resolve reports
// for the handshake's routing host (protocol.RoutingHost of its ServerAddress).
// An address that routes nowhere, or a lookup that fails, is answered with a
// readable refusal (Refuse) rather than a bare close.
func (p *Proxy) Handle(conn net.Conn) {
	defer conn.Close()
	client, raw, hs, ok := p.readHandshake(conn)
	if !ok {
		return
	}
	// Look up the routing host (lower-case, no SRV trailing dot), never the raw
	// address — which stays untouched in raw/hs for the backend and the limbo's
	// Transfer.
	host := protocol.RoutingHost(hs.ServerAddress)
	t, err := p.d.Resolve(host)
	switch {
	case errors.Is(err, ErrNoServer):
		log.Printf("proxy: no server for hostname %q", hs.ServerAddress)
		Refuse(conn, hs, UnroutedMsg(host))
		return
	case err != nil:
		log.Printf("proxy: resolve %q: %v", hs.ServerAddress, err)
		Refuse(conn, hs, UnreachableMsg)
		return
	}
	p.serve(conn, client, raw, hs, t, ColdWakeThrottledMsg)
}

// HandleFixed processes one client connection arriving on a network-port
// listener (server-networks phase 1b, ADR-0050): serverID is fixed by which
// port accepted the connection, not by anything the client sent. This is the
// ONLY point of divergence from Handle — everything from here on (wake,
// limbo, cold-wake throttle, session tracking, status/deny texts) runs
// through the exact same serve() as the hostname path, so the two entry
// points cannot drift apart (the class of bug that has bitten agent.go vs
// main.go before: two copies of one flow silently diverging). The one
// difference serve() is told about is whose address the cold-wake limiter
// counted: here it is the proxy that dialed the port, so the throttle kick
// says so (proxiedColdWakeThrottledMsg) instead of blaming the player's IP.
//
// readHandshake still parses the client's own handshake (a valid packet is
// required to read the rest of the connection), but its ServerAddress is
// DELIBERATELY IGNORED for target selection. Verdict S2 (phase-1b spike):
// Velocity forwards the joining player's original virtual host verbatim into
// the handshake it replays to a backend-facing listener — so a connection on
// this port could claim to be joining any other hostname on the fleet.
// Trusting that claim here would let a connection on server A's dedicated
// network port reach server B's forwarding-secret handshake path, defeating
// the privacy the whole network feature exists to provide. ResolveID(id),
// keyed purely by which listener accepted the connection, is the only source
// of Target.
func (p *Proxy) HandleFixed(conn net.Conn, serverID string) {
	defer conn.Close()
	client, raw, hs, ok := p.readHandshake(conn)
	if !ok {
		return
	}
	t, err := p.d.ResolveID(serverID)
	switch {
	case errors.Is(err, ErrNoServer):
		log.Printf("proxy: no server for network-port id %q", serverID)
		Refuse(conn, hs, NoServerMsg)
		return
	case err != nil:
		log.Printf("proxy: resolve network-port id %q: %v", serverID, err)
		Refuse(conn, hs, UnreachableMsg)
		return
	}
	p.serve(conn, client, raw, hs, t, proxiedColdWakeThrottledMsg)
}

// readHandshake reads and validates the client handshake shared by Handle and
// HandleFixed: bounds the read under HandshakeTimeout (a client that connects
// and stays silent must not pin a goroutine+FD forever — slowloris DoS), then
// strips an inbound PROXY v2 header when an MC-aware DDoS edge is configured
// to send one (ADR-0023), then reads and parses the handshake packet itself.
// ok is false whenever the connection should just be silently dropped
// (protocol error, slowloris timeout, untrusted PROXY peer); every failure
// path already logs what it needs to, so callers just return.
func (p *Proxy) readHandshake(conn net.Conn) (client *net.TCPAddr, raw []byte, hs *protocol.Handshake, ok bool) {
	// Cleared below (in serve) before splicing a healthy login session.
	_ = conn.SetReadDeadline(time.Now().Add(p.d.HandshakeTimeout))

	client, _ = conn.RemoteAddr().(*net.TCPAddr)
	if p.d.ProxyProtocolIn {
		if len(p.d.TrustedEdge) > 0 && !ipAllowed(conn.RemoteAddr(), p.d.TrustedEdge) {
			log.Printf("proxy: PROXY header from untrusted peer %s", conn.RemoteAddr())
			return nil, nil, nil, false
		}
		real, err := proxyproto.ReadHeader(conn)
		if err != nil {
			log.Printf("proxy: read PROXY header from %s: %v", conn.RemoteAddr(), err)
			return nil, nil, nil, false
		}
		if real != nil {
			client = real
		}
	}

	var body []byte
	var err error
	raw, body, err = protocol.ReadPacket(conn)
	if err != nil {
		return nil, nil, nil, false
	}
	hs, err = protocol.ParseHandshake(body)
	if err != nil {
		return nil, nil, nil, false
	}
	return client, raw, hs, true
}

// serve runs the shared post-resolve flow for both Handle and HandleFixed:
// status forwarding / synthetic sleep response, the wake-blocked kick,
// cold-wake rate-limit, connection tracking, wake (with limbo takeover), and
// the login splice. Everything below treats t as the resolved truth
// regardless of how the caller obtained it (hostname Resolve vs fixed
// ResolveID). throttledMsg is the kick for a join the cold-wake limiter
// refuses; it depends on whose address the limiter counted (see HandleFixed).
func (p *Proxy) serve(conn net.Conn, client *net.TCPAddr, raw []byte, hs *protocol.Handshake, t Target, throttledMsg string) {
	if hs.NextState == 1 { // status ping: never wakes a sleeping server
		// If the server is running, forward the ping to the live backend so the
		// list shows the real motd/version/online. Fall back to synthetic on a
		// dial failure (container just died / port churn) or when not running.
		if p.d.StatusBackend != nil {
			if addr, running := p.d.StatusBackend(t.ID); running && addr != "" {
				if backend, err := net.DialTimeout("tcp", addr, p.d.DialTimeout); err == nil {
					defer backend.Close()
					if !p.emitProxyHeader(backend, t.ID, client) {
						return
					}
					if _, werr := backend.Write(raw); werr == nil { // replay handshake
						// Clear the handshake deadline so a forwarded status
						// exchange isn't truncated mid-splice.
						_ = conn.SetReadDeadline(time.Time{})
						splice(conn, backend)
					}
					return
				}
				// dial failed → fall through to synthetic
			}
		}
		_, _, _ = protocol.ReadPacket(conn) // Status Request (empty packet)
		sleepLine := p.d.MOTD
		if t.WakeBlocked {
			sleepLine = manualSleepLine
		}
		if !strings.Contains(sleepLine, "truetick.gg") {
			sleepLine += brandSuffix
		}
		_ = protocol.WriteStatus(conn, protocol.Status{
			Description: sleepDescription(t.MOTD, sleepLine),
			Protocol:    hs.ProtocolVersion,
			MaxPlayers:  t.MaxPlayers,
			FaviconPNG:  t.FaviconPNG,
			// The sleep hint always rides in the player-count tooltip too: a
			// two-line MOTD leaves it no visible line (ADR-0080).
			Sample: []string{"§7" + sleepLine},
		})
		if ping, _, err := protocol.ReadPacket(conn); err == nil {
			_, _ = conn.Write(ping) // Pong echoes the Ping packet (same id 0x01 + long)
		}
		return
	}

	// Owner turned wake-on-join off and the server is not up: honest kick, no
	// wake, no Track (no session is being made). Fast path — the depth gate in
	// the waker closures covers a stale edge binary that predates this check.
	if t.WakeBlocked {
		denyLogin(conn, manualWakeOffMsg)
		return
	}

	// Cold-wake rate-limit (ADR-0036 layer B): bound how often an unauthenticated
	// source can COLD-wake servers (wake-bomb / capacity exhaustion). Only gate a
	// cold wake — a join to an already-running server is cheap and must not be
	// throttled (legit reconnects, players behind a shared NAT). Per-IP keying
	// means an abusive IP cannot deny a victim's own wake.
	//
	// A join to a server this proxy is ALREADY waking is not a new cold wake
	// either (wake-04): it rides the Ensure in flight (joinWake) — no second
	// call, so no RPC and nothing parked on the node — and charging it made
	// every rejoin during a long (modded) boot spend the budget. Joining and
	// the exemption are one step: a join is exempt only if it actually rides
	// a wake, never because one was running a moment earlier. Every Ensure
	// this proxy starts for a server that isn't running still passes the
	// limiter, so it still bounds how many sleeping servers one IP can wake.
	resCh, joined := p.joinWake(t.ID)
	if p.d.AllowWake != nil && !joined {
		running := false
		if p.d.StatusBackend != nil {
			_, running = p.d.StatusBackend(t.ID)
		}
		if !running {
			ip := ""
			if client != nil {
				ip = client.IP.String()
			}
			if !p.d.AllowWake(ip) {
				log.Printf("proxy: cold-wake throttled for %s from %q", t.ID, ip)
				denyLogin(conn, throttledMsg)
				return
			}
		}
	}

	// login: count the session BEFORE waking so it holds conns>0 across the wake:
	// while the server boots its RCON player count is unknown, and the idle
	// monitor falls back to connections. A connection is not a player, though:
	// once RCON answers, only real players keep the server awake (ADR-0036).
	p.d.Track(t.ID, +1)
	defer p.d.Track(t.ID, -1)

	if !joined {
		resCh = p.startEnsure(t.ID)
	}
	defer p.leaveWake(t.ID, resCh)

	// Limbo takeover (spec 2026-07-14): an eligible joiner waits in-game
	// instead of on the login screen. Eligibility here covers what the proxy
	// alone can see (backend capability, vanilla-shaped handshake, not
	// running); the engine itself declines on client protocol / IP cap /
	// enabled-flag and we fall back to the hold path below.
	if p.d.StartLimbo != nil {
		running := false
		if p.d.StatusBackend != nil {
			_, running = p.d.StatusBackend(t.ID)
		}
		switch {
		case running:
			// nothing to wait for — straight to the splice below
		case !t.LimboOK:
			log.Printf("limbo: %s: not offered (backend not limbo-capable: not paper-family/vanilla >= 1.20.5)", t.ID)
		case hs.AddressExtra != "" && !p.d.LimboAllowModded:
			log.Printf("limbo: %s: not offered (non-vanilla handshake, client protocol %d; limbo.allowModdedClients is off)", t.ID, hs.ProtocolVersion)
		default:
			ip := ""
			if client != nil {
				ip = client.IP.String()
			}
			if p.d.StartLimbo(conn, hs, t, resCh, ip) {
				return // limbo owned the session (and drained resCh)
			}
			// The engine declined (disabled / unsupported protocol / per-IP cap);
			// it logs the reason itself. Fall through to the hold path.
		}
	}

	var addr string
	var err error
	select {
	case res := <-resCh:
		addr, err = res.Addr, res.Err
	case <-time.After(p.d.WakeHoldTimeout):
		// Honest hold limit: tell the player what's happening instead of letting
		// the vanilla client time out opaquely. The wake keeps going in the
		// background (lifecycle latch/cooldown bounds it); the player rejoins
		// onto a running server. Leaving (the deferred leaveWake) marks the
		// wake released, and runFlight logs how it finished.
		denyLogin(conn, SlowWakeMsg)
		return
	}
	if err != nil || addr == "" {
		log.Printf("proxy: wake %s: %v", t.ID, err)
		// Best-effort: send a human-readable login-disconnect so the player sees
		// a message instead of an abrupt "Connection lost". Non-vanilla clients may
		// not render it, but the latch/cooldown resource protection works regardless.
		denyLogin(conn, WakeDenyMessage(err))
		return
	}
	// Nothing has been written to the client yet on any of the three failures
	// below, so a login Disconnect is still valid: the player reads why
	// instead of a bare "Connection lost" (wake-08).
	backend, err := net.DialTimeout("tcp", addr, p.d.DialTimeout)
	if err != nil {
		log.Printf("proxy: dial backend %s (%s): %v", t.ID, addr, err)
		denyLogin(conn, BackendNoAnswerMsg)
		return
	}
	defer backend.Close()

	if !p.emitProxyHeader(backend, t.ID, client) {
		denyLogin(conn, BackendNoAnswerMsg)
		return
	}
	if _, err := backend.Write(raw); err != nil { // replay handshake
		denyLogin(conn, BackendNoAnswerMsg)
		return
	}
	// Healthy login session: clear the handshake deadline so a long-lived,
	// legitimately-quiet connection isn't torn down mid-game.
	_ = conn.SetReadDeadline(time.Time{})
	splice(conn, backend)
}

// emitProxyHeader writes a PROXY v2 header carrying the real client IP to the
// backend when proxy-protocol-out is enabled and the backend (Paper/Purpur) can
// read it (ADR-0023). Used by both the login splice and the F2 status forward —
// a Paper backend with proxy-protocol on expects the header on every connection,
// status pings included. Returns false only when a write was attempted and
// failed (caller should drop the connection); a skipped emit returns true.
func (p *Proxy) emitProxyHeader(backend net.Conn, id string, client *net.TCPAddr) bool {
	if !(p.d.ProxyProtocolOut && client != nil &&
		p.d.BackendAcceptsProxyProto != nil && p.d.BackendAcceptsProxyProto(id)) {
		return true
	}
	dst, _ := backend.RemoteAddr().(*net.TCPAddr)
	if dst == nil {
		return true
	}
	if err := proxyproto.WriteHeader(backend, client, dst); err != nil {
		log.Printf("proxy: write PROXY header to %s: %v", id, err)
		return false
	}
	return true
}

// Refuse answers a connection the proxy will not route with msg instead of a
// bare close, in whichever state the client asked for: a server-list ping
// (next state 1) gets a status entry whose description is msg, anything else
// (a login, or a 1.20.5+ transfer) gets a login Disconnect. A bare close reads
// as "Can't connect to server" / "Connection lost" — the same as the host
// being down. Exported for the front-proxy, so a refusal is byte-identical
// wherever the player lands (which is also what keeps a private network
// member indistinguishable from a missing server when the front-proxy routes
// its name to the node edge).
func Refuse(conn net.Conn, hs *protocol.Handshake, msg string) {
	if hs.NextState == 1 {
		_, _, _ = protocol.ReadPacket(conn) // Status Request (empty packet)
		_ = protocol.WriteStatus(conn, protocol.Status{Description: msg, Protocol: hs.ProtocolVersion})
		if ping, _, err := protocol.ReadPacket(conn); err == nil {
			_, _ = conn.Write(ping) // Pong echoes the Ping packet
		}
		return
	}
	denyLogin(conn, msg)
}

// kickWriteTimeout bounds the Disconnect write in denyLogin. A real client's
// socket takes a Disconnect this small into its kernel buffer at once, so it
// never fires there; it exists so a peer that connects and never reads (or a
// transport with no buffer, like net.Pipe) cannot pin the handler — and its
// slot of the shared connection budget — on the write.
const kickWriteTimeout = 500 * time.Millisecond

// denyLogin sends an honest login-state Disconnect to a joining player, then
// drains the Login Start the client queued right after its handshake so the
// caller's deferred Close() sends a clean FIN instead of an RST. A close() on a
// socket with unread inbound data resets the connection on Linux; the client
// then surfaces "SocketException: Connection reset" and never renders the
// message we just wrote (the status path drains its Status Request for the same
// reason). The read deadline is reset first: it may already have expired during
// the wake hold, and a ReadPacket under an expired deadline returns instantly
// and drains nothing. A write that fails skips the drain: the message cannot
// arrive, so there is nothing to protect.
func denyLogin(conn net.Conn, msg string) {
	_ = conn.SetWriteDeadline(time.Now().Add(kickWriteTimeout))
	if err := protocol.WriteLoginDisconnect(conn, msg); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, _ = protocol.ReadPacket(conn) // drain Login Start → Close() sends FIN, not RST
}

// splice copies bidirectionally until either side closes.
func splice(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	<-done
}

func ipAllowed(a net.Addr, nets []*net.IPNet) bool {
	ta, ok := a.(*net.TCPAddr)
	if !ok {
		return false
	}
	for _, n := range nets {
		if n.Contains(ta.IP) {
			return true
		}
	}
	return false
}
