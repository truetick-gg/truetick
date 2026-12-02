package clustersvc

import (
	"context"
	"log"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/registry"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

// Gates resolves a server's owner and the central money/email/quota verdicts.
type Gates interface {
	// AccountAndFlags returns the owner account, its quota-exceeded flag, the
	// server's billing plan ("free" | "metered" | "flat"), and whether the
	// server exists. Backed by control's store/cache. Plan is needed so
	// AuthorizeWake can scope the free-grant check to free-plan servers only.
	AccountAndFlags(ctx context.Context, serverID string) (account string, quotaExceeded bool, plan string, ok bool)
	BalanceOK(ctx context.Context, account string) bool
	EmailOK(ctx context.Context, account string) bool // always true when email-verify disabled
	// GrantOK reports whether a free-plan account is still under its monthly
	// free-tier awake-seconds grant. Only consulted for free-plan servers
	// (a paid server is never grant-blocked).
	GrantOK(ctx context.Context, account string) bool
	// SpendCapOK reports whether a metered-plan account is still under its
	// monthly spend cap (spec 2026-07-07). Only consulted for metered-plan
	// servers — flat and free servers are never spend-cap-blocked. The
	// implementation is expected to fail OPEN (a read error or unset cap
	// returns true) — a cap is a user convenience, not a security gate.
	SpendCapOK(ctx context.Context, account string) bool
	// FrozenOK reports whether an account is NOT frozen (admin-ops, slice 3) —
	// true means clear to wake. Checked FIRST after the account lookup, before
	// quota/balance/email, so an operator freeze always wins. Implementations
	// are expected to fail OPEN (a read error returns true) — freeze is ops
	// tooling, not a security boundary, and a DB blip must never brick starts.
	FrozenOK(ctx context.Context, account string) bool
	// Moving reports whether serverID currently has a move to another node in
	// flight (internal/servermove.Inflight, task 6's move pipeline). Checked
	// right after FrozenOK, before quota/balance/email/grant/spend_cap: a
	// move is not economic and its refusal must be unambiguous. true refuses
	// the wake — a container started on the source mid-copy would make the
	// destination's copy stale.
	Moving(serverID string) bool
}

// NodeLiveness records liveness from agent heartbeats.
type NodeLiveness interface {
	MarkAlive(nodeID string, snap *clusterv1.CapacitySnapshot, containers []*clusterv1.ContainerState)
}

// StateSink is implemented by registry.Cache — writes state/addr mutations
// through to the central DB and updates the in-memory projection.
type StateSink interface {
	SetState(id string, s lifecycle.State)
	SetAddr(ctx context.Context, id, addr string) error
}

// ServerSource is implemented by registry.Cache — supplies the per-node
// server slice and a pub/sub channel for live deltas (WatchServers).
type ServerSource interface {
	ListForNode(nodeID string) []lifecycle.ServerRecord
	Subscribe(nodeID string) (<-chan registry.CacheEvent, func())
	GetServer(ctx context.Context, id string) (store.Server, bool)
	// NetworkProxyForNode resolves which proxy of networkID serves nodeID —
	// see specForWatch below, the only caller. Replaces the single-anchor
	// ProxyServerIDForNetwork (server-networks phase 1c): with one proxy per
	// node (multi-region networks), "the network's proxy" is not a single
	// value any more, and stamping a backend's spec with the wrong node's
	// proxy id hands limbo the wrong forwarding.secret — the login then
	// dies on HMAC verification with no useful error (Task 5). "" with a
	// nil error means the network has no proxy on nodeID yet; that is not
	// an error, so a caller must not treat it as one.
	NetworkProxyForNode(ctx context.Context, networkID, nodeID string) (string, error)
	// BackendsOnNode lists the non-proxy members of networkID living on
	// nodeID — see specForWatch below, its only caller (network-config-ownership
	// Task 3): fills a VELOCITY proxy's NetworkMembers with the backends on
	// its OWN node, same same-node invariant NetworkProxyForNode relies on.
	BackendsOnNode(ctx context.Context, networkID, nodeID string) ([]string, error)
	// NetworkAuthMode resolves networkID's current Velocity forwarding-auth
	// mode straight from the DB — see specForWatch below, its only caller
	// (network-config-ownership Task 6 addendum §3.1). specForWatch calls
	// this on EVERY push, not only right after SetNetworkAuthMode's
	// cache-level repush, so a control-plane restart (which repopulates this
	// interface's cache fresh from GetServer/ListServers — neither of which
	// carries auth_mode, it lives on server_networks, not servers) never
	// leaves an agent's spec silently stuck on a stale or blank mode.
	NetworkAuthMode(ctx context.Context, networkID string) (string, error)
	// Get returns the in-memory projection for id (state + node), without a DB
	// round-trip. Heartbeat uses it for both the ownership check and the
	// write-on-change comparison — see the incident note in Heartbeat below.
	Get(id string) (lifecycle.ServerRecord, bool)
	// NeedsPersist reports whether id's in-memory state has not yet been
	// successfully written to the store (registry.Cache.SetState marks this
	// on a store-write error). Heartbeat's write-on-change comparison must
	// consult it: comparing only against the in-memory projection considers
	// the DB "caught up" as soon as SetState is called, even when the actual
	// store write failed — a repeated report of the SAME state would then be
	// skipped forever and the DB row would never retry.
	NeedsPersist(id string) bool
}

// specForWatch converts full to a ServerSpec for the WatchServers push: the
// agent is DB-less and cannot look up server_networks itself, so control
// resolves the network facts here, at push time — the same reason
// network_id/network_port already ride the spec (ADR-0050).
//
// The resolution itself lives in registry.EnrichNetworkSpec, NOT here, and
// that is the point (whole-branch review C2/C3): WatchServers is only ONE of
// the ways a spec reaches an agent. cluster/remote.go's StartAsync / Restart
// / RestartAsync / Provision build theirs from a plain store row, and
// AgentStore.Put then replaces the agent's enriched copy with it wholesale;
// the control node's own PreStart never went through here at all. Keeping
// the enrichment inline here is exactly what let those paths ship a spec
// with an empty NetworkAuthMode — which both renderers read as a legitimate
// "leave it alone", so the panel reported an applied configuration that had
// never been written. See EnrichNetworkSpec's doc for the per-field rules.
func specForWatch(ctx context.Context, src ServerSource, full store.Server) *clusterv1.ServerSpec {
	return cluster.SpecFromStore(registry.EnrichNetworkSpec(ctx, src, full))
}

// EventRecorder is implemented by store.Store — records forensic timeline
// events for the admin-only server-history surface. Optional on ControlServer
// (nil disables remote-transition recording); best-effort by contract, so
// ReportState only logs a recording failure, it never fails the RPC.
type EventRecorder interface {
	RecordServerEvent(ctx context.Context, e store.ServerEvent) error
}

// RegionRoute is one hostname → node backend mapping for a region.
type RegionRoute struct {
	Hostname string
	NodeAddr string
}

// RegionRouter computes the hostname→node-addr routes for a region (used by
// the front-proxy to splice players to the node currently hosting a server).
type RegionRouter interface {
	RegionRoutes(ctx context.Context, region string, nodeEdgePort int) ([]RegionRoute, error)
}

// crashMark remembers the last operator alert for a server so an identical
// repeat inside the cooldown stays silent.
type crashMark struct {
	reason string
	at     time.Time
}

// ControlServer implements clusterv1.ControlServiceServer.
type ControlServer struct {
	clusterv1.UnimplementedControlServiceServer
	gates      Gates
	nodes      NodeLiveness
	sink       StateSink
	src        ServerSource
	statsCache *StatsCache
	routes     RegionRouter
	startErr   func(ctx context.Context, id, msg string) error
	installErr func(ctx context.Context, id, msg string) error
	events     EventRecorder

	// dipDetector/onDip feed lag-diagnosis auto-snapshots for AGENT-NODE
	// servers — see SetDipDetector's doc comment for the full story. Both
	// nil-safe: ReportStats guards dipDetector != nil itself (DipDetector's
	// own Observe/Evict are not nil-receiver-safe, same discipline
	// serverstats.Collector uses for its own dipDetector field).
	dipDetector *serverstats.DipDetector
	onDip       func(serverID string)

	// alerter/alertTarget feed the owner's Discord TPS alerts for AGENT-NODE
	// servers — see SetAlerter. Both nil until wired; ReportStats checks
	// alertTarget itself (Alerter's own methods are nil-safe).
	alerter     *serverstats.Alerter
	alertTarget func(serverID string) (hostname, webhookURL string, ok bool)

	// onStartFailed/onStartRecovered: see SetStartHooks. startFailed holds
	// the ids whose latch was announced and that have not reached running
	// since.
	startMu          sync.Mutex
	onStartFailed    func(serverID string)
	onStartRecovered func(serverID string)
	startFailed      map[string]bool

	crashNotify   func(serverID, nodeID, reason string)
	crashCooldown time.Duration
	crashSeen     map[string]crashMark
	crashMu       sync.Mutex
	now           func() time.Time

	// unknownLatched holds the ids Heartbeat skipped as "unknown to the cache
	// and latched" and already logged once (final review M6); an id leaves
	// it as soon as a heartbeat sees it known or unlatched, so a later latch
	// logs again.
	unknownLatchedMu sync.Mutex
	unknownLatched   map[string]bool
}

// noteUnknownLatched logs, once per id, that Heartbeat skips id.
func (s *ControlServer) noteUnknownLatched(id, nodeID string) {
	s.unknownLatchedMu.Lock()
	defer s.unknownLatchedMu.Unlock()
	if s.unknownLatched[id] {
		return
	}
	if s.unknownLatched == nil {
		s.unknownLatched = map[string]bool{}
	}
	s.unknownLatched[id] = true
	log.Printf("heartbeat: node %s reports %s, which the cache does not know and a move or rename latches — not written until the rename settles (logged once)", nodeID, id)
}

// forgetUnknownLatched drops id from the logged-once set.
func (s *ControlServer) forgetUnknownLatched(id string) {
	s.unknownLatchedMu.Lock()
	defer s.unknownLatchedMu.Unlock()
	delete(s.unknownLatched, id)
}

// SetEventRecorder wires an optional forensic-event recorder for remote
// (agent-reported) state transitions observed via ReportState. nil (the
// default from NewControlServer) disables event recording for this path —
// mirrors the nil-safe optional-dependency convention used by nodes/sink/src
// above.
func (s *ControlServer) SetEventRecorder(events EventRecorder) {
	s.events = events
}

// SetInstallErrorRecorder wires the persistence for agent-reported modpack
// install failures — store.SetServerInstallError on the control node, the
// install counterpart of NewControlServer's startErr. nil (the default)
// → ReportInstallError returns Unimplemented.
func (s *ControlServer) SetInstallErrorRecorder(fn func(ctx context.Context, id, msg string) error) {
	s.installErr = fn
}

// SetDipDetector wires the dip-state machine that feeds a lag-diagnosis
// auto-snapshot for AGENT-NODE servers — the counterpart of
// serverstats.Collector.SetDipDetector, which only ever sees LOCAL-node
// servers: cmd/controlplane/main.go's own running() closure filters
// remote-node servers out by cfg.NodeID before the local collector ever
// scrapes them ("their RCON isn't local"). Task 10 wired that local half;
// before lag-diagnostics Task 10b this half did not exist at all, so a dip
// on any server hosted on an agent node — most of a multi-region fleet —
// never reached Observe, DipDown never fired, and OnDip was never called.
//
// d is a SEPARATE *serverstats.DipDetector instance from the one fed via
// serverstats.Collector.SetDipDetector — one detection machine per server,
// not two: because remote-node servers are excluded from the local
// collector's running() set and local servers never arrive over
// ReportStats, server-id ownership between the two paths is exclusive, so
// no server is ever live in both maps at once even though the two paths use
// different *DipDetector Go values.
//
// onDip fires SYNCHRONOUSLY from within ReportStats on every DipDown,
// mirroring Collector.SetDipDetector's documented contract exactly (see
// that method's own doc comment, and DipDetector's field doc on
// Collector): a caller doing real work (RCON census, routed RPC) MUST hand
// off to its own goroutine, or it blocks this RPC's response — and every
// other server in the batch, and the node's next ReportStats call — behind
// it. nil (the default from NewControlServer) disables dip detection for
// this path, same nil-safe optional-dependency convention as
// SetEventRecorder above.
func (s *ControlServer) SetDipDetector(d *serverstats.DipDetector, onDip func(serverID string)) {
	s.dipDetector = d
	s.onDip = onDip
}

// SetAlerter wires the owner's Discord TPS alerts for AGENT-NODE servers —
// the counterpart of serverstats.Collector.SetAlerter, which only ever sees
// LOCAL-node servers (main.go's running() closure skips the rest, "their
// RCON isn't local"). Until this existed, a dip on a server hosted on an
// agent node — most of the fleet — posted nothing, although the panel's
// Alerts pane promises a post when TPS sinks and when it recovers.
//
// a must be its OWN *serverstats.Alerter, not the local collector's: the
// collector evicts its alerter by the local running set on every tick, which
// would reset every agent-node server's streak, and forget its outstanding
// alert, every few seconds. Evict a by the agent-node running set instead —
// main.go does it next to remoteDipDetector's eviction. As with the dip
// detectors, server-id ownership between the two instances is exclusive (a
// server is on exactly one node), so no server is fed to both at once.
//
// target resolves a server's hostname and webhook from control's own
// records — an agent ships neither — and must not do I/O: it runs for every
// sample on the RPC path. ok=false (an id control does not know) observes
// nothing. Samples reach a under the same gate as the dip detector (see
// ReportStats), and the POST itself is detached (Alerter.ObserveDetached): a
// slow Discord must not hold the agent's ReportStats call.
func (s *ControlServer) SetAlerter(a *serverstats.Alerter, target func(serverID string) (hostname, webhookURL string, ok bool)) {
	s.alerter = a
	s.alertTarget = target
}

// SetStartHooks wires the owner's start-failure alerts for AGENT-NODE
// servers. main.go passes the SAME hooks the control node's own lifecycle
// controller calls (ControllerConfig.OnStartFailed / OnStartRecovered, which
// post to the server's webhook). An agent node's controller has neither — it
// is DB-less, with no webhook — so until this existed, a server on an agent
// node latched into start_failed without its owner ever hearing of it.
//
// The latch reaches control as a state, not an event: the agent's controller
// writes start_failed only to its own store, and the next Heartbeat carries
// it here (ReportState only ever carries running and hibernated today). So
// Heartbeat and ReportState run one transition check, against the state the
// cache held before their write (noteStartTransition):
//   - into start_failed from any other state → onFailed. Every time, as on
//     the control node, whose controller posts on each latch (a retry that
//     failed three times more is news).
//   - into running, for a server whose latch this process announced →
//     onRecovered, once. Not the control node's rule — its controller calls
//     OnStartRecovered when its in-memory failure counter is non-zero, which
//     no reported state can reproduce (a manual retry resets the agent's
//     counter before the attempt). This rule only ever answers a failure it
//     announced, and the announcement lives in memory: a control-plane
//     restart between the two drops the recovery post, never adds one.
//
// Both hooks run inline on the RPC path and must not block — main.go's hand
// off to their own goroutines. nil (the default) disables both.
func (s *ControlServer) SetStartHooks(onFailed, onRecovered func(serverID string)) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.onStartFailed, s.onStartRecovered = onFailed, onRecovered
	s.startFailed = map[string]bool{}
}

// noteStartTransition fires SetStartHooks' hooks for one state write: prev is
// what the cache held for id before it, next what was written.
func (s *ControlServer) noteStartTransition(id string, prev, next lifecycle.State) {
	if prev == next {
		return
	}
	var fire func(serverID string)
	s.startMu.Lock()
	switch next {
	case lifecycle.StateStartFailed:
		if s.onStartFailed != nil {
			s.startFailed[id] = true
			fire = s.onStartFailed
		}
	case lifecycle.StateRunning:
		if s.startFailed[id] {
			delete(s.startFailed, id)
			fire = s.onStartRecovered
		}
	}
	s.startMu.Unlock()
	if fire != nil {
		fire(id)
	}
}

// SetCrashNotifier wires the operator alert for unexpected transitions
// (ReportState carrying a reason). fn is best-effort and must not block:
// it runs inline on the RPC path. cooldown <= 0 disables suppression;
// now may be nil (defaults to time.Now) — injected for tests.
func (s *ControlServer) SetCrashNotifier(fn func(serverID, nodeID, reason string), cooldown time.Duration, now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	s.crashMu.Lock()
	defer s.crashMu.Unlock()
	s.crashNotify, s.crashCooldown, s.now = fn, cooldown, now
	s.crashSeen = map[string]crashMark{}
}

// notifyCrash fires the operator alert unless an identical reason for the same
// server was already alerted inside the cooldown.
func (s *ControlServer) notifyCrash(serverID, nodeID, reason string) {
	s.crashMu.Lock()
	fn, cd, seen := s.crashNotify, s.crashCooldown, s.crashSeen
	if fn == nil {
		s.crashMu.Unlock()
		return
	}
	at := s.now()
	if prev, ok := seen[serverID]; ok && prev.reason == reason && cd > 0 && at.Sub(prev.at) < cd {
		s.crashMu.Unlock()
		return
	}
	seen[serverID] = crashMark{reason: reason, at: at}
	s.crashMu.Unlock()
	fn(serverID, nodeID, reason)
}

// NewControlServer creates a ControlServer. nodes may be nil (Heartbeat becomes
// a no-op). sink and src may be nil (ReportState / WatchServers return
// Unimplemented when nil — the embedding handles that via the default).
// statsCache may be nil (ReportStats becomes a no-op).
//
// startErr, when non-nil, persists (or clears, with "") a server's last
// start-failure tail — wired to store.SetServerStartError on the control node.
// nil → ReportStartError returns Unimplemented.
//
// routes may be nil (GetRegionRoutes returns an empty response when nil).
func NewControlServer(g Gates, n NodeLiveness, sink StateSink, src ServerSource, statsCache *StatsCache, startErr func(ctx context.Context, id, msg string) error, routes RegionRouter) *ControlServer {
	return &ControlServer{gates: g, nodes: n, sink: sink, src: src, statsCache: statsCache, startErr: startErr, routes: routes}
}

// AuthorizeWake is called by a remote agent before waking a sleeping server.
// It checks, in order: server existence, frozen account, in-flight node
// move, quota, balance, email verification, (for free-plan servers only) the
// monthly free-tier awake grant, and (for metered-plan servers only) the
// monthly spend cap.
func (s *ControlServer) AuthorizeWake(ctx context.Context, r *clusterv1.AuthorizeWakeRequest) (*clusterv1.AuthorizeWakeResponse, error) {
	if err := s.requireServerOnPeerNode(ctx, r.ServerId); err != nil {
		return nil, err
	}
	acc, quota, plan, ok := s.gates.AccountAndFlags(ctx, r.ServerId)
	if !ok {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "unknown"}, nil
	}
	// Node-transfer / held-rename gate: not economic, checked FIRST after the
	// account lookup — before even the frozen-account gate — so its refusal is
	// unambiguous. The agent's reconciler asks AuthorizeWake before it
	// reprovisions a missing container and stops only on "moving"/"unknown";
	// a held id on a frozen account must still answer "moving" (ADR-0083,
	// Task 16b fix round 1, I2).
	if s.gates.Moving(r.ServerId) {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "moving"}, nil
	}
	// Frozen-account gate (admin-ops, slice 3): before quota/balance/email —
	// an operator freeze wins over every economic gate.
	if !s.gates.FrozenOK(ctx, acc) {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "frozen"}, nil
	}
	if quota {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "quota"}, nil
	}
	if !s.gates.BalanceOK(ctx, acc) {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "balance"}, nil
	}
	if !s.gates.EmailOK(ctx, acc) {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "email"}, nil
	}
	// Free-grant gate: scoped to free-plan servers only — a paid server of the
	// same account is NEVER grant-blocked (spec §5a).
	if plan == "free" && !s.gates.GrantOK(ctx, acc) {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "grant"}, nil
	}
	// Spend-cap gate: scoped to metered-plan servers only — a flat or free
	// server of the same account is NEVER spend-cap-blocked (spec 2026-07-07).
	if plan == "metered" && !s.gates.SpendCapOK(ctx, acc) {
		return &clusterv1.AuthorizeWakeResponse{Ok: false, Reason: "spend_cap"}, nil
	}
	return &clusterv1.AuthorizeWakeResponse{Ok: true}, nil
}

// Heartbeat records node liveness and reconciles container states into the
// central DB (Heartbeat-backstop, §2.2). Paths that bypass OnTransition —
// failStart, reconciler repairs — still write to the agent's in-memory store,
// so the next heartbeat will carry the corrected state here and write it through.
// Only containers reported by this specific node are reconciled; other nodes'
// servers are never touched.
func (s *ControlServer) Heartbeat(ctx context.Context, r *clusterv1.HeartbeatRequest) (*clusterv1.HeartbeatResponse, error) {
	// A node may only heartbeat as itself (ADR-0037, H-2 / M-4).
	if err := requireClaimedNode(ctx, r.NodeId); err != nil {
		return nil, err
	}
	if s.nodes != nil {
		s.nodes.MarkAlive(r.NodeId, r.Capacity, r.Containers)
	}
	// Backstop: reconcile the container states the agent reports into the
	// central DB via the sink — but ONLY where they differ from what we already
	// have. registry.Cache.SetState emits a cache event on every call, and the
	// agent applies that event through WatchServers; an unconditional write
	// therefore echoed the stale state back to the node and overwrote the
	// reconciler's local repair before it could be reported. That livelock kept
	// a crashed paying server pinned to "running" indefinitely (incident
	// 2026-07-27, teaksmp: 18 minutes down, panel showed running,
	// wake-on-join never fired). Comparing first also removes one DB SELECT and
	// one DB UPDATE per container per heartbeat. The comparison is against the
	// in-memory projection (s.src.Get), not the DB row itself — so it also
	// consults NeedsPersist: registry.Cache.SetState updates the projection
	// before it writes through, and on a store-write error leaves it updated
	// regardless. Comparing state alone would then see "no change" on every
	// later heartbeat reporting the same (correct) state and never retry the
	// write, leaving the DB row wrong (billing/panel read it) until a
	// control-plane restart repopulates the cache from the DB.
	if s.sink != nil {
		cn := PeerCN(ctx)
		for _, c := range r.Containers {
			st, err := lifecycle.ParseState(c.State)
			if err != nil {
				continue // ignore unrecognised state strings
			}
			var cur lifecycle.ServerRecord
			var known bool
			if s.src != nil {
				cur, known = s.src.Get(c.Id)
			}
			// Never reconcile a container that belongs to a different node:
			// a compromised agent must not corrupt another node's state.
			if cn != "" && known && cur.NodeID != cn {
				continue
			}
			// An id the cache does not know but a move or rename latches is a
			// rename's new id reported before the control plane committed (or
			// while the pair is held): no row to write, so a SetState would
			// only fail its store write, mark the id needs-persist and log on
			// every beat. Skip it, logged once (ADR-0083, final review M6).
			if !known && s.gates != nil && s.gates.Moving(c.Id) {
				s.noteUnknownLatched(c.Id, r.NodeId)
				continue
			}
			s.forgetUnknownLatched(c.Id)
			if known && cur.State == st && !s.src.NeedsPersist(c.Id) {
				continue // no change AND the DB already reflects it — no write, no event, no echo
			}
			s.sink.SetState(c.Id, st)
			if known {
				// The only way an agent's start_failed latch reaches control.
				s.noteStartTransition(c.Id, cur.State, st)
			}
		}
	}
	return &clusterv1.HeartbeatResponse{}, nil
}

// ReportState is called by an agent to push a server's current state (and
// optionally its container addr) into the central cache/DB.
// Returns Unimplemented when sink is nil (matches the NewControlServer doc comment).
func (s *ControlServer) ReportState(ctx context.Context, r *clusterv1.ReportStateRequest) (*clusterv1.Empty, error) {
	if s.sink == nil {
		return nil, status.Error(codes.Unimplemented, "ReportState: no state sink configured")
	}
	// The reported server must belong to the calling node (ADR-0037, H-2 / M-4):
	// blocks addr-hijack / state-corruption of another node's server.
	if err := s.requireServerOnPeerNode(ctx, r.ServerId); err != nil {
		return nil, err
	}
	if r.Addr != "" {
		if err := s.sink.SetAddr(ctx, r.ServerId, r.Addr); err != nil {
			return nil, status.Errorf(codes.Internal, "set addr: %v", err)
		}
	}
	st, err := lifecycle.ParseState(r.State)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "bad state %q", r.State)
	}
	// Forensics: capture the previously-stored state/account BEFORE the
	// write-through below, so a repeated ReportState carrying the same state
	// (the Heartbeat-backstop re-reports on every heartbeat) is recognised as
	// a no-change and does not spam the timeline. Reuses the same server
	// source requireServerOnPeerNode already reads from above.
	//
	// knownServer gates the entire event branch: a server absent from src has
	// no baseline to diff against, so prevState would stay "" forever and
	// `prevState != st.DBString()` would be true on every call — recording a
	// synthetic (AccountID "") event on EVERY identical ReportState instead of
	// zero. Unknown server → no event at all; the state write-through still
	// happens exactly as before.
	var prevState, acct string
	var knownServer bool
	if s.events != nil && s.src != nil {
		if srv, ok := s.src.GetServer(ctx, r.ServerId); ok {
			prevState, acct = srv.State, srv.AccountID
			knownServer = true
		}
	}
	// The start hooks compare against the in-memory projection, like Heartbeat
	// (the two share noteStartTransition), not the DB row read above.
	var prev lifecycle.ServerRecord
	var prevKnown bool
	if s.src != nil {
		prev, prevKnown = s.src.Get(r.ServerId)
	}
	s.sink.SetState(r.ServerId, st)
	if prevKnown {
		s.noteStartTransition(r.ServerId, prev.State, st)
	}
	if s.events != nil && knownServer && (st == lifecycle.StateRunning || st == lifecycle.StateHibernated) && prevState != st.DBString() {
		kind := "state." + st.DBString()
		go func(srvID, acct, kind string) {
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := s.events.RecordServerEvent(cctx, store.ServerEvent{ServerID: srvID, AccountID: acct, Kind: kind}); err != nil {
				log.Printf("forensic event %s %s: %v", kind, srvID, err)
			}
		}(r.ServerId, acct, kind)
	}
	if r.Reason != "" {
		s.notifyCrash(r.ServerId, r.NodeId, r.Reason)
	}
	return &clusterv1.Empty{}, nil
}

// ReportStartError persists (or clears, with message="") a server's last
// start-failure tail as reported by its agent. The panel derives the friendly
// summary/suggestion/code from the raw tail on the control side (diag.Diagnose
// in internal/api), so agents ship only the raw log tail.
func (s *ControlServer) ReportStartError(ctx context.Context, r *clusterv1.ReportStartErrorRequest) (*clusterv1.Empty, error) {
	if s.startErr == nil {
		return nil, status.Error(codes.Unimplemented, "ReportStartError: no recorder configured")
	}
	// The reported server must belong to the calling node (ADR-0037): a foreign
	// agent must not be able to plant or wipe another node's failure record.
	if err := s.requireServerOnPeerNode(ctx, r.ServerId); err != nil {
		return nil, err
	}
	if err := s.startErr(ctx, r.ServerId, r.Message); err != nil {
		return nil, status.Errorf(codes.Internal, "record start error: %v", err)
	}
	return &clusterv1.Empty{}, nil
}

// ReportInstallError persists (or clears, with message="") a server's last
// modpack-install failure as reported by its agent. The agent has no DB, so
// before this RPC the failure text went nowhere but the agent's log and the
// panel showed install_failed with no reason. The panel derives the friendly
// summary from the raw text on the control side (diag.Diagnose in
// internal/api), same as ReportStartError.
func (s *ControlServer) ReportInstallError(ctx context.Context, r *clusterv1.ReportInstallErrorRequest) (*clusterv1.Empty, error) {
	if s.installErr == nil {
		return nil, status.Error(codes.Unimplemented, "ReportInstallError: no recorder configured")
	}
	// Same ownership rule as ReportStartError (ADR-0037): a foreign agent must
	// not plant or wipe another node's failure record.
	if err := s.requireServerOnPeerNode(ctx, r.ServerId); err != nil {
		return nil, err
	}
	if err := s.installErr(ctx, r.ServerId, r.Message); err != nil {
		return nil, status.Errorf(codes.Internal, "record install error: %v", err)
	}
	return &clusterv1.Empty{}, nil
}

// WatchServers streams the calling node's initial server-slice as PUT events,
// then streams live deltas (PUT/REMOVE/STATE/ADDR) from the cache pub/sub.
// Returns Unimplemented when src is nil (matches the NewControlServer doc comment).
func (s *ControlServer) WatchServers(req *clusterv1.WatchServersRequest, stream clusterv1.ControlService_WatchServersServer) error {
	if s.src == nil {
		return status.Error(codes.Unimplemented, "WatchServers: no server source configured")
	}
	// A node may only watch its own server slice (ADR-0037, H-2): specs embed
	// SFTP password hashes, so cross-node watch is an information-disclosure path.
	if err := requireClaimedNode(stream.Context(), req.NodeId); err != nil {
		return err
	}
	ch, cancel := s.src.Subscribe(req.NodeId)
	defer cancel()

	// Initial snapshot: one PUT per server assigned to this node, each with
	// this cache's state. The node applies that state only to an entry the
	// PUT creates — after an agent restart, every one — and keeps its own for
	// an id it already holds (cmd/controlplane applyWatchEvent). This side
	// can lag the node: a ReportState lost while the stream was down (every
	// control deploy restarts this process), STARTING and the install states
	// arriving only with a heartbeat. Applied over a held id, the snapshot
	// rolled the node back, and its reconciler stopped a server a player had
	// just woken or reported an idle stop as a crash (DELTA review
	// 2026-09-23, snapshot-state-rollback). The node's next heartbeat brings
	// its state here instead. Every control-side state write for an agent-node
	// server is that node's own report (Heartbeat, ReportState): nothing that
	// only this side decides needs the snapshot to reach the node.
	for _, rec := range s.src.ListForNode(req.NodeId) {
		full, ok := s.src.GetServer(stream.Context(), rec.ID)
		if !ok {
			continue
		}
		if err := stream.Send(&clusterv1.ServerSliceEvent{
			Kind:  clusterv1.ServerSliceEvent_PUT,
			Spec:  specForWatch(stream.Context(), s.src, full),
			State: rec.State.DBString(),
		}); err != nil {
			return err
		}
	}

	// Live deltas until the client disconnects or the subscription closes.
	for {
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			out := toSliceEvent(s.src, stream.Context(), ev)
			if out == nil {
				continue
			}
			if err := stream.Send(out); err != nil {
				return err
			}
		}
	}
}

// ReportStats receives a batch of TPS samples from a remote agent, stores
// them in the push-cache so the control plane can serve composite metrics,
// and feeds each sample to whichever streak machines are wired — the dip
// detector (SetDipDetector) and the owner's TPS alerts (SetAlerter) — under
// the exact same gate serverstats.Collector's scrapeAndStore uses for both
// on the local path (sample.TickLive &&
// sample.HasTPSReading()): TickLive alone is not "a TPS exists" (the `tick`
// flavor sets it before a rate is ever measured), and HasTPSReading further
// excludes the honest zero an agent on an older build sends for
// TPSSourceUnspecified. Without this gate an honestly-absent reading would
// read as "TPS dropped to 0.0" and count toward a dip streak that was never
// really observed.
//
// The gate has one more half the local path gets for free: a sample must be a
// NEW measurement. The local collector observes each scrape once, but an
// agent re-pushes its latest sample until it goes stale, so a failed scrape
// ships the previous one again; counted again, one low reading and two failed
// scrapes would read as three consecutive lows. A repeat is still stored, as
// every push always was — only the streak machines skip it (putFresh).
//
// A sample for a server that lives on another node than the verified caller
// is dropped before anything reads it (review finding api-11): the push-cache
// is what the panel's live tiles, the public /s/<slug> page and the badge
// read for every agent-node server, so a misconfigured or compromised agent
// could otherwise rewrite another node's TPS and player count. Unlike
// ReportState's whole-request refusal this is per sample, because one batch
// carries every server on the node — Heartbeat's per-container skip is the
// precedent, and like it this is silent and binds only what the cache knows
// (an unknown id, or no verified CN off the mTLS path, passes as before).
//
// It is a nil-safe no-op when no statsCache is configured; dip detection and
// the TPS alerts are independently nil-safe (skipped whenever SetDipDetector
// or SetAlerter was never called).
func (s *ControlServer) ReportStats(ctx context.Context, r *clusterv1.ReportStatsRequest) (*clusterv1.Empty, error) {
	if s.statsCache == nil {
		return &clusterv1.Empty{}, nil
	}
	cn := PeerCN(ctx)
	for _, sample := range r.Samples {
		if s.onOtherNode(cn, sample.ServerId) {
			continue
		}
		converted := sampleFromWire(sample)
		fresh := s.statsCache.putFresh(sample.ServerId, converted)
		if !fresh || !converted.TickLive || !converted.HasTPSReading() {
			continue
		}
		if s.dipDetector != nil {
			if s.dipDetector.Observe(sample.ServerId, converted) == serverstats.DipDown && s.onDip != nil {
				s.onDip(sample.ServerId) // synchronous — see SetDipDetector's doc comment
			}
		}
		if s.alertTarget != nil {
			if hostname, webhook, ok := s.alertTarget(sample.ServerId); ok {
				s.alerter.ObserveDetached(sample.ServerId, hostname, webhook, converted)
			}
		}
	}
	return &clusterv1.Empty{}, nil
}

// sampleFromWire converts one wire StatsSample into the collector's own
// Sample shape. Shared by ReportStats' push-cache write and its dip-detector
// feed above so the two consumers can never drift on what a field means —
// this hop already had exactly that kind of drift once, when
// tick_count/tick_count_live/players_live were missing from the original
// inline conversion (see the honest-tick-metrics Task 7 review note kept
// below, now attached to the one place that field mapping happens instead
// of a struct literal duplicated at every call site).
func sampleFromWire(sample *clusterv1.StatsSample) serverstats.Sample {
	return serverstats.Sample{
		TPS:        sample.Tps,
		MSPT:       sample.Mspt,
		Players:    int(sample.Players),
		At:         time.Unix(sample.AtUnix, 0),
		TickLive:   sample.TickLive,
		TPSSource:  fromWireTPSSource(sample.TpsSource),
		TargetTPS:  sample.TargetTps,
		MSPTp95:    sample.MsptP95,
		TickStatus: sample.TickStatus,
		CPUPercent: sample.CpuPercent,
		// The wire carries no throttle counters yet, and Sample zero-values to
		// 0 = "measured, clean". Say unknown explicitly, or every remote-node
		// sample claims a throttle-free container nobody measured.
		ThrottlePct: -1,
		MemUsedMB:   sample.MemUsedMb,
		MemLimitMB:  sample.MemLimitMb,
		HeapUsedMB:  sample.HeapUsedMb,
		HeapMaxMB:   sample.HeapMaxMb,
		// tick_count/tick_count_live/players_live (honest-tick-metrics Task 7
		// review): without these, every remote-node sample arrived with
		// TickCountLive/PlayersLive stuck at their Go zero value (false)
		// forever, so HeadlineTPS/aggregateMinute could never produce a
		// counter-based reading — and the delta==0 honesty gate could never
		// tell a real stall from pause-when-empty — for any server off the
		// control node.
		TickCount:     sample.TickCount,
		TickCountLive: sample.TickCountLive,
		PlayersLive:   sample.PlayersLive,
	}
}

// fromWireTPSSource maps the wire enum onto the collector's own TPSSource by
// an explicit switch, not a numeric cast: an agent on a newer build (or a
// future wire value this build doesn't know about yet) must fall back to
// Unspecified rather than have an unrecognized ordinal silently reinterpreted
// as whatever TPSSource happens to share that number today.
func fromWireTPSSource(s clusterv1.TPSSource) serverstats.TPSSource {
	switch s {
	case clusterv1.TPSSource_TPS_SOURCE_CORE:
		return serverstats.TPSSourceCore
	case clusterv1.TPSSource_TPS_SOURCE_MEASURED:
		return serverstats.TPSSourceMeasured
	default:
		return serverstats.TPSSourceUnspecified
	}
}

// GetRegionRoutes returns the hostname→node-addr map for a region. The
// front-proxy fetches this periodically and resolves players locally.
func (s *ControlServer) GetRegionRoutes(ctx context.Context, req *clusterv1.RegionRoutesRequest) (*clusterv1.RegionRoutesResponse, error) {
	if s.routes == nil {
		return &clusterv1.RegionRoutesResponse{}, nil
	}
	rs, err := s.routes.RegionRoutes(ctx, req.Region, int(req.NodeEdgePort))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "region routes: %v", err)
	}
	out := &clusterv1.RegionRoutesResponse{Routes: make([]*clusterv1.RegionRoute, 0, len(rs))}
	for _, r := range rs {
		out.Routes = append(out.Routes, &clusterv1.RegionRoute{Hostname: r.Hostname, NodeAddr: r.NodeAddr})
	}
	return out, nil
}

// requireServerOnPeerNode rejects a call when the verified peer CN does not own
// (by node assignment) the targeted server (ADR-0037, H-2 / M-4). No-op when no
// verified CN is present (unit tests), when no server source is wired, or when
// the server is unknown — it binds only what it can authoritatively resolve.
func (s *ControlServer) requireServerOnPeerNode(ctx context.Context, serverID string) error {
	cn := PeerCN(ctx)
	if cn == "" || s.src == nil {
		return nil
	}
	if srv, ok := s.src.GetServer(ctx, serverID); ok && srv.NodeID != cn {
		return status.Errorf(codes.PermissionDenied, "cluster: caller %q may not act on server %q (node %q)", cn, serverID, srv.NodeID)
	}
	return nil
}

// onOtherNode reports whether serverID is assigned to a node other than the
// verified caller cn — requireServerOnPeerNode's per-item twin, read from the
// in-memory projection (as Heartbeat's own per-container check does) rather
// than a DB round-trip per sample. false when there is no verified CN, no
// source, or the cache does not know the id.
func (s *ControlServer) onOtherNode(cn, serverID string) bool {
	if cn == "" || s.src == nil {
		return false
	}
	rec, ok := s.src.Get(serverID)
	return ok && rec.NodeID != cn
}

// toSliceEvent converts a registry.CacheEvent to a *clusterv1.ServerSliceEvent.
// For PUT, a full spec is fetched from src. Returns nil for unrecognised kinds.
func toSliceEvent(src ServerSource, ctx context.Context, ev registry.CacheEvent) *clusterv1.ServerSliceEvent {
	switch ev.Kind {
	case "put":
		full, ok := src.GetServer(ctx, ev.ID)
		if !ok {
			return nil
		}
		out := &clusterv1.ServerSliceEvent{
			Kind:  clusterv1.ServerSliceEvent_PUT,
			Spec:  specForWatch(ctx, src, full),
			State: ev.Backend.State.DBString(),
		}
		// A spec push for a server the node already holds (every setter's
		// put, registry.CacheEvent.SpecOnly) goes without a state: the node's
		// own state runs ahead of the control plane's — STARTING, a failed
		// start and the install states arrive here only with its next
		// heartbeat, and a RUNNING/HIBERNATED ReportState can be in flight or
		// lost. A state riding along used to roll it back; an agent now
		// applies a PUT's state only to an entry the PUT creates, so leaving
		// it off here also keeps an older agent safe. Only a PUT that may hand
		// the node an id it does not hold yet (a new server, a node flip, a
		// rename) keeps its state, like the connect snapshot above.
		if ev.SpecOnly {
			out.State = ""
		}
		return out
	case "state":
		return &clusterv1.ServerSliceEvent{
			Kind:     clusterv1.ServerSliceEvent_STATE,
			ServerId: ev.ID,
			State:    ev.Backend.State.DBString(),
		}
	case "addr":
		return &clusterv1.ServerSliceEvent{
			Kind:     clusterv1.ServerSliceEvent_ADDR,
			ServerId: ev.ID,
			Addr:     ev.Backend.Addr,
		}
	case "remove":
		return &clusterv1.ServerSliceEvent{
			Kind:     clusterv1.ServerSliceEvent_REMOVE,
			ServerId: ev.ID,
		}
	default:
		return nil
	}
}
