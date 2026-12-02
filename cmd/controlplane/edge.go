package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/limbo"
	"mchost/internal/proxy"
)

// sessionCounter tracks live splice counts per server inside the edge process.
// The proxy calls Track(±1); a ticker periodically ships Snapshot() to the node
// via EdgeService.ReportSessions. Zero-count servers are omitted (the node
// zeroes any tracked server absent from the snapshot).
type sessionCounter struct {
	mu sync.Mutex
	n  map[string]int
}

func newSessionCounter() *sessionCounter { return &sessionCounter{n: map[string]int{}} }

func (c *sessionCounter) Track(id string, delta int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n[id] += delta
	if c.n[id] <= 0 {
		delete(c.n, id)
	}
}

func (c *sessionCounter) Snapshot() map[string]int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int32, len(c.n))
	for id, v := range c.n {
		if v > 0 {
			out[id] = int32(v)
		}
	}
	return out
}

// wakeLimiter bounds COLD wakes per client IP within a sliding window
// (ADR-0033 layer B). Per-IP keying means an abusive IP cannot exhaust a shared
// budget and deny a victim's own wake. max<=0 disables it (allow everything).
type wakeLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newWakeLimiter(max int, window time.Duration) *wakeLimiter {
	return &wakeLimiter{max: max, window: window, hits: map[string][]time.Time{}}
}

// allow reports whether ip may cold-wake a server now, recording the wake when
// permitted. Sliding window: entries older than window are pruned on access.
func (l *wakeLimiter) allow(ip string) bool {
	if l.max <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := time.Now().Add(-l.window)
	kept := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		if len(kept) == 0 {
			delete(l.hits, ip)
		} else {
			l.hits[ip] = kept
		}
		return false
	}
	l.hits[ip] = append(kept, time.Now())
	return true
}

// runEdge runs the standalone edge proxy: it listens on the public MC port and
// is a thin EdgeService client (resolve/wake) with a local session counter that
// it reports to the node. It holds no DB, Docker, or business logic — minimal
// surface so it almost never needs redeploy (the one thing whose restart kicks
// players).
func runEdge(ctx context.Context, cfg config) error {
	log.Printf("edge: starting listen=%s node=%s", cfg.Listen, cfg.EdgeEndpoint)

	conn, err := grpc.NewClient(cfg.EdgeEndpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	client := clusterv1.NewEdgeServiceClient(conn)

	// Short-TTL resolve cache: serves status pings / proxy-proto lookups by id and
	// lets joins to an already-running server proceed even if the node blips during
	// its own deploy. Keyed by hostname AND mirrored by id.
	var cacheMu sync.Mutex
	byID := map[string]*clusterv1.ResolveResponse{}

	counter := newSessionCounter()
	wakes := newWakeLimiter(cfg.WakeRateMax, cfg.WakeRateWindow.Duration)
	trustedEdge, _ := cfg.trustedEdge()

	// The proxy hands resolve the routing host (protocol.RoutingHost) and logs a
	// failed lookup itself, so neither is repeated here.
	resolve := func(host string) (proxy.Target, error) {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		resp, err := client.Resolve(rctx, &clusterv1.ResolveRequest{Hostname: host})
		t, err := resolvedTarget(resp, err, false)
		if err == nil {
			cacheMu.Lock()
			byID[resp.ServerId] = resp
			cacheMu.Unlock()
		}
		return t, err
	}

	// resolveID is the port-routed counterpart to resolve (hostname): HandleFixed
	// (server-networks phase 1b, ADR-0050) looks a target up by the fixed server
	// id the network-port listener was opened for, never by anything the client
	// sent. It shares the byID cache with resolve so StatusBackend/
	// proxyProtoCapable stay consistent for connections on the port path too.
	resolveID := func(id string) (proxy.Target, error) {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		resp, err := client.ResolveByID(rctx, &clusterv1.ResolveByIDRequest{ServerId: id})
		t, err := resolvedTarget(resp, err, true)
		if err == nil {
			cacheMu.Lock()
			byID[resp.ServerId] = resp
			cacheMu.Unlock()
		}
		return t, err
	}

	// fetchNetworkPorts polls the node's current port->server_id bindings
	// (server-networks phase 1b, ADR-0050) so RunNetworkPorts can keep one
	// listener per binding alive.
	fetchNetworkPorts := func() ([]proxy.PortBinding, error) {
		fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		resp, err := client.NetworkPorts(fctx, &clusterv1.NetworkPortsRequest{})
		if err != nil {
			return nil, err
		}
		out := make([]proxy.PortBinding, 0, len(resp.Bindings))
		for _, b := range resp.Bindings {
			out = append(out, proxy.PortBinding{Port: int(b.Port), ServerID: b.ServerId, Public: b.Public})
		}
		return out, nil
	}

	ensure := func(id string) (string, error) {
		ectx, cancel := context.WithTimeout(ctx, cfg.StartTimeoutModded.Duration+30*time.Second)
		defer cancel()
		resp, err := client.EnsureRunning(ectx, &clusterv1.EnsureRequest{ServerId: id})
		if err != nil {
			return "", err
		}
		// A non-empty deny_reason means the data-plane refused the wake for a
		// known reason (edgesvc.denyReasonForErr) instead of erroring the RPC.
		// Reverse-map it back to the lifecycle sentinel so internal/proxy's
		// errors.Is switch produces the honest player-facing text — this is
		// what carries latch/cooldown/free-tier texts across the edge boundary.
		if resp.DenyReason != "" {
			return "", reasonToSentinel(resp.DenyReason)
		}
		return resp.Addr, nil
	}

	statusBackend := func(id string) (string, bool) {
		cacheMu.Lock()
		defer cacheMu.Unlock()
		if r, ok := byID[id]; ok {
			return r.Addr, r.Running
		}
		return "", false
	}

	proxyProtoCapable := func(id string) bool {
		cacheMu.Lock()
		defer cacheMu.Unlock()
		r, ok := byID[id]
		return ok && r.ProxyProtoCapable
	}

	limboEng := limbo.New(limbo.Config{
		Enabled:          cfg.Limbo.Enabled,
		MaxWait:          cfg.Limbo.MaxWait.Duration,
		MaxSessionsPerIP: cfg.Limbo.MaxSessionsPerIP,
	})

	p := proxy.New(proxy.Deps{
		Resolve:         resolve,
		ResolveID:       resolveID,
		Ensure:          ensure,
		Track:           counter.Track,
		AllowWake:       wakes.allow,
		MOTD:            cfg.MOTD,
		StatusBackend:   statusBackend,
		ProxyProtocolIn: cfg.DataPlane.ProxyProtocol.FromEdge,
		// The edge always OFFERS the header; whether it actually emits is decided
		// per-server by BackendAcceptsProxyProto (= node-computed ProxyProtoCapable,
		// which folds in the node's toBackend). So the edge config's own toBackend is
		// intentionally NOT read here — the node is the single source of truth, which
		// removes the node/edge toBackend-divergence outage hazard.
		ProxyProtocolOut:         true,
		TrustedEdge:              trustedEdge,
		BackendAcceptsProxyProto: proxyProtoCapable,
		StartLimbo:               limboEng.Start,
		LimboAllowModded:         cfg.Limbo.AllowModdedClients,
	})

	// Session-report ticker.
	go func() {
		t := time.NewTicker(cfg.SessionReportInterval.Duration)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				_, err := client.ReportSessions(rctx, &clusterv1.ReportSessionsRequest{Counts: counter.Snapshot()})
				cancel()
				if err != nil {
					log.Printf("edge: report sessions: %v", err)
				}
			}
		}
	}()

	// Network-port listeners (server-networks phase 1b, ADR-0050): one TCP
	// listener per attached network member's dedicated node-local port,
	// reconciled against the node's NetworkPorts RPC every 15s (default). Runs
	// alongside the public hostname-routed listener below for the lifetime of
	// the process; ctx cancellation (process shutdown) closes every listener
	// it holds. p.Acquire/p.Release share the SAME per-Proxy connection budget
	// Serve uses below (fix wave 1 F1) — a flood on a network port draws down
	// the same cap as a flood on the public port instead of growing
	// goroutines/FDs unbounded of its own.
	go proxy.RunNetworkPorts(ctx, fetchNetworkPorts, cfg.NetworkPortBindIPs, 0, p.Acquire, p.Release, p.HandleFixed)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Printf("edge: MC proxy listening on %s", cfg.Listen)
	return p.Serve(ln)
}

// resolvedTarget turns an EdgeService Resolve/ResolveByID outcome into what
// proxy.Deps.Resolve/ResolveID report. Found=false — an unknown host, a
// deleted server, or a private network member, which the data-plane answers
// exactly like a missing one — is proxy.ErrNoServer. An RPC failure stays an
// error that is NOT ErrNoServer: the node didn't answer, so the player is told
// we can't reach the server rather than that it doesn't exist.
func resolvedTarget(resp *clusterv1.ResolveResponse, err error, wireSecret bool) (proxy.Target, error) {
	if err != nil {
		return proxy.Target{}, fmt.Errorf("edge service: %w", err)
	}
	if resp == nil || !resp.Found {
		return proxy.Target{}, proxy.ErrNoServer
	}
	return targetFromResolveResponse(resp, wireSecret), nil
}

// targetFromResolveResponse converts an EdgeService ResolveResponse to a
// proxy.Target. wireSecret gates ForwardingSecret onto the port-routed
// (resolveID) caller only (server-networks phase 1c): the hostname path
// (resolve) must never carry it — a private network member never resolves a
// forwarded session by hostname (1b) — so this strips it defensively even if
// resp somehow carried one (belt-and-suspenders alongside the same guarantee
// already enforced at the data-plane's edgesvc.Server.Resolve).
func targetFromResolveResponse(resp *clusterv1.ResolveResponse, wireSecret bool) proxy.Target {
	t := proxy.Target{
		ID: resp.ServerId, MOTD: resp.Motd, MaxPlayers: int(resp.MaxPlayers),
		WakeBlocked: resp.WakeBlocked, LimboOK: resp.LimboCapable,
		FaviconPNG: resp.FaviconPng,
	}
	if wireSecret {
		t.ForwardingSecret = resp.ForwardingSecret
	}
	return t
}

// reasonToSentinel reverse-maps an EnsureResponse.deny_reason string (set by
// internal/edgesvc's denyReasonForErr on the data-plane side) back to the
// lifecycle sentinel error, so internal/proxy's errors.Is switch sees the same
// error it would see for an in-process (non-edge) wake. An unrecognized reason
// (forward-compat: a newer data-plane speaking a reason this edge binary
// predates) deliberately returns a non-nil generic error rather than nil —
// ensure() must never report success with an empty addr.
func reasonToSentinel(reason string) error {
	switch reason {
	case "latched":
		return lifecycle.ErrStartFailedLatched
	case "cooldown":
		return lifecycle.ErrStartCoolingDown
	case "balance":
		return lifecycle.ErrInsufficientBalance
	case "email":
		return lifecycle.ErrEmailNotVerified
	case "quota":
		return lifecycle.ErrOverQuota
	case "capacity":
		return lifecycle.ErrNodeAtCapacity
	case "free_grant":
		return lifecycle.ErrFreeGrantExhausted
	case "free_pool":
		return lifecycle.ErrFreePoolBusy
	case "spend_cap":
		return lifecycle.ErrSpendCapReached
	case "wake_off":
		return lifecycle.ErrWakeOnJoinDisabled
	case "moving":
		return lifecycle.ErrServerMoving
	case "frozen":
		return lifecycle.ErrAccountFrozen
	case "low_disk":
		return lifecycle.ErrNodeLowOnDisk
	default:
		return fmt.Errorf("ensure running: unknown deny reason %q", reason)
	}
}
