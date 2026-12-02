package proxy

import (
	"context"
	"log"
	"net"
	"strconv"
	"time"
)

// PortBinding is one node-local port -> server_id mapping the edge should
// listen for (server-networks phase 1b, ADR-0050). Deliberately a local type
// rather than a re-export of edgesvc.PortBinding: internal/proxy is a leaf
// package today (no dependency on internal/edgesvc, which is data-plane-only
// and never runs inside the standalone edge process this file serves), and
// this shape is trivial enough that the wire boundary — cmd/controlplane/
// edge.go converting clusterv1.NetworkPortBinding into this — costs nothing
// while keeping that leaf-ness. Field-for-field identical to
// edgesvc.PortBinding on purpose.
type PortBinding struct {
	Port     int
	ServerID string
	// Public marks an external-backend port (another host dials in, not a
	// sibling docker0-bound container): openPort binds it on 0.0.0.0 instead
	// of the reconciler's configured bindIPs. False (the default) keeps the
	// existing node-local network-member behavior untouched.
	Public bool
}

// defaultNetworkPortInterval is how often RunNetworkPorts re-fetches the
// desired binding set when the caller passes interval<=0.
const defaultNetworkPortInterval = 15 * time.Second

// RunNetworkPorts keeps one TCP listener per (bindIP, port) alive for every
// currently-desired PortBinding, routing each accepted connection to handle
// with the binding's fixed server id (HandleFixed — never Resolve; see its
// doc comment, server-networks phase 1b, ADR-0050). It polls fetch every
// interval (default 15s), diffs the result against the listeners it already
// holds, opens whatever is new (or whose server id changed) and closes
// whatever is no longer desired. A fetch error is logged and every existing
// listener is left running untouched — a transient control-plane blip must
// never drop live network-port connections. Binding a given IP can fail
// (e.g. the docker0 gateway address on a dev machine with no docker0
// interface): that IP is logged once and skipped, and the reconciler keeps
// trying the remaining bindIPs for that port. Blocks until ctx is done, then
// closes every listener it holds.
//
// acquire/release gate the SAME per-Proxy connection budget Serve uses for
// the public hostname-routed port (fix wave 1 F1, review of task 5): the
// accept loop calls acquire before spawning handle's goroutine and release
// once it returns, exactly mirroring Serve's Accept/backpressure pattern, so
// a flood on a network port (reachable from any docker0-bound sibling
// container — our own stated threat model for this path) draws down the
// SAME cap as a flood on the public port instead of growing goroutines/FDs
// with no bound of its own. Callers normally pass a *proxy.Proxy's
// Acquire/Release/HandleFixed (see cmd/controlplane/edge.go); tests may pass
// no-op funcs when budget-sharing isn't what's under test.
func RunNetworkPorts(ctx context.Context, fetch func() ([]PortBinding, error), bindIPs []string, interval time.Duration, acquire, release func(), handle func(conn net.Conn, serverID string)) {
	if interval <= 0 {
		interval = defaultNetworkPortInterval
	}
	r := &portReconciler{
		bindIPs:   bindIPs,
		acquire:   acquire,
		release:   release,
		handle:    handle,
		bindings:  map[int]PortBinding{},
		listeners: map[int][]net.Listener{},
		warnedIPs: map[string]bool{},
	}
	defer r.closeAll()

	r.reconcile(fetch)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.reconcile(fetch)
		}
	}
}

// portReconciler tracks the listeners RunNetworkPorts currently holds. Every
// method runs on the single goroutine driving RunNetworkPorts's loop (the
// listener accept-loop goroutines only ever call the caller's handle, never
// touch reconciler state), so no locking is needed here.
type portReconciler struct {
	bindIPs []string
	acquire func() // shared per-Proxy conn budget (fix wave 1 F1) — see RunNetworkPorts doc
	release func()
	handle  func(conn net.Conn, serverID string)

	bindings  map[int]PortBinding    // port -> the binding currently served
	listeners map[int][]net.Listener // port -> listeners (one per bindIP that bound successfully)
	// warnedIPs suppresses repeat bind-failure log lines for an IP (see
	// openPort) — but it never resets: it lives as long as the reconciler
	// (the edge process), not as long as any one bind failure. Known
	// limitation (fix wave 1, minor b): if docker0 doesn't exist yet when the
	// edge starts and then comes up later (container runtime started after
	// the edge, or the bridge recreated), warnedIPs already latched "true"
	// for that IP means later bind failures on it go silent — and per minor
	// (a) above, openPort itself never retries a partial bind anyway, so this
	// mostly just means the operator loses the log line pointing at why.
	warnedIPs map[string]bool // bindIP -> already logged a bind failure for it
}

// reconcile fetches the desired binding set and brings the held listeners in
// line with it. A fetch error leaves every existing listener untouched.
func (r *portReconciler) reconcile(fetch func() ([]PortBinding, error)) {
	desired, err := fetch()
	if err != nil {
		log.Printf("proxy: netports: fetch failed, keeping %d existing listener(s): %v", len(r.bindings), err)
		return
	}
	want := make(map[int]PortBinding, len(desired))
	for _, b := range desired {
		want[b.Port] = b
	}

	// Close ports no longer desired, or whose server id changed — a reused
	// port must never keep routing to its previous server.
	//
	// Known limitation (fix wave 1, minor c): closePort and the matching
	// openPort below run in the same reconcile pass but are NOT atomic — the
	// port is fully closed for the gap between them (this pass's remaining
	// work, at minimum). A player connecting to that port in that window sees
	// a plain TCP refused instead of an instant reroute to the new server id.
	// Honest limitation, not fixed here: a server-id change on a live
	// network port is rare (member swap on an existing attachment) and the
	// window is one reconcile pass wide (default 15s ceiling, usually much
	// less), not unbounded.
	for port, cur := range r.bindings {
		if nb, ok := want[port]; ok && nb.ServerID == cur.ServerID {
			continue
		}
		r.closePort(port)
	}

	// Open every desired port not already held.
	for port, b := range want {
		if _, ok := r.bindings[port]; ok {
			continue
		}
		r.openPort(b)
	}
}

// openPort binds b.Port on every configured bindIP and starts an accept loop
// on each listener that came up. A per-IP bind failure is logged once (ever,
// for that IP) and otherwise skipped so the remaining bindIPs still get a
// listener. If NO bindIP could bind, the port is left absent from r.bindings
// so the next reconcile retries it.
//
// Known limitation (fix wave 1, minor a): a PARTIAL bind — some bindIPs
// succeeded, at least one failed — is sticky. Once b.Port is in r.bindings
// with fewer than len(r.bindIPs) listeners, reconcile's "already held, skip"
// check (see reconcile) means openPort is never called again for that port
// while its server id stays the same, so the missing bindIP is never
// retried. The only way to pick it up is a detach+reattach of the member
// (which changes the server id, forcing closePort+openPort) or a process
// restart. Most concretely: an edge that starts before docker0 exists on
// that box (ordering hazard on boot) will run with loopback-only listeners
// for every network port opened before docker0 came up, and stays that way
// until the affected members are detached/reattached.
func (r *portReconciler) openPort(b PortBinding) {
	bindIPs := r.bindIPs
	if b.Public {
		// External-backend port: another host dials this directly, so bind
		// every interface (ufw gates actual exposure at the host firewall).
		// Never widen r.bindIPs itself here — network-member ports on this
		// same reconciler must stay node-local (loopback+docker0 only).
		bindIPs = []string{"0.0.0.0"}
	}
	var opened []net.Listener
	for _, ip := range bindIPs {
		addr := net.JoinHostPort(ip, strconv.Itoa(b.Port))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			if !r.warnedIPs[ip] {
				log.Printf("proxy: netports: listen %s: %v (further bind failures on %s suppressed)", addr, err, ip)
				r.warnedIPs[ip] = true
			}
			continue
		}
		opened = append(opened, ln)
		go r.acceptLoop(ln, b.ServerID)
	}
	if len(opened) == 0 {
		log.Printf("proxy: netports: server %s port %d: no listener could bind on any configured IP", b.ServerID, b.Port)
		return
	}
	r.listeners[b.Port] = opened
	r.bindings[b.Port] = b
}

// closePort closes and forgets every listener held for port.
func (r *portReconciler) closePort(port int) {
	for _, ln := range r.listeners[port] {
		_ = ln.Close()
	}
	delete(r.listeners, port)
	delete(r.bindings, port)
}

// closeAll closes every listener the reconciler currently holds.
func (r *portReconciler) closeAll() {
	for port := range r.bindings {
		r.closePort(port)
	}
}

// acceptLoop accepts connections on ln until it is closed, handing each one
// to handle with the fixed serverID captured at listener-creation time.
//
// Backpressure (fix wave 1 F1): acquire is called BEFORE spawning handle's
// goroutine, exactly where Serve calls its own Acquire — so once the shared
// budget is exhausted, this Accept loop pauses too (kernel backlog absorbs
// the slack) instead of piling up unbounded goroutines/FDs, the same
// property the hostname path already had and the network-port path
// previously lacked entirely.
//
// Resilience (B19, wake-14): a transient Accept error is retried with the
// same backoff as Serve (acceptRetrying). Returning on it used to leave the
// port dead for good: the listener stayed in r.bindings, so reconcile never
// reopened it. The loop now ends only when the listener is closed.
func (r *portReconciler) acceptLoop(ln net.Listener, serverID string) {
	for {
		c, err := acceptRetrying(ln, "proxy: netports: "+ln.Addr().String())
		if err != nil {
			return // closed by closePort/closeAll
		}
		r.acquire()
		go func() {
			defer r.release()
			r.handle(c, serverID)
		}()
	}
}
