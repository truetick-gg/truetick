package registry

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/protocol"
	"mchost/internal/store"
)

// defaultMaxPlayers is Minecraft's server.properties default, used for the
// sleeping-ping status when a server has no explicit max-players set.
const defaultMaxPlayers = 20

// maxPlayersFromProps reads the configured max-players (the same key itzg maps
// to MAX_PLAYERS), falling back to the Minecraft default when absent or invalid.
func maxPlayersFromProps(props map[string]string) int {
	if v, ok := props["max-players"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultMaxPlayers
}

// hostKey normalizes a hostname into the key used by byHost. DNS is
// case-insensitive, and the Minecraft client puts into the handshake exactly
// the string the player typed — so "Cedarffa.truetick.gg" and
// "cedarffa.truetick.gg" are one address and must be one key. Applied at every
// byHost write, delete and read; normalising only one side silently keeps half
// the bug. Measured on eu-2, 2026-09-08: Cedar-ffa.truetick.gg was refused
// 16 663 times in 24h while the lower-case cedar-ffa.truetick.gg was refused
// 0 times; after this shipped in v2026.09.08 that bucket measured 0 over the
// following hour. (An earlier draft of this comment also credited a na-1
// bucket of the same size to case; it was not - no server of that name
// exists in any case, players are dropping a hyphen. Retracted 2026-09-08.)
//
// It is protocol.RoutingHost, the one routing key the edge and the
// front-proxy use too, so one trailing dot is trimmed as well: a join
// through an SRV record sends "name.truetick.gg." (wake-02). Nothing stored
// here ends in a dot — hostnames are "<id>.<domain>", custom domains pass
// domainverify.Normalize — and a stored name would get the same key anyway.
func hostKey(h string) string { return protocol.RoutingHost(h) }

// Backend is the cached view used by the proxy hot path.
type Backend struct {
	ID                 string
	NodeID             string // data-plane node assignment (ADR-0027)
	Hostname           string
	Aliases            []string // additional hostnames that resolve to this backend (registered in byHost)
	Container          string
	Addr               string
	State              lifecycle.State
	RamMB              int
	Baked              bool
	Modded             bool
	Plan               string // billing plan: "metered" | "flat"
	AlertWebhookURL    string // Discord webhook for TPS alerts; "" = alerts off
	MOTD               string // in-game description; '' = default sleep line only
	AccountID          string // owner account; carried for the bake balance gate (ADR-0020)
	QuotaExceeded      bool   // disk quota tripped; gates start/bake until freed (ADR-0020)
	IdleTimeoutMinutes int    // per-server idle timeout; 0 = global default (seed loop)
	WakeOnJoin         bool   // join-triggered wake allowed; false = manual start only (edge join gate)
	MaxPlayers         int    // configured max-players, for the sleeping-ping status (default 20)
	ProxyProtoCapable  bool   // backend TYPE can read a PROXY v2 header (Paper/Purpur); the proxy still gates on ProxyProtocolOut (ADR-0023)
	DiskQuotaMB        int64  // admin disk-quota override (MB); 0 = per-tier/global default
	DiskUsageMB        *int64 // last measured /data size (MB); nil = never measured
	PublicJoinDisabled bool   // network-member private backend (ADR-0050); gates hostname resolve, not ResolveByID
}

// ServerStore is the subset of *store.Store the cache depends on.
type ServerStore interface {
	ListServers(ctx context.Context) ([]store.Server, error)
	GetServer(ctx context.Context, id string) (store.Server, error)
	ListServersByAccount(ctx context.Context, accountID string) ([]store.Server, error)
	CreateServer(ctx context.Context, s store.Server) (store.Server, error)
	DeleteServer(ctx context.Context, id string) (int64, error)
	SetServerState(ctx context.Context, id, state string) (store.Server, error)
	SetServerAddr(ctx context.Context, id, addr string) (store.Server, error)
	SetServerPlan(ctx context.Context, id, plan string) (store.Server, error)
	SetServerRam(ctx context.Context, id string, ramMb int) (store.Server, error)
	ResizeServerWithCharge(ctx context.Context, eventID, note, accountID, serverID string, micros, listMicros int64, ramMb int) (store.Server, error)
	SetServerAlertWebhook(ctx context.Context, id, url string) (store.Server, error)
	SetServerMotd(ctx context.Context, id, motd string) (store.Server, error)
	UpdateServerHostname(ctx context.Context, id, hostname string, aliases []string) (store.Server, error)
	// RenameServer commits a rename (id, hostname, container, name namespace,
	// history, billing keys) in ONE store-side transaction — the commit point
	// of a rename (ADR-0083). See Cache.RenameServer for the re-key that
	// follows on the cache side.
	RenameServer(ctx context.Context, p store.RenameParams) (store.Server, error)
	// ReleaseNameHold frees an expired hold and drops its aliases in ONE
	// transaction (ADR-0083, final review C1); see Cache.ReleaseNameHold.
	ReleaseNameHold(ctx context.Context, name, serverID string) (released bool, srv store.Server, err error)
	SetPublicStatus(ctx context.Context, id string, enabled, showAddress bool, slug string) (store.Server, error)
	SetWakeOnJoin(ctx context.Context, id string, enabled bool) (store.Server, error)
	SetBedrockCrossplay(ctx context.Context, id string, enabled bool) (store.Server, error)
	// SetServerNode reassigns a server's node_id (drain / rehome). Raw callers
	// must not use this directly — go through Cache.SetServerNode below, which
	// is the write-through wrapper that keeps routing (Router.clientFor) and
	// per-node spec fan-out (WatchServers) in sync with the DB.
	SetServerNode(ctx context.Context, id, nodeID string) error
	// RequestBuildUpdate opens the jar-update window (owner-start, Task 4).
	RequestBuildUpdate(ctx context.Context, id string) (store.Server, error)
	// ClearBuildUpdate undoes a marker RequestBuildUpdate opened when the
	// router call it was opened for turned out to refuse the start (Task 4
	// review finding).
	ClearBuildUpdate(ctx context.Context, id string) (store.Server, error)
	GetServerByPublicSlug(ctx context.Context, slug string) (store.Server, error)
	SetServerProperties(ctx context.Context, id string, props map[string]string, idleTimeoutMinutes int) (store.Server, error)
	// PatchServerProperties writes only the keys it names (set written, clear
	// removed, the rest as the row has them); nil idle keeps the stored
	// timeout. See store.Store.PatchServerProperties.
	PatchServerProperties(ctx context.Context, id string, set map[string]string, clear []string, idleTimeoutMinutes *int) (store.Server, error)
	SetServerTypeVersion(ctx context.Context, id, typ, version string) (store.Server, error)
	SetQuotaExceeded(ctx context.Context, id string, exceeded bool) error
	SetServerDiskQuota(ctx context.Context, id string, mb int64) (store.Server, error)
	SetServerDiskUsage(ctx context.Context, id string, mb int64) error
	SetServerSftp(ctx context.Context, id string, enabled bool, passwordHash string) (store.Server, error)
	// Extra ports (extra-ports feature).
	AddServerPort(ctx context.Context, p store.ServerPort) error
	DeleteServerPort(ctx context.Context, id string, slot int) (int64, error)
	CountServerPorts(ctx context.Context, id string) (int64, error)
	ListServerPorts(ctx context.Context, id string) ([]store.ServerPort, error)
	// Public-status enrichment (SEO Phase 1b, Task 3).
	PeakPlayersSince(ctx context.Context, id string, since time.Time) (int32, error)
	ListServerEventsSince(ctx context.Context, id string, since time.Time) ([]store.ServerEvent, error)
	LastEventBefore(ctx context.Context, id string, before time.Time) (store.ServerEvent, bool, error)
	// Server-networks (ADR-0050; task-6 fix wave I1): SetServerNetwork
	// attaches/detaches one server, DetachAllFromNetwork bulk-detaches every
	// server on a network (returning the affected ids so the Cache's
	// write-through wrapper knows exactly which specs to repush), and
	// DeleteNetworkCascade does both — delete the network row plus detach its
	// members — atomically in one store-side transaction.
	SetServerNetwork(ctx context.Context, id, networkID string, publicJoinDisabled bool) error
	DetachAllFromNetwork(ctx context.Context, networkID string) ([]string, error)
	DeleteNetworkCascade(ctx context.Context, id, accountID string) (int64, []string, error)
	// AttachServerToNetwork attaches id to networkID, allocating it the
	// lowest free node-local Velocity edge port in [portFrom,portTo] (task-3,
	// ADR-0050 phase 1b port-routing; migration 0064's
	// servers_network_port_per_node_idx is the DB-level allocation boundary,
	// scoped per node — task-11). Returns store.ErrNetworkPortsExhausted
	// if the range is fully allocated.
	AttachServerToNetwork(ctx context.Context, id, networkID string, private bool, portFrom, portTo int) (int, error)
	// NetworkProxyForNode resolves which proxy of networkID serves nodeID
	// (multi-region networks, Task 5) — see Cache.NetworkProxyForNode.
	NetworkProxyForNode(ctx context.Context, networkID, nodeID string) (string, error)
	// BackendsOnNode lists the non-proxy members of networkID living on
	// nodeID (network-config-ownership Task 3) — see Cache.BackendsOnNode.
	BackendsOnNode(ctx context.Context, networkID, nodeID string) ([]string, error)
	// NetworkAuthMode resolves networkID's current auth_mode
	// (network-config-ownership Task 6 addendum §3.1) — see
	// Cache.NetworkAuthMode, whose only caller is clustersvc's specForWatch
	// (via the ServerSource interface Cache also implements). The WRITE side
	// (SetNetworkAuthMode) and the whole-network member listing
	// (ListNetworkServers) live on internal/api's NetworksStore instead,
	// wired directly to *store.Store in production (mirrors
	// ListNetworkProxies/NetworkExistsForProxy above) — they have no Cache
	// write-through counterpart to keep in sync here.
	NetworkAuthMode(ctx context.Context, networkID string) (string, error)
	// ListNetworkProxies lists every VELOCITY member of networkID, on every
	// node — see Cache.repushNetworkProxies, which is the only caller here
	// (internal/api's NetworksStore has its own binding for the panel's
	// per-node proxy listing). A network's composition lives ONLY in its
	// proxies' specs, so every mutation that moves config_changed_at has to
	// repush them; that is what this read is for.
	ListNetworkProxies(ctx context.Context, networkID string) ([]string, error)
	// SetExternalBackend enables (allocating the lowest free port in
	// [portFrom,portTo]) or disables (clearing it) the public external-backend
	// port (external-backend-port work, phase 2). Returns store.ErrExternalPortsExhausted
	// if the range is fully allocated on enable.
	SetExternalBackend(ctx context.Context, id string, enable bool, portFrom, portTo int) (int, error)
	// Custom domains (spec 2026-09-08-custom-domains-design.md). AddServerDomain
	// returns store.ErrDomainTaken when the domain is already claimed (PRIMARY
	// KEY violation) by any server fleet-wide. ListServerDomains/
	// CountServerDomains/ListAllServerDomains are plain reads — see
	// Cache.ListServerDomains for why they need no write-through wrapper.
	AddServerDomain(ctx context.Context, d store.ServerDomain) (store.ServerDomain, error)
	RemoveServerDomain(ctx context.Context, serverID, domain string) error
	// SetServerDomainState scopes the write to (domain, serverID) together
	// (task 6 review, finding 2): domain alone is the PRIMARY KEY, but the
	// caller may be acting on a snapshot taken earlier in a longer pass — if
	// the domain was released and re-claimed by a DIFFERENT server in
	// between, the write must fail closed rather than land the old owner's
	// verdict on the new owner's row.
	SetServerDomainState(ctx context.Context, domain, serverID, state, lastError string) error
	ListServerDomains(ctx context.Context, serverID string) ([]store.ServerDomain, error)
	CountServerDomains(ctx context.Context, serverID string) (int64, error)
	// ListAllServerDomains lists every claimed domain fleet-wide (Task 6's
	// re-verification sweep, internal/api/domainscheck.go): the sweep has no
	// per-server id to scope ListServerDomains to, it has to see the whole
	// table every pass.
	ListAllServerDomains(ctx context.Context) ([]store.ServerDomain, error)
}

// subscriber holds a per-caller event channel and its node filter.
type subscriber struct {
	nodeID string
	ch     chan CacheEvent
}

// CacheEvent is emitted to subscribers on every mutation that changes a
// server's location or state. Kind ∈ "put" | "remove" | "state" | "addr".
type CacheEvent struct {
	Kind    string // "put" | "remove" | "state" | "addr"
	ID      string
	Backend Backend
	// SpecOnly marks a "put" for a server the node already holds: WatchServers
	// sends it without a state (clustersvc toSliceEvent), so the node takes
	// the spec and keeps the runtime state it has. That state is ahead of
	// Backend.State by design: an agent reports only RUNNING and HIBERNATED
	// as they happen, and its STARTING, a failed start and every install
	// state reach this cache with the next heartbeat (up to 10 s). A state
	// riding along on a spec push put the lagging copy back on the agent
	// (final review 2026-09-23, B07-state-echo): a booting server fell out of
	// the node's admission count, a finished install was read as orphaned and
	// its container removed, a live server was stopped by the reconciler.
	//
	// Every put is SpecOnly except the four that can hand the node an id it
	// does not hold yet: CreateServer, the node flip (SetServerNode and
	// emitNodeFlip, through put) and a rename (reindexRenamed). The connect
	// snapshot is not an event; WatchServers sends it with state itself.
	//
	// A state that does ride on a PUT (those four, and every PUT of the
	// connect snapshot) is only a starting state: the agent applies it to an
	// entry that PUT creates and keeps its own for an id it already holds
	// (cmd/controlplane applyWatchEvent, AgentStore.Put's created). The
	// snapshot is sent on every re-dial — each control deploy, each stream
	// blip — so applying it over a held id rolled the node back just the same
	// (DELTA review 2026-09-23, snapshot-state-rollback). The node's next
	// heartbeat brings its state here instead.
	SpecOnly bool
}

// Cache is a write-through, in-memory projection of the store.
type Cache struct {
	st      ServerStore
	mu      sync.RWMutex
	byID    map[string]*Backend
	byHost  map[string]*Backend
	subs    map[int]*subscriber
	nextSub int

	// needsPersistMu guards needsPersist: the set of ids whose most recent
	// SetState store write failed, so the DB row has NOT caught up with the
	// in-memory projection SetState already applied. A separate lock (rather
	// than folding this into Backend/mu) because it is written from SetState's
	// error path — outside the mu critical section that updates the Backend —
	// and read by callers (Heartbeat's write-on-change comparison) that must
	// not take mu just to ask "is this id's DB row stale". See NeedsPersist.
	needsPersistMu sync.Mutex
	needsPersist   map[string]bool

	// idLocks order each server's write-throughs; see lockID.
	idLocks [idLockStripes]sync.Mutex
}

// idLockStripes is how many locks the server ids share (lockID).
const idLockStripes = 64

// lockID locks the stripe id hashes to and returns its unlock, for a
// write-through method to open with `defer c.lockID(id)()`.
//
// Those methods write one row and then update the cached Backend from that
// write — its returned row, its argument, or a re-read of the row. Unordered,
// two of them on one server can commit A then B but update the cache B then
// A, and the cache keeps A while the row says B until something else touches
// the server (2026-09-23 review of B08, M1). The reconciler re-seeds the
// control node's idle monitor from this cache, so a metered server would sleep
// on the wrong timer; the edge reads wake-on-join from it and admission counts
// its RAM. The API took the lifecycle lock around some of these writes; since
// SetServerProperties stopped waiting on that lock (it is held through a whole
// boot), this is what keeps commit order and cache order the same.
//
// Held only around one store statement (or one short store transaction) and
// the in-memory update after it — never across a start, so it cannot become
// the lock a Settings save waits a boot out on. Nothing under it blocks for
// long: emit drops an event rather than wait for a full subscriber.
//
// A method holding a stripe must not call another method that takes one:
// ids share the stripes, and a sync.Mutex is not reentrant. That is why the
// methods that fan out to other servers (repushNetworkProxies' callers) or
// touch two ids (rename, the node flip) do not take it.
func (c *Cache) lockID(id string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	mu := &c.idLocks[h.Sum32()%idLockStripes]
	mu.Lock()
	return mu.Unlock
}

// NeedsPersist reports whether id's in-memory state has not yet been
// successfully written to the store. Exposed so a ServerSource consumer
// (Heartbeat's write-on-change comparison) can force a retry write even when
// the reported state already matches the in-memory projection — otherwise a
// transient store error leaves the cache "caught up" forever: the next
// report of the SAME state looks like no change and is skipped, so the DB
// row (which billing and the panel read) never catches up until a
// control-plane restart repopulates the cache from the DB.
func (c *Cache) NeedsPersist(id string) bool {
	c.needsPersistMu.Lock()
	defer c.needsPersistMu.Unlock()
	return c.needsPersist[id]
}

// markNeedsPersist records or clears id's needs-persist flag.
func (c *Cache) markNeedsPersist(id string, needs bool) {
	c.needsPersistMu.Lock()
	defer c.needsPersistMu.Unlock()
	if needs {
		if c.needsPersist == nil {
			c.needsPersist = map[string]bool{}
		}
		c.needsPersist[id] = true
		return
	}
	delete(c.needsPersist, id)
}

// New loads all servers from the store into memory.
func New(ctx context.Context, st ServerStore) (*Cache, error) {
	rows, err := st.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	c := &Cache{st: st, byID: map[string]*Backend{}, byHost: map[string]*Backend{}}
	for _, r := range rows {
		// No subscribers exist yet; use putLocked directly (no lock needed before
		// the Cache is returned to callers, but putLocked is harmless here).
		c.putLocked(fromStore(r))
	}
	return c, nil
}

func fromStore(r store.Server) Backend {
	s, _ := lifecycle.ParseState(r.State) // unknown -> StateHibernated(0); acceptable for cache view
	return Backend{ID: r.ID, NodeID: r.NodeID, Hostname: r.Hostname, Aliases: store.AliasesWithDomains(r), Container: r.Container, Addr: r.Addr, State: s, RamMB: r.RamMB, Baked: r.BakedAt != nil, Modded: moddedServer(r), Plan: r.Plan, AlertWebhookURL: r.AlertWebhookURL, MOTD: r.Motd, AccountID: r.AccountID, QuotaExceeded: r.QuotaExceeded, IdleTimeoutMinutes: r.IdleTimeoutMinutes, MaxPlayers: maxPlayersFromProps(r.Properties), ProxyProtoCapable: paperFamilyType(r), DiskQuotaMB: r.DiskQuotaMB, DiskUsageMB: r.DiskUsageMB, WakeOnJoin: r.WakeOnJoin, PublicJoinDisabled: r.PublicJoinDisabled}
}

// moddedServer derives the Modded flag from a store row: modpack-managed or
// running a mod-loader core. Cross-reference: internal/api has the same
// type-string check (api.moddedServerType) for request validation — keep the
// loader list in sync.
func moddedServer(r store.Server) bool {
	return r.ModpackPlatform != "" || r.Type == "FORGE" || r.Type == "NEOFORGE" || r.Type == "FABRIC"
}

// paperFamilyType reports whether a store row runs a Paper-family core (Paper,
// Purpur, or empty = Paper default) and is not modpack-managed — the only
// backends that can read an outbound PROXY protocol v2 header (ADR-0023).
// Cross-reference: provision.paperFamilyProxyProto adds the config-flag gate;
// keep the type list in sync.
func paperFamilyType(r store.Server) bool {
	if r.ModpackPlatform != "" {
		return false
	}
	switch strings.ToUpper(r.Type) {
	case "PAPER", "PURPUR", "":
		return true
	default:
		return false
	}
}

// putLocked inserts b into the index maps, including any alias hostnames
// (region-less hostnames: the primary and any retained alias both resolve to
// the same backend). Caller must hold c.mu (write).
func (c *Cache) putLocked(b Backend) {
	bb := b
	c.byID[b.ID] = &bb
	c.byHost[hostKey(b.Hostname)] = &bb
	for _, a := range b.Aliases {
		if a != "" && a != b.Hostname {
			c.byHost[hostKey(a)] = &bb
		}
	}
}

// put inserts b, acquires the write lock itself, then emits a "put" event
// that carries b's state to the node. Only for a node that may not hold b yet
// — the node flip (SetServerNode, emitNodeFlip) and tests; a server the node
// already holds goes through putSpec (see CacheEvent.SpecOnly). The node
// applies that state only if the PUT creates its entry for b.
func (c *Cache) put(b Backend) {
	c.mu.Lock()
	c.putLocked(b)
	c.mu.Unlock()
	c.emit(CacheEvent{Kind: "put", ID: b.ID, Backend: b}, b.NodeID)
}

// putSpec is put for a server its node already holds: the event is SpecOnly,
// so the node takes the fresh spec and keeps its own runtime state.
func (c *Cache) putSpec(b Backend) {
	c.mu.Lock()
	c.putLocked(b)
	c.mu.Unlock()
	c.emit(CacheEvent{Kind: "put", ID: b.ID, Backend: b, SpecOnly: true}, b.NodeID)
}

// Resolve looks up a backend by hostname. Used in the proxy hot path.
func (c *Cache) Resolve(hostname string) (Backend, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	b, ok := c.byHost[hostKey(hostname)]
	if !ok {
		return Backend{}, false
	}
	if b.PublicJoinDisabled {
		// private backend: answer exactly like a missing server (spec §5)
		return Backend{}, false
	}
	return *b, true
}

// ResolveByID looks up a backend by server id. Used by the proxy to decide
// whether a backend can accept an outbound PROXY v2 header (ADR-0023).
func (c *Cache) ResolveByID(id string) (Backend, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	b, ok := c.byID[id]
	if !ok {
		return Backend{}, false
	}
	return *b, true
}

// Get satisfies lifecycle.ServerStore — returns a ServerRecord for the controller.
func (c *Cache) Get(id string) (lifecycle.ServerRecord, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	b, ok := c.byID[id]
	if !ok {
		return lifecycle.ServerRecord{}, false
	}
	return lifecycle.ServerRecord{ID: b.ID, NodeID: b.NodeID, Container: b.Container, Addr: b.Addr, State: b.State, RamMB: b.RamMB, Baked: b.Baked, Modded: b.Modded, Plan: b.Plan, AlertWebhookURL: b.AlertWebhookURL, AccountID: b.AccountID, QuotaExceeded: b.QuotaExceeded, IdleTimeoutMinutes: b.IdleTimeoutMinutes, DiskQuotaMB: b.DiskQuotaMB, DiskUsageMB: b.DiskUsageMB}, true
}

// SetState updates the in-memory projection first so capacity accounting
// (RunningAllocation/RunningCPUs read the cache) reflects the reservation
// immediately, then writes through to the store. On a store-write error the
// cache is intentionally left updated — the container's real state is changing
// regardless, and reverting here would under-count active servers and let a
// concurrent admit over-commit the node (breaks the anti-oversell invariant).
// The id is marked NeedsPersist so a caller comparing against the in-memory
// projection alone (Heartbeat's write-on-change check) knows the DB row is
// still stale and forces a retry instead of treating "same state" as "already
// persisted". Satisfies lifecycle.ServerStore.
func (c *Cache) SetState(id string, s lifecycle.State) {
	c.mu.Lock()
	if b, ok := c.byID[id]; ok {
		b.State = s
	}
	c.mu.Unlock()

	r, err := c.st.SetServerState(context.Background(), id, s.DBString())
	if err != nil {
		c.markNeedsPersist(id, true)
		log.Printf("registry: persist state %s=%s: %v (cache updated; marked needs-persist for retry)", id, s, err)
		// Emit with the partially-updated Backend (State set, Baked unchanged).
		var snap Backend
		var nodeID string
		c.mu.RLock()
		if b, ok := c.byID[id]; ok {
			snap = *b
			nodeID = b.NodeID
		}
		c.mu.RUnlock()
		if nodeID != "" || snap.ID != "" {
			c.emit(CacheEvent{Kind: "state", ID: id, Backend: snap}, nodeID)
		}
		return
	}
	c.markNeedsPersist(id, false)
	var snap Backend
	var nodeID string
	c.mu.Lock()
	if b, ok := c.byID[id]; ok {
		b.Baked = r.BakedAt != nil
		snap = *b
		nodeID = b.NodeID
	}
	c.mu.Unlock()
	if snap.ID != "" {
		c.emit(CacheEvent{Kind: "state", ID: id, Backend: snap}, nodeID)
	}
}

// SetAddr writes the addr through to the store, then updates the cache.
func (c *Cache) SetAddr(ctx context.Context, id, addr string) error {
	defer c.lockID(id)() // commit order = cache order (lockID)
	if _, err := c.st.SetServerAddr(ctx, id, addr); err != nil {
		return err
	}
	var snap Backend
	var nodeID string
	c.mu.Lock()
	if b, ok := c.byID[id]; ok {
		b.Addr = addr
		snap = *b
		nodeID = b.NodeID
	}
	c.mu.Unlock()
	if snap.ID != "" {
		c.emit(CacheEvent{Kind: "addr", ID: id, Backend: snap}, nodeID)
	}
	return nil
}

// mirrorAndPush applies mirror to id's cached Backend and emits a "put" for
// it, so WatchServers re-reads the row and sends the owning agent the fresh
// spec (tri-02). An agent is DB-less: wake-on-join there starts the container
// from the agent's own copy of the spec (PreStart -> EnsureCurrent), and that
// copy moves only on a put, a reconnect snapshot or a panel Start/Restart.
// The plan, RAM, resize, alert-webhook, MOTD, properties and type/version
// setters go through here (B07); the other spec pushes are putSpec,
// repushSpec, SetWakeOnJoin and ResendServerSpecs. Each of those setters holds
// the server's stripe (lockID) from its store write through this call, so the
// cache takes the writes in the order they committed.
//
// Deliberately NOT a row reload: mirror changes only the fields the setter
// wrote, so the cached State stays as it is. SetState writes this cache first
// and, when the store write fails, leaves it ahead of the row on purpose
// (admission counts the cache); replacing the Backend with the row would
// revert that reservation. Several of these setters run on live servers
// (MOTD, properties and the webhook have no state gate; a resize applies to a
// running one) and the rest can race a wake.
//
// The put is SpecOnly, so no state goes to the node at all. This cache is not
// the freshest copy of the state, the node's own is: an agent reports only
// RUNNING and HIBERNATED as they happen, and STARTING, a failed start and the
// install states reach this cache with its next heartbeat. The agent used to
// apply every PUT's state over its own (applyWatchEvent), so a state riding
// along here rolled an agent back to the lagging copy (final review
// 2026-09-23, B07-state-echo; see CacheEvent.SpecOnly). It now applies a PUT's
// state only to an entry that PUT creates, and this put carries none anyway.
// The spec itself is read fresh from the store by WatchServers. An id the
// cache does not hold emits nothing.
func (c *Cache) mirrorAndPush(id string, mirror func(b *Backend)) {
	c.mu.Lock()
	b, ok := c.byID[id]
	if !ok {
		c.mu.Unlock()
		return
	}
	mirror(b)
	snap := *b
	c.mu.Unlock()
	c.emit(CacheEvent{Kind: "put", ID: id, Backend: snap, SpecOnly: true}, snap.NodeID) // emit without c.mu held
}

// SetServerPlan writes the billing plan through to the store, then updates
// the cached record and pushes the spec to the owning agent (mirrorAndPush;
// store is the source of truth, cache stays as-is on error).
func (c *Cache) SetServerPlan(ctx context.Context, id, plan string) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetServerPlan(ctx, id, plan)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(id, func(b *Backend) { b.Plan = r.Plan })
	return r, nil
}

// SetServerRam writes the provisioned RAM (MB) through to the store, then
// updates the cached record and pushes the spec (mirrors SetServerPlan: store
// is the source of truth, cache stays as-is on error).
func (c *Cache) SetServerRam(ctx context.Context, id string, ramMb int) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetServerRam(ctx, id, ramMb)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(id, func(b *Backend) { b.RamMB = r.RamMB })
	return r, nil
}

// ResizeServerWithCharge runs the store's atomic charge+resize (ADR-0045),
// then refreshes the cached record and pushes the spec — same write-through
// contract as SetServerRam: store is the source of truth, cache untouched on
// error.
func (c *Cache) ResizeServerWithCharge(ctx context.Context, eventID, note, accountID, serverID string, micros, listMicros int64, ramMb int) (store.Server, error) {
	defer c.lockID(serverID)() // commit order = cache order (lockID)
	r, err := c.st.ResizeServerWithCharge(ctx, eventID, note, accountID, serverID, micros, listMicros, ramMb)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(serverID, func(b *Backend) { b.RamMB = r.RamMB })
	return r, nil
}

// SetServerAlertWebhook writes the alert webhook URL through to the store,
// then updates the cached record and pushes the spec (mirrors SetServerPlan:
// store is the source of truth, cache stays as-is on error).
func (c *Cache) SetServerAlertWebhook(ctx context.Context, id, url string) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetServerAlertWebhook(ctx, id, url)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(id, func(b *Backend) { b.AlertWebhookURL = r.AlertWebhookURL })
	return r, nil
}

// SetServerMotd writes the in-game description through to the store, then
// updates the cached record and pushes the spec (mirrors
// SetServerAlertWebhook) — the sleeping ping responder reads Backend.MOTD, so
// the change is visible immediately.
func (c *Cache) SetServerMotd(ctx context.Context, id, motd string) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetServerMotd(ctx, id, motd)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(id, func(b *Backend) { b.MOTD = r.Motd })
	return r, nil
}

// UpdateHostname persists a new primary hostname + alias list, then rebuilds
// the backend's index entries (old host/alias keys are dropped, new ones
// inserted) and emits a "put" event (mirrors SetWakeOnJoin: WatchServers
// subscribers need the fresh spec so a remote agent's proxy config catches up).
//
// Re-reads via c.st.GetServer AFTER the write rather than indexing
// UpdateServerHostname's own returned row directly (I2, whole-branch
// review): that row comes from store.toServer(r), which — unlike
// GetServer/ListServers — never attaches CustomDomains (a computed join
// over server_domains, not a column on servers). Indexing it directly would
// silently DROP a verified custom domain's byHost entry on every hostname
// rewrite: the old-key cleanup below runs first, then re-adds only what
// fromStore sees in the fresh row's Aliases — which, without this re-read,
// would be aliases-only, and nothing would ever put the domain's key back.
// This mirrors refreshDomainAliasesAndEmit below, which exists for exactly
// the same reason on the domain add/remove/state-change paths; agents stay
// correct regardless because the spec they receive is always built from a
// fresh GetServer-sourced put — only this control node's own resolve path
// was affected.
func (c *Cache) UpdateHostname(ctx context.Context, id, hostname string, aliases []string) (store.Server, error) {
	written, err := c.st.UpdateServerHostname(ctx, id, hostname, aliases)
	if err != nil {
		return store.Server{}, err
	}
	srv, err := c.st.GetServer(ctx, id)
	if err != nil {
		// The hostname write already committed; only this domain-aware
		// re-read failed. Index what UpdateServerHostname itself returned
		// rather than lose the write entirely — the cache goes briefly stale
		// on CustomDomains (no worse than the bug this fixes), not wrong on
		// the hostname/alias rewrite that actually happened.
		log.Printf("registry: UpdateHostname %s: re-read after hostname write: %v", id, err)
		srv = written
	}
	c.reindexHosts(id, srv, false)
	// A member's [servers] key is its hostname's FIRST LABEL
	// (registry.NetworkMemberName), so a rename changes what its proxy renders
	// even though network_id never moved — the same reason
	// store.UpdateServerHostname touches config_changed_at (whole-branch
	// review C4). written (not srv) is the post-write row from the SAME
	// transaction as the rename — a hostname rewrite never changes
	// NetworkID, so either row would agree, but written needs no extra read
	// to already be correct.
	c.repushNetworkProxies(ctx, written.NetworkID)
	return srv, nil
}

// reindexHosts replaces id's index entry with srv: every host key the old
// entry held goes, srv's go in, and the node hears a spec-only PUT (the id is
// unchanged, so the node holds it; see CacheEvent.SpecOnly). keepState carries
// the old entry's runtime State over (the cache's State can be ahead of the
// row).
func (c *Cache) reindexHosts(id string, srv store.Server, keepState bool) {
	c.mu.Lock()
	nb := fromStore(srv)
	if old, ok := c.byID[id]; ok {
		delete(c.byHost, hostKey(old.Hostname))
		for _, a := range old.Aliases {
			delete(c.byHost, hostKey(a))
		}
		if keepState {
			nb.State = old.State
		}
	}
	c.putLocked(nb)
	c.mu.Unlock()
	c.emit(CacheEvent{Kind: "put", ID: id, Backend: nb, SpecOnly: true}, nb.NodeID)
}

// reindexReleased is ReleaseNameHold's index step: REPLACE-only, unlike
// reindexHosts. If id has a live entry, it is updated to srv (old host keys
// dropped, new ones in, runtime State carried over) and the node hears a
// spec-only PUT (CacheEvent.SpecOnly: a live entry is one the node holds) —
// otherwise this does nothing at all. ReleaseNameHold re-reads by the OLD id
// (the hold's holder), and N1 (final whole-branch re-review) is exactly the
// case where that id is no longer live: the holder's own rename won a race
// and already re-keyed the cache onto a new id via reindexRenamed. Creating a
// fresh byID/byHost entry for a retired id here would resurrect a ghost that
// answers to a name the new id now owns; reindexHosts's unconditional
// putLocked would do exactly that, which is why the release path uses this
// instead.
func (c *Cache) reindexReleased(id string, srv store.Server) {
	c.mu.Lock()
	old, ok := c.byID[id]
	if !ok {
		c.mu.Unlock()
		return
	}
	delete(c.byHost, hostKey(old.Hostname))
	for _, a := range old.Aliases {
		delete(c.byHost, hostKey(a))
	}
	nb := fromStore(srv)
	nb.State = old.State
	c.putLocked(nb)
	c.mu.Unlock()
	c.emit(CacheEvent{Kind: "put", ID: id, Backend: nb, SpecOnly: true}, nb.NodeID)
}

// ReleaseNameHold frees an expired name hold through the store (ADR-0083,
// spec §7): the store drops the name's aliases and the hold row in ONE
// transaction (store.ReleaseNameHold, final review C1), then the index
// follows — re-read so custom domains fold in (the store's row carries none,
// the UpdateHostname lesson), the released names stop resolving here, and the
// node hears PUT so the agent stops answering to them too. A release the
// store refused (released=false) touches nothing.
//
// N1 (final whole-branch re-review): the re-read is BY THE OLD id (the
// hold's holder), and a release can race that very holder's own rename — the
// store's ReleaseNameHold and RenameServer each commit in one transaction,
// serialized by Postgres's row lock on servers.id, so a release that was
// waiting on that lock can find, once it finally runs, that the rename
// already landed and re-keyed the cache onto a new id (reindexRenamed).
// serverID then names nothing any more and this re-read fails not-found.
// Falling back to the release's own `written` row and indexing it
// unconditionally would resurrect a byID/byHost entry for the id the rename
// just retired — a ghost that answers to a name the new id now owns. The
// index therefore goes through reindexReleased, not reindexHosts:
// REPLACE-only, so a serverID no longer in byID (this race) is left alone —
// the rename's own re-key already indexed the new id with the right aliases.
func (c *Cache) ReleaseNameHold(ctx context.Context, name, serverID string) (bool, store.Server, error) {
	released, written, err := c.st.ReleaseNameHold(ctx, name, serverID)
	if err != nil || !released {
		return false, store.Server{}, err
	}
	srv, err := c.st.GetServer(ctx, serverID)
	if err != nil {
		// Committed; only the domain-aware re-read failed. Fall back to the
		// written row — reindexReleased below still only applies it if
		// serverID is still a live cache entry.
		log.Printf("registry: ReleaseNameHold %s of %s: re-read after release: %v", name, serverID, err)
		srv = written
	}
	c.reindexReleased(serverID, srv)
	return true, srv, nil
}

// RenameServer commits a rename through the store — the commit point
// (ADR-0083) — then re-keys the index: the old id and every host key it held
// go, the new entry goes in (re-read so custom domains fold in, the same
// reason UpdateHostname re-reads), and the node hears REMOVE(old) then
// PUT(new). The runtime state of the old entry is carried over: the cache's
// State can be ahead of the row it was loaded from.
//
// Every server-id-keyed piece of Cache state was checked for this re-key
// (task-15 review extension, point 1): byID and byHost are handled below;
// needsPersist is dropped for the old id via markNeedsPersist (a fresh id
// starts with none); subs is keyed by subscription handle + a node filter,
// never by server id, so it needs nothing here. Network membership, the
// external-backend port and BackendsOnNode/NetworkProxyForNode are pure
// read-throughs to the store with no in-memory index in Cache at all (see
// their docs above) — nothing to re-key. Backend itself carries no other
// id-keyed side table.
func (c *Cache) RenameServer(ctx context.Context, p store.RenameParams) (store.Server, error) {
	renamed, err := c.st.RenameServer(ctx, p)
	if err != nil {
		return store.Server{}, err
	}
	srv, err := c.st.GetServer(ctx, p.NewID)
	if err != nil {
		log.Printf("registry: RenameServer %s -> %s: re-read after commit: %v", p.OldID, p.NewID, err)
		srv = renamed
	}
	// The store just committed this very rename: the row is ours by
	// construction, so no account guard (refusing here would leave the cache
	// on the old id after a landed commit).
	if _, err := c.reindexRenamed(p.OldID, srv, false); err != nil {
		return store.Server{}, err
	}
	return srv, nil
}

// AdoptRename is RenameServer's re-index half WITHOUT the store call (ADR-0083,
// Task 16 ruling R5): for a rename whose commit landed although the call that
// made it reported an error — the store row is already under newID, the cache
// still holds oldID. It re-reads newID from the store and re-indexes exactly
// as RenameServer does (same helper, one code path).
//
// It refuses — leaving the cache untouched — when the new row cannot be read
// (dropping the old entry with nothing to replace it would make the server
// unreachable by every name) and when the new row belongs to a different
// account than the old entry: newID then names somebody else's server, and
// adopting it would hand that server the old entry's names. The caller
// (api.RenameServer) proves the commit was its own before calling; the
// account check is the cache's own belt-and-braces.
//
// alreadyKeyed reports that there was nothing under oldID and newID was
// already indexed — the pair was re-keyed before (a leftover intent re-settled
// after its rename finished, or a cache loaded from the database after a
// restart). The live entry's runtime State is kept (Task 16b fix round 1, M2).
func (c *Cache) AdoptRename(ctx context.Context, oldID, newID string) (srv store.Server, alreadyKeyed bool, err error) {
	srv, err = c.st.GetServer(ctx, newID)
	if err != nil {
		return store.Server{}, false, fmt.Errorf("registry: AdoptRename %s -> %s: read %s: %w", oldID, newID, newID, err)
	}
	alreadyKeyed, err = c.reindexRenamed(oldID, srv, true)
	if err != nil {
		return store.Server{}, false, err
	}
	return srv, alreadyKeyed, nil
}

// reindexRenamed moves the index from oldID to srv (the renamed row): the old
// id and every host key it held go, the new entry goes in carrying the old
// entry's runtime State, the old id's needs-persist flag is dropped, and the
// node hears REMOVE(old) — to the old entry's node — then PUT(new) — to the
// new row's node. With sameAccount, a row whose account differs from the old
// entry's is refused before anything changes (AdoptRename's guard).
//
// With no entry under oldID but one already under srv.ID (alreadyKeyed), that
// live entry's runtime State is carried instead and its host keys are dropped
// before re-indexing — the row's DB state must not overwrite a live one.
func (c *Cache) reindexRenamed(oldID string, srv store.Server, sameAccount bool) (alreadyKeyed bool, err error) {
	var old Backend
	had := false
	c.mu.Lock()
	if b, ok := c.byID[oldID]; ok {
		if sameAccount && b.AccountID != srv.AccountID {
			c.mu.Unlock()
			return false, fmt.Errorf("registry: rename %s -> %s: the new row belongs to account %q, the old entry to %q", oldID, srv.ID, srv.AccountID, b.AccountID)
		}
		old, had = *b, true
		delete(c.byHost, hostKey(b.Hostname))
		for _, a := range b.Aliases {
			delete(c.byHost, hostKey(a))
		}
		delete(c.byID, oldID)
	}
	nb := fromStore(srv)
	if had {
		nb.State = old.State
	} else if cur, ok := c.byID[srv.ID]; ok {
		alreadyKeyed = true
		nb.State = cur.State
		delete(c.byHost, hostKey(cur.Hostname))
		for _, a := range cur.Aliases {
			delete(c.byHost, hostKey(a))
		}
	}
	c.putLocked(nb)
	c.mu.Unlock()
	c.markNeedsPersist(oldID, false)
	if had {
		c.emit(CacheEvent{Kind: "remove", ID: oldID, Backend: old}, old.NodeID)
	}
	// With its state, unlike a spec push: the node may not hold the new id
	// yet (CacheEvent.SpecOnly). An agent whose own rename step already
	// re-keyed its entry (AgentStore.Rekey) holds it, and keeps its own state.
	c.emit(CacheEvent{Kind: "put", ID: nb.ID, Backend: nb}, nb.NodeID)
	return alreadyKeyed, nil
}

// refreshDomainAliasesAndEmit re-reads srv's row and re-indexes its Backend
// the same way UpdateHostname does: any byHost key the OLD Backend held
// (hostname or alias) that the fresh row no longer carries is dropped before
// the new entry is inserted, then a "put" event is emitted. Domain add/remove/
// state-change all go through this — not the simpler put()+repushSpec() pair
// extra-ports/external-backend use — because those never change the alias
// list, while a domain transitioning to/from "verified" does (store.
// AliasesWithDomains folds verified custom domains into Aliases). Without the
// explicit delete here, a removed or demoted domain's byHost entry would keep
// pointing at this server's stale *Backend forever (Resolve would keep
// answering for a domain the owner just removed, and a later claimant of the
// same string would collide with a phantom entry) — putLocked only ever ADDS
// byHost keys, it never prunes ones no longer present in the fresh Aliases.
// The put is spec-only: a domain change is for a server its node already
// holds (CacheEvent.SpecOnly).
func (c *Cache) refreshDomainAliasesAndEmit(ctx context.Context, id string) {
	srv, err := c.st.GetServer(ctx, id)
	if err != nil {
		log.Printf("registry: refresh domain aliases %s: %v", id, err)
		return
	}
	c.mu.Lock()
	if old, ok := c.byID[id]; ok {
		delete(c.byHost, hostKey(old.Hostname))
		for _, a := range old.Aliases {
			delete(c.byHost, hostKey(a))
		}
	}
	nb := fromStore(srv)
	c.putLocked(nb)
	c.mu.Unlock()
	c.emit(CacheEvent{Kind: "put", ID: id, Backend: nb, SpecOnly: true}, nb.NodeID)
}

// AddServerDomain claims domain d for a server (write-through: store first,
// then re-index + emit). A freshly-added domain starts store.DomainPending —
// not yet an alias (AliasesWithDomains only folds in VERIFIED domains) — so
// this particular call's emit repushes a spec with no observable change to
// Aliases. It stays on the write-through path anyway, for the same reason
// SetWakeOnJoin and every other Cache mutator does regardless of whether a
// given call happens to change anything visible: a future change to what
// "pending" means, or a race with a concurrent state transition, must not
// have to be reasoned about at this call site — the emit is cheap, a missed
// one is not.
func (c *Cache) AddServerDomain(ctx context.Context, d store.ServerDomain) (store.ServerDomain, error) {
	sd, err := c.st.AddServerDomain(ctx, d)
	if err != nil {
		return store.ServerDomain{}, err
	}
	c.refreshDomainAliasesAndEmit(ctx, d.ServerID)
	return sd, nil
}

// RemoveServerDomain releases a domain claim. If the domain was verified,
// this removes an entry from the server's Aliases — refreshDomainAliasesAndEmit's
// byHost cleanup is what makes the domain stop resolving immediately instead
// of on the owning agent's next reconnect.
func (c *Cache) RemoveServerDomain(ctx context.Context, serverID, domain string) error {
	if err := c.st.RemoveServerDomain(ctx, serverID, domain); err != nil {
		return err
	}
	c.refreshDomainAliasesAndEmit(ctx, serverID)
	return nil
}

// SetServerDomainState records a verification result for domain (the
// verifier sweep's write path) and repushes serverID's spec: a transition
// INTO store.DomainVerified adds an alias, a transition OUT of it (demote to
// failed/pending) removes one — either way the alias list changed and the
// owning agent needs the fresh spec now, not on its next reconnect. serverID
// is not derivable from the store's SetServerDomainState (keyed by domain
// alone), so callers must pass the same id they used to look the row up —
// and (task 6 review, finding 2) that same id is now also passed THROUGH to
// the store as a WHERE-clause guard, so a release/re-claim race between the
// sweep's read and this write makes the write a no-op instead of a
// cross-tenant misattribution.
func (c *Cache) SetServerDomainState(ctx context.Context, serverID, domain, state, lastError string) error {
	if err := c.st.SetServerDomainState(ctx, domain, serverID, state, lastError); err != nil {
		return err
	}
	c.refreshDomainAliasesAndEmit(ctx, serverID)
	return nil
}

// ListServerDomains delegates to the store (plain read, mirrors
// PeakPlayersSince/ListServerEventsSince above — domains aren't projected
// into Backend/byID directly, only their verified subset is, via Aliases).
func (c *Cache) ListServerDomains(ctx context.Context, serverID string) ([]store.ServerDomain, error) {
	return c.st.ListServerDomains(ctx, serverID)
}

// CountServerDomains delegates to the store (plain read; backs
// AddServerDomain's per-server cap, mirrors CountServerPorts below).
func (c *Cache) CountServerDomains(ctx context.Context, serverID string) (int64, error) {
	return c.st.CountServerDomains(ctx, serverID)
}

// ListAllServerDomains delegates to the store (plain read, same reasoning as
// ListServerDomains above — the fleet-wide sweep that reads this has nothing
// to write until it calls SetServerDomainState, which is what actually goes
// through the write-through path).
func (c *Cache) ListAllServerDomains(ctx context.Context) ([]store.ServerDomain, error) {
	return c.st.ListAllServerDomains(ctx)
}

// SetServerProperties writes the editable properties + per-server idle timeout
// through to the store, refreshes the cached record and pushes the spec (so
// the seed loop's next pass and EnsureCurrent see the new values — on an agent
// node too).
func (c *Cache) SetServerProperties(ctx context.Context, id string, props map[string]string, idleTimeoutMinutes int) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetServerProperties(ctx, id, props, idleTimeoutMinutes)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(id, func(b *Backend) {
		b.IdleTimeoutMinutes = r.IdleTimeoutMinutes
		b.MaxPlayers = maxPlayersFromProps(r.Properties)
	})
	return r, nil
}

// PatchServerProperties is SetServerProperties' key-level form, and the one the
// API writes through (2026-09-23 review of B08, I1): the store writes the keys
// in set, removes the keys in clear and keeps every other key as the row holds
// it; nil idleTimeoutMinutes keeps the stored timeout. After the write it does
// exactly what SetServerProperties does — the cached IdleTimeoutMinutes and
// MaxPlayers come from the row the store returned, which carries what other
// writers stored as well as this patch, and the spec goes to the owning agent.
func (c *Cache) PatchServerProperties(ctx context.Context, id string, set map[string]string, clear []string, idleTimeoutMinutes *int) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.PatchServerProperties(ctx, id, set, clear, idleTimeoutMinutes)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(id, func(b *Backend) {
		b.IdleTimeoutMinutes = r.IdleTimeoutMinutes
		b.MaxPlayers = maxPlayersFromProps(r.Properties)
	})
	return r, nil
}

// SetServerTypeVersion writes the core type + Minecraft version through to the
// store, then updates the cached record and pushes the spec (mirrors
// SetServerPlan: store is the source of truth, cache stays as-is on error).
// Backend does not carry type/version themselves — only the derived Modded and
// ProxyProtoCapable flags need a refresh; the pushed spec carries both.
func (c *Cache) SetServerTypeVersion(ctx context.Context, id, typ, version string) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetServerTypeVersion(ctx, id, typ, version)
	if err != nil {
		return store.Server{}, err
	}
	c.mirrorAndPush(id, func(b *Backend) {
		b.Modded = moddedServer(r)
		b.ProxyProtoCapable = paperFamilyType(r)
	})
	return r, nil
}

// SetQuotaExceeded writes the disk-quota flag through to the store, then updates
// the cached record (mirrors SetServerPlan: store is the source of truth, cache
// stays as-is on error). The quota sweep calls this through the cache — not the
// store directly — so the EnsureRunning/bake gate, which reads the cached
// Backend.QuotaExceeded, sees the flag immediately (no staleness window).
func (c *Cache) SetQuotaExceeded(ctx context.Context, id string, exceeded bool) error {
	defer c.lockID(id)() // commit order = cache order (lockID)
	if err := c.st.SetQuotaExceeded(ctx, id, exceeded); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if b, ok := c.byID[id]; ok {
		b.QuotaExceeded = exceeded
	}
	return nil
}

// SetServerDiskQuota writes the per-server disk-quota override through to the
// store and refreshes the cached Backend so the next quota sweep resolves the
// new cap without a staleness window.
func (c *Cache) SetServerDiskQuota(ctx context.Context, id string, mb int64) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetServerDiskQuota(ctx, id, mb)
	if err != nil {
		return store.Server{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if b, ok := c.byID[id]; ok {
		b.DiskQuotaMB = r.DiskQuotaMB
	}
	return r, nil
}

// SetServerDiskUsage records the last du measurement through to the store and
// mirrors it on the cached Backend for the panel's disk display.
func (c *Cache) SetServerDiskUsage(ctx context.Context, id string, mb int64) error {
	defer c.lockID(id)() // commit order = cache order (lockID)
	if err := c.st.SetServerDiskUsage(ctx, id, mb); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if b, ok := c.byID[id]; ok {
		v := mb
		b.DiskUsageMB = &v
	}
	return nil
}

// SetServerSftp persists the per-server SFTP flag + password hash and re-emits
// the spec so a remote node's SFTP daemon (which validates from its spec cache)
// picks up the new credential live.
func (c *Cache) SetServerSftp(ctx context.Context, id string, enabled bool, passwordHash string) (store.Server, error) {
	srv, err := c.st.SetServerSftp(ctx, id, enabled, passwordHash)
	if err != nil {
		return store.Server{}, err
	}
	c.repushSpec(ctx, id)
	return srv, nil
}

// SetPublicStatus writes the public-status opt-in flags + slug through to the
// store. The public read path (GetServerBySlug) hits the store directly via
// GetServerByPublicSlug, so no slug index is kept in memory and the cached
// Backend is not mirrored (Backend does not carry these fields).
func (c *Cache) SetPublicStatus(ctx context.Context, id string, enabled, showAddress bool, slug string) (store.Server, error) {
	r, err := c.st.SetPublicStatus(ctx, id, enabled, showAddress, slug)
	if err != nil {
		return store.Server{}, err
	}
	return r, nil
}

// PeakPlayersSince, ListServerEventsSince and LastEventBefore are thin
// forwards to the store (public-status enrichment, SEO Phase 1b Task 3) —
// mirroring SetPublicStatus above, these read-only queries need no in-memory
// mirroring (Backend does not carry player-sample/event history).
func (c *Cache) PeakPlayersSince(ctx context.Context, id string, since time.Time) (int32, error) {
	return c.st.PeakPlayersSince(ctx, id, since)
}

func (c *Cache) ListServerEventsSince(ctx context.Context, id string, since time.Time) ([]store.ServerEvent, error) {
	return c.st.ListServerEventsSince(ctx, id, since)
}

func (c *Cache) LastEventBefore(ctx context.Context, id string, before time.Time) (store.ServerEvent, bool, error) {
	return c.st.LastEventBefore(ctx, id, before)
}

// SetWakeOnJoin writes the join-wake flag through to the store, mirrors it on
// the cached Backend (the NA edge resolver reads it), and emits a spec-only
// "put" event so WatchServers pushes the fresh spec to the owning agent
// immediately — without this the EU agent's spec store would stay stale until
// reconnect. No state rides along (CacheEvent.SpecOnly): the agent's own is
// the fresher one.
func (c *Cache) SetWakeOnJoin(ctx context.Context, id string, enabled bool) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	r, err := c.st.SetWakeOnJoin(ctx, id, enabled)
	if err != nil {
		return store.Server{}, err
	}
	var snap Backend
	var found bool
	c.mu.Lock()
	if b, ok := c.byID[id]; ok {
		b.WakeOnJoin = r.WakeOnJoin
		snap = *b
		found = true
	}
	c.mu.Unlock()
	if found {
		c.emit(CacheEvent{Kind: "put", ID: id, Backend: snap, SpecOnly: true}, snap.NodeID) // emit without c.mu held
	}
	return r, nil
}

// ErrNodeFlipUnverified marks the SetServerNode outcomes that are neither
// clean success nor clean failure: the store write LANDED (the server's
// node_id really is the target now) but the call cannot hand back a verified
// row — either the follow-up read that returns the fresh row failed, or the
// write itself reported an error although the re-read row already names the
// target (a context cancelled mid-statement, which Postgres commits anyway).
// The cache and the per-node spec events are still brought in line with the
// target, so nothing diverges — but the caller must not report this as "the
// assignment never changed" (whole-branch review, IMPORTANT 5; orphan-guard
// review, I-1).
var ErrNodeFlipUnverified = errors.New("registry: node assignment written but could not be re-read")

// nodeFlipRecheckTimeout bounds SetServerNode's re-read after a failed write.
// That read runs detached from the caller's context — the usual reason for the
// failure is that context being cancelled mid-statement — so it needs a bound
// of its own.
const nodeFlipRecheckTimeout = 10 * time.Second

// SetServerNode переселяет сервер на другую ноду write-through: пишет БД,
// обновляет кэш и рассылает события так, чтобы обе стороны узнали о смене
// владельца. Порядок событий важен: сначала remove на СТАРУЮ ноду (её агент
// снимает спеку), затем put на НОВУЮ. Сырой store.SetServerNode вызывать
// нельзя — маршрутизация (Router.clientFor) и per-node рассылка спеков
// (WatchServers) обе читают NodeID из этого кэша, а не из БД.
func (c *Cache) SetServerNode(ctx context.Context, id, nodeID string) (store.Server, error) {
	c.mu.RLock()
	var prev Backend
	prevOK := false
	if b, ok := c.byID[id]; ok {
		prev, prevOK = *b, true
	}
	c.mu.RUnlock()

	if err := c.st.SetServerNode(ctx, id, nodeID); err != nil {
		// Ошибка записи ещё не значит «флипа не было»: UPDATE, чей контекст
		// отменили посреди запроса (так было у MigrateServer и реактивного
		// переезда, пока флип servermove шёл на контексте запроса, — maple
		// 2026-09-20; теперь он отвязан, и остаются его дедлайн flipTimeout и
		// флип дрейна флота, fleet.Manager, на контексте дрейна), Postgres может закоммитить
		// и после того, как клиент сдался. Нетронутый кэш при уже сменившейся
		// строке — раскол источников: БД говорит «цель», маршрутизация
		// (Router.clientFor, WatchServers) — «источник», и следующий переезд,
		// взявший ноду из БД, чистит ту ноду, где сервер живёт (ревью
		// orphan-guard, I-1). Поэтому строка перечитывается на контексте,
		// отвязанном от отмены вызывающего: уже цель — флип доводится до кэша
		// и возвращается ErrNodeFlipUnverified; старая нода или нечитаемая
		// строка — кэш не трогаем. Коммит, догнавший уже после перечитывания,
		// отсюда не виден — его ловит сверка кэша с БД перед следующим
		// переездом (servermove.Deps.NodeOf в cmd/controlplane).
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeFlipRecheckTimeout)
		row, rerr := c.st.GetServer(rctx, id)
		cancel()
		if rerr != nil || row.NodeID != nodeID {
			return store.Server{}, err
		}
		if prevOK {
			c.emitNodeFlip(id, prev, nodeID)
		} else {
			c.put(fromStore(row))
		}
		return store.Server{}, fmt.Errorf("%w: %s -> %s: the write reported %v, but the row already names %s", ErrNodeFlipUnverified, id, nodeID, err, nodeID)
	}
	srv, err := c.st.GetServer(ctx, id)
	if err != nil {
		// Запись УЖЕ прошла: в БД нода уже целевая, не прочиталась только
		// свежая строка. Раньше здесь был ранний return без единой правки
		// кэша и без событий — Postgres говорил «цель», кэш (из которого
		// читают и Router.clientFor, и WatchServers) говорил «источник», и
		// расхождение доживало до рестарта control-plane, после которого
		// маршрутизация уезжала на ноду со снимком-старьём, а нетронутый
		// источник держал актуальные данные (ревью ветки, IMPORTANT 5).
		//
		// Поэтому write-through доводится до конца по ИЗВЕСТНОМУ намерению
		// (последний известный Backend + новый NodeID), а ошибка возвращается
		// отличимой — ErrNodeFlipUnverified, чтобы вызывающий не выдал это за
		// «флипа не было».
		if prevOK {
			c.emitNodeFlip(id, prev, nodeID)
		}
		return store.Server{}, fmt.Errorf("%w: %s -> %s: %v", ErrNodeFlipUnverified, id, nodeID, err)
	}
	if prevOK && prev.NodeID != "" && prev.NodeID != nodeID {
		c.emit(CacheEvent{Kind: "remove", ID: id, Backend: prev}, prev.NodeID)
	}
	c.put(fromStore(srv)) // put сам эмитит "put" в сторону НОВОЙ ноды — со state: у неё этой записи ещё нет (CacheEvent.SpecOnly)
	return srv, nil
}

// emitNodeFlip приводит кэш и per-node рассылку к уже совершившемуся переезду,
// когда свежую строку прочитать не удалось: берёт последний известный Backend
// и меняет в нём ТОЛЬКО NodeID. Порядок тот же, что на успешном пути —
// сначала remove на СТАРУЮ ноду, затем put на НОВУЮ.
func (c *Cache) emitNodeFlip(id string, prev Backend, nodeID string) {
	if prev.NodeID != "" && prev.NodeID != nodeID {
		c.emit(CacheEvent{Kind: "remove", ID: id, Backend: prev}, prev.NodeID)
	}
	moved := prev
	moved.NodeID = nodeID
	c.put(moved)
}

// SetBedrockCrossplay write-through: flips the bundle flag and re-emits the
// server's spec so WatchServers pushes the fresh bedrock_crossplay to the
// owning agent immediately (same class of staleness bug fixed for ports,
// SFTP, and server-networks — see SetServerNetwork above). The flag is not
// mirrored onto Backend: nothing reads it off the hot Resolve/ResolveByID
// path (unlike WakeOnJoin), so a full re-fetch on write is sufficient and
// keeps this consistent with the WatchServers wire path (specForWatch always
// re-fetches from the store, not from Backend). The put is spec-only
// (putSpec): the owning node already holds the server.
func (c *Cache) SetBedrockCrossplay(ctx context.Context, id string, enabled bool) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	if _, err := c.st.SetBedrockCrossplay(ctx, id, enabled); err != nil {
		return store.Server{}, err
	}
	srv, err := c.st.GetServer(ctx, id)
	if err != nil {
		return store.Server{}, err
	}
	c.putSpec(fromStore(srv))
	return srv, nil
}

// SetExternalBackend allocates (enable) or frees (disable) the server's public
// external-backend port and re-emits its spec ("put" cache event) so the
// owning agent's edge opens or closes the public listener without waiting for
// a reconnect — write-through, same shape as SetBedrockCrossplay/
// SetServerNetwork (GetServer then put(fromStore(...))). Deliberately NOT
// ALSO calling repushSpec: repushSpec only re-does that identical
// GetServer+put internally (see its doc) — calling both here would fetch the
// row twice and emit two "put" events for one toggle, which is what
// AttachServerToNetwork/AddServerPort do when they DON'T already hold the
// fresh row themselves. We do, so a single put suffices, mirroring
// SetBedrockCrossplay exactly. On store.ErrExternalPortsExhausted nothing was
// written, so nothing is repushed. The port itself is not mirrored onto
// Backend — nothing on the hot Resolve/ResolveByID path reads it (the
// control-node port-binding source, edgeadapters.networkPortBindingsForNode,
// reads cache.ListServers, which delegates straight to the store, same as
// NetworkPort) — put(fromStore(...)) here exists only to keep Backend's other
// fields (state, addr, ...) fresh and to fire the "put" event agents watch for.
// The put is spec-only (putSpec): the owning node already holds the server.
func (c *Cache) SetExternalBackend(ctx context.Context, id string, enable bool, from, to int) (store.Server, error) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	if _, err := c.st.SetExternalBackend(ctx, id, enable, from, to); err != nil {
		return store.Server{}, err
	}
	srv, err := c.st.GetServer(ctx, id)
	if err != nil {
		return store.Server{}, err
	}
	c.putSpec(fromStore(srv))
	return srv, nil
}

// RequestBuildUpdate delegates to the store (Task 2's time-boxed marker).
// Unlike SetWakeOnJoin, BuildUpdateRequestedAt is not part of Backend/byID —
// GetServer reads the store fresh on every call (see below), so provisioning's
// installedFor sees this write immediately without any in-memory mirroring or
// cache-event emission.
func (c *Cache) RequestBuildUpdate(ctx context.Context, id string) (store.Server, error) {
	return c.st.RequestBuildUpdate(ctx, id)
}

// ClearBuildUpdate delegates to the store, same passthrough shape as
// RequestBuildUpdate (not part of Backend/byID — GetServer reads the store
// fresh on every call, so no in-memory mirroring or cache-event emission is
// needed here either).
func (c *Cache) ClearBuildUpdate(ctx context.Context, id string) (store.Server, error) {
	return c.st.ClearBuildUpdate(ctx, id)
}

// GetServerBySlug resolves a public slug to its server via the store's point
// query (UNIQUE index). Returns false when no server has that slug.
func (c *Cache) GetServerBySlug(ctx context.Context, slug string) (store.Server, bool) {
	r, err := c.st.GetServerByPublicSlug(ctx, slug)
	if err != nil {
		return store.Server{}, false
	}
	return r, true
}

// RunningAllocationForNode is RunningAllocation scoped to one node — the
// per-node capacity admission (ADR-0027). nodeID == "" means "all nodes".
func (c *Cache) RunningAllocationForNode(nodeID string) (count int, ramMB int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, b := range c.byID {
		if nodeID != "" && b.NodeID != nodeID {
			continue
		}
		if b.State != lifecycle.StateHibernated && b.State != lifecycle.StateInstallFailed && b.State != lifecycle.StateStartFailed {
			count++
			ramMB += b.RamMB
		}
	}
	return
}

// RunningCPUsForNode sums the guaranteed CPUs of active (non-hibernated) servers
// on nodeID, using cpusForRAM to map each server's RAM to its tier quota.
// nodeID == "" means "all nodes". Mirrors RunningAllocationForNode's active filter.
func (c *Cache) RunningCPUsForNode(nodeID string, cpusForRAM func(ramMB int) float64) float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var sum float64
	for _, b := range c.byID {
		if nodeID != "" && b.NodeID != nodeID {
			continue
		}
		if b.State != lifecycle.StateHibernated && b.State != lifecycle.StateInstallFailed && b.State != lifecycle.StateStartFailed {
			sum += cpusForRAM(b.RamMB)
		}
	}
	return sum
}

// RunningCPUsForNodePlan is RunningCPUsForNode scoped to a single plan tier:
// free=true sums only "free"-plan servers, free=false sums every other plan
// (paid). The two are mutually exclusive over the active-state filter, so a
// caller summing both totals separately gets the same grand total as
// RunningCPUsForNode — but neither total can ever see the other's servers.
// This backs the free-pool moat (spec §5a): free-tier CPU usage is accounted
// in a wholly separate budget from the paid capacity guarantee.
func (c *Cache) RunningCPUsForNodePlan(nodeID string, free bool, cpusForRAM func(ramMB int) float64) float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var sum float64
	for _, b := range c.byID {
		if nodeID != "" && b.NodeID != nodeID {
			continue
		}
		if (b.Plan == "free") != free {
			continue
		}
		if b.State != lifecycle.StateHibernated && b.State != lifecycle.StateInstallFailed && b.State != lifecycle.StateStartFailed {
			sum += cpusForRAM(b.RamMB)
		}
	}
	return sum
}

// RunningAllocation returns the count of active (non-hibernated) servers and
// their summed RAM across all nodes — used by the controller's capacity admission.
// Delegates to RunningAllocationForNode("") for the all-nodes path.
func (c *Cache) RunningAllocation() (int, int) { return c.RunningAllocationForNode("") }

// RunningCPUs sums the guaranteed CPUs of active (non-hibernated) servers across
// all nodes, using cpusForRAM to map each server's RAM to its tier quota.
// Delegates to RunningCPUsForNode("", f) for the all-nodes path.
func (c *Cache) RunningCPUs(f func(int) float64) float64 { return c.RunningCPUsForNode("", f) }

// List returns a snapshot of all cached servers as lifecycle records — input
// for the reconciler (ADR-0016).
func (c *Cache) List() []lifecycle.ServerRecord {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]lifecycle.ServerRecord, 0, len(c.byID))
	for _, b := range c.byID {
		out = append(out, lifecycle.ServerRecord{ID: b.ID, NodeID: b.NodeID, Container: b.Container, Addr: b.Addr, State: b.State, RamMB: b.RamMB, Baked: b.Baked, Modded: b.Modded, Plan: b.Plan, AlertWebhookURL: b.AlertWebhookURL, AccountID: b.AccountID, QuotaExceeded: b.QuotaExceeded, IdleTimeoutMinutes: b.IdleTimeoutMinutes})
	}
	return out
}

// ListForNode returns a snapshot of cached servers scoped to nodeID. nodeID ""
// returns all servers (identical to List but as node-ID-filtered ServerRecords).
func (c *Cache) ListForNode(nodeID string) []lifecycle.ServerRecord {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]lifecycle.ServerRecord, 0, len(c.byID))
	for _, b := range c.byID {
		if nodeID != "" && b.NodeID != nodeID {
			continue
		}
		out = append(out, lifecycle.ServerRecord{ID: b.ID, Container: b.Container, Addr: b.Addr, State: b.State, RamMB: b.RamMB, Baked: b.Baked, Modded: b.Modded, Plan: b.Plan, AlertWebhookURL: b.AlertWebhookURL, AccountID: b.AccountID, NodeID: b.NodeID, QuotaExceeded: b.QuotaExceeded, IdleTimeoutMinutes: b.IdleTimeoutMinutes})
	}
	return out
}

// Subscribe returns a buffered channel that receives CacheEvents for servers on
// nodeID (nodeID "" = all nodes) and an idempotent unsubscribe func that closes
// the channel. Non-blocking fan-out: a full subscriber buffer drops the event
// (the agent re-snapshots on reconnect via WatchServers — every spec, and the
// state of an id it does not hold; a state event for an id it holds only ever
// echoed that node's own report, see clustersvc ControlServer.WatchServers).
func (c *Cache) Subscribe(nodeID string) (<-chan CacheEvent, func()) {
	c.mu.Lock()
	if c.subs == nil {
		c.subs = map[int]*subscriber{}
	}
	id := c.nextSub
	c.nextSub++
	s := &subscriber{nodeID: nodeID, ch: make(chan CacheEvent, 256)}
	c.subs[id] = s
	c.mu.Unlock()
	return s.ch, func() {
		c.mu.Lock()
		if _, ok := c.subs[id]; ok {
			delete(c.subs, id)
			close(s.ch)
		}
		c.mu.Unlock()
	}
}

// emit fans a CacheEvent to all matching subscribers. Must be called with c.mu
// NOT held (takes RLock internally). Non-blocking: a full subscriber buffer
// drops the event; agents re-snapshot on reconnect.
func (c *Cache) emit(ev CacheEvent, nodeID string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, s := range c.subs {
		if s.nodeID != "" && s.nodeID != nodeID {
			continue
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

// CreateServer writes to the store and adds the server to the in-memory cache.
func (c *Cache) CreateServer(ctx context.Context, s store.Server) (store.Server, error) {
	defer c.lockID(s.ID)() // commit order = cache order (lockID)
	created, err := c.st.CreateServer(ctx, s)
	if err != nil {
		return store.Server{}, err
	}
	b := fromStore(created)
	c.mu.Lock()
	c.putLocked(b)
	c.mu.Unlock()
	// With its state: the node has never held this id (CacheEvent.SpecOnly).
	c.emit(CacheEvent{Kind: "put", ID: b.ID, Backend: b}, b.NodeID)
	return created, nil
}

// DeleteServer removes from the store and evicts from the in-memory cache.
//
// A deleted member is a detach the owner never called — store.DeleteServer
// bumps its network's config_changed_at for exactly that reason — so its
// network's proxies need their composition repushed here too (whole-branch
// review C4). The network is read BEFORE the delete: afterwards there is no
// row left to name it.
func (c *Cache) DeleteServer(ctx context.Context, id string) error {
	networkID := ""
	if row, err := c.st.GetServer(ctx, id); err == nil {
		networkID = row.NetworkID
	} else {
		log.Printf("registry: read %s before delete (proxy repush may be skipped): %v", id, err)
	}
	if _, err := c.st.DeleteServer(ctx, id); err != nil {
		return err
	}
	c.Remove(id)
	c.repushNetworkProxies(ctx, networkID)
	return nil
}

// Remove evicts id's index entries (byID, byHost, and any alias keys) and
// emits a "remove" event. Cache-only counterpart to put — the caller is
// responsible for any store-side deletion (see DeleteServer, which writes
// through to the store first, then delegates here).
func (c *Cache) Remove(id string) {
	var old Backend
	var found bool
	c.mu.Lock()
	if b, ok := c.byID[id]; ok {
		old = *b
		found = true
		delete(c.byHost, hostKey(b.Hostname))
		for _, a := range b.Aliases {
			delete(c.byHost, hostKey(a))
		}
		delete(c.byID, id)
	}
	c.mu.Unlock()
	// A deleted server has no DB row left to catch up — drop any pending
	// needs-persist flag so the set doesn't keep an entry for the process
	// lifetime (same reasoning as internal/memwatch/memwatch.go:157-163
	// dropping tracked state for servers no longer running).
	c.markNeedsPersist(id, false)
	if found {
		c.emit(CacheEvent{Kind: "remove", ID: id, Backend: old}, old.NodeID)
	}
}

// ListServers delegates to the store (source of truth).
func (c *Cache) ListServers(ctx context.Context) ([]store.Server, error) {
	return c.st.ListServers(ctx)
}

// ListServersByAccount delegates to the store, returning only the given
// account's servers. Used by the account-scoped ListServers RPC.
func (c *Cache) ListServersByAccount(ctx context.Context, accountID string) ([]store.Server, error) {
	return c.st.ListServersByAccount(ctx, accountID)
}

// GetServer returns the full store row for id (used by the API layer). It reads
// through to the store's point query (WHERE id=$1) — ownServer calls this on every
// server-scoped RPC, so a full-list scan here would be O(servers) per request (#6).
func (c *Cache) GetServer(ctx context.Context, id string) (store.Server, bool) {
	r, err := c.st.GetServer(ctx, id)
	if err != nil {
		return store.Server{}, false
	}
	return r, true
}

// AddServerPort delegates to the store and re-emits the server's spec so remote
// agents (WatchServers) pick up the new port without waiting for a restart —
// closing the stop→add-port→join-wake staleness gap on DB-less agents.
func (c *Cache) AddServerPort(ctx context.Context, p store.ServerPort) error {
	if err := c.st.AddServerPort(ctx, p); err != nil {
		return err
	}
	c.repushSpec(ctx, p.ServerID)
	return nil
}

// DeleteServerPort delegates to the store and re-emits the server's spec (mirror
// of AddServerPort) so remote agents drop the removed binding promptly.
func (c *Cache) DeleteServerPort(ctx context.Context, id string, slot int) (int64, error) {
	n, err := c.st.DeleteServerPort(ctx, id, slot)
	if err != nil {
		return n, err
	}
	c.repushSpec(ctx, id)
	return n, nil
}

// repushSpec re-reads the server and emits a spec-only "put" cache event so
// WatchServers subscribers receive the freshly-hydrated spec (ports+mods) and
// no state (CacheEvent.SpecOnly: every caller pushes a server its node already
// holds, and the node's own state is the fresher one).
//
// The spec comes from the row; the cached State stays the cache's. SetState
// updates the cache before its store write and keeps it when that write fails
// (the anti-oversell reasoning there), so a repush that also copied the row's
// state back — one landing in that window, or any time before the retry
// lands — would drop a starting server's reservation from capacity
// accounting.
//
// Every other Backend field IS replaced with the row, read before c.mu is
// taken. The read and the put hold id's stripe (lockID), so no write-through
// that takes the stripe — the plan, RAM, properties, MOTD and webhook setters,
// the quota sweep, wake-on-join, the address — can land between them and be
// reverted in the cache (2026-09-23 review of B08, M1). Writes that do not
// take it still can: SetServerNode's flip, the rename and the network
// re-keys. Callers whose change altered nothing on Backend use
// ResendServerSpecs instead, which reads nothing; the mods rail does
// (internal/api). Ports and the network fan-out still come through here.
func (c *Cache) repushSpec(ctx context.Context, id string) {
	defer c.lockID(id)() // commit order = cache order (lockID)
	srv, err := c.st.GetServer(ctx, id)
	if err != nil {
		log.Printf("registry: repush spec %s: %v", id, err)
		return
	}
	b := fromStore(srv)
	c.mu.Lock()
	if cur, ok := c.byID[id]; ok {
		b.State = cur.State
	}
	c.putLocked(b)
	c.mu.Unlock()
	c.emit(CacheEvent{Kind: "put", ID: b.ID, Backend: b, SpecOnly: true}, b.NodeID)
}

// repushNetworkProxies re-emits the spec of every proxy of networkID.
//
// Required of EVERY mutation that moves server_networks.config_changed_at
// (whole-branch review C4). A network's member composition is carried in the
// PROXY's spec and nowhere else, so repushing only the server whose row
// changed leaves the proxy holding the pre-change composition — while the
// bumped config_changed_at makes the panel tell the owner to restart that
// very proxy. They restart, the agent renders from the stale list, and the
// panel then shows desired and applied as reconciled. Only SetNetworkAuthMode
// (internal/api, via ListNetworkServers) got this right before.
//
// Every proxy of the network, not just the one on the changed server's node:
// per-node scoping would be the tighter answer for an attach/detach/rename,
// but the render is idempotent (a proxy whose composition did not change
// compares equal to disk and writes nothing), and a proxy that has since
// moved nodes — a case the design's own §4.2b records as reachable through
// fleet drain — would be the one missed by the tighter rule.
//
// Best-effort, like repushSpec: a lookup failure logs and moves on rather
// than failing a mutation that has already committed.
//
// ONE recorded exception (go-fix round 2, N7), so the next reader does not
// waste a search looking for a single funnel that does not exist:
// api.AttachProxy moves config_changed_at (store.AddProxyToNetwork calls
// TouchNetworkConfigChanged in the same transaction) and does its own repush
// via Cache.RepushServerSpecs instead of coming through here.
//
// Why it is exempt rather than sloppy: the set this function would repush —
// every proxy of the network — is not the set that mutation needs. A proxy
// joining node N changes the composition of nothing except node N, whose
// BACKENDS this function does not touch at all; AttachProxy repushes those
// plus the joining proxy itself. The proxies this function would add on top
// carry per-node compositions that did not change, so their renders compare
// equal to disk and write nothing. The "proxy that moved nodes" case this
// doc's previous paragraph is built around cannot apply either: a proxy that
// had moved onto node N would make NetworkProxyForNode(net, N) non-empty, and
// proxyEligibleForNetwork refuses the attach before any of this runs.
//
// Folding it in would mean exporting a Cache method for the proxy fan-out and
// calling it ALONGSIDE the backend fan-out AttachProxy already does — two
// calls where there is one, for a set that renders to a no-op. That trade is
// recorded here rather than made silently.
func (c *Cache) repushNetworkProxies(ctx context.Context, networkID string) {
	if networkID == "" {
		return
	}
	ids, err := c.st.ListNetworkProxies(ctx, networkID)
	if err != nil {
		log.Printf("registry: list proxies of network %s for repush: %v", networkID, err)
		return
	}
	for _, id := range ids {
		c.repushSpec(ctx, id)
	}
}

// ErrNetworkFlipUnverified marks the one SetServerNetwork outcome that is
// neither clean success nor clean failure — the write-through counterpart of
// ErrNodeFlipUnverified above, for the same two-call shape (task-14 review
// fix-round 1). SetServerNetwork is a store write followed by a verification
// read: when only the read fails, network_id/public_join_disabled (and, on
// detach, network_port) already ARE the new values — the write's own error
// is checked and returned separately, before this read is even attempted, so
// this sentinel by construction means "the write landed." The cache is still
// brought in line with that known intent (see emitNetworkFlip) so a repush
// eventually reaches a DB-less agent — but the caller gets no verified row
// back, and must not report this as "nothing happened": task-14's original
// DetachNetworkMove bindings did exactly that, returning before InsertAudit
// on a detach that had, in fact, already committed.
var ErrNetworkFlipUnverified = errors.New("registry: network membership written but could not be re-read")

// SetServerNetwork write-through: attaches (networkID != "") or detaches
// (networkID == "") a server to/from a network, and re-emits its spec so
// WatchServers pushes the fresh network_id/public_join_disabled to the
// owning agent immediately (task-6 fix wave I1). Without this a DB-less
// agent (eu-1, na-2) never learns about the binding until it reconnects —
// the same class of bug fixed for ports (AddServerPort/DeleteServerPort) and
// SFTP (SetServerSftp). Returns the updated row (mirrors SetServerSftp) so
// the API layer's AttachServer/DetachServer don't need a second GetServer
// round-trip.
//
// Hardened the same way SetServerNode is (task-14 review fix-round 1): a
// write that lands but whose verify-read fails is brought into the cache
// from known intent and reported as ErrNetworkFlipUnverified, never as a
// bare read error indistinguishable from "the write itself never happened."
func (c *Cache) SetServerNetwork(ctx context.Context, id, networkID string, publicJoinDisabled bool) (store.Server, error) {
	c.mu.RLock()
	var prev Backend
	prevOK := false
	if b, ok := c.byID[id]; ok {
		prev, prevOK = *b, true
	}
	c.mu.RUnlock()

	// The network being LEFT has to be read before the write: on a detach
	// (networkID == "") it is the only network whose proxies need the repush,
	// and afterwards the row no longer names it. Backend doesn't carry
	// network_id, so this is a real read, not a cache peek. A read failure
	// here is not fatal — it costs the old network's proxies their repush,
	// which is what happened on every detach before C4 anyway.
	before := ""
	if row, err := c.st.GetServer(ctx, id); err == nil {
		before = row.NetworkID
	} else {
		log.Printf("registry: read %s before network flip (proxy repush may be skipped): %v", id, err)
	}

	if err := c.st.SetServerNetwork(ctx, id, networkID, publicJoinDisabled); err != nil {
		// Pre-write: nothing changed, cache untouched.
		return store.Server{}, err
	}
	defer func() {
		// Both sides of a move between networks, deduped — store.SetServerNetwork
		// bumps config_changed_at on exactly these.
		c.repushNetworkProxies(ctx, before)
		if networkID != "" && networkID != before {
			c.repushNetworkProxies(ctx, networkID)
		}
	}()
	srv, err := c.st.GetServer(ctx, id)
	if err != nil {
		// The write landed; only the verification read failed. Bring the
		// cache in line with the known intent so a repush still reaches the
		// agent, and return a DISTINGUISHABLE error — see
		// ErrNetworkFlipUnverified.
		if prevOK {
			c.emitNetworkFlip(id, prev, publicJoinDisabled)
		}
		return store.Server{}, fmt.Errorf("%w: %s: %v", ErrNetworkFlipUnverified, id, err)
	}
	c.putSpec(fromStore(srv)) // spec-only: a network flip never moves the server off its node
	return srv, nil
}

// emitNetworkFlip brings the cache in line with an ALREADY-COMMITTED
// SetServerNetwork write whose verify-read failed. PublicJoinDisabled is the
// only network-facing field Backend itself carries — network_id/network_port
// are not on the hot-path struct at all; WatchServers/specForWatch re-read
// full store.Server rows fresh at push time (see specForWatch), so they will
// pick up the correct network_id/network_port on their own. Patching the one
// field Backend does carry and re-emitting "put" is what actually triggers
// that repush for a DB-less agent — mirrors emitNodeFlip's identical role
// for SetServerNode, except that the put is spec-only: unlike a node flip,
// the server stays on the node that already holds it (CacheEvent.SpecOnly).
func (c *Cache) emitNetworkFlip(id string, prev Backend, publicJoinDisabled bool) {
	moved := prev
	moved.PublicJoinDisabled = publicJoinDisabled
	c.putSpec(moved)
}

// DetachAllFromNetwork write-through: bulk-clears network_id/public_join_disabled
// for every server on networkID and repushes each affected server's spec
// (task-6 fix wave I1, mirrors SetServerNetwork above). The store now returns
// the exact set of affected ids (query.sql's DetachAllFromNetwork is
// `:many RETURNING id`) so this targets only the servers that actually
// changed instead of repushing every server on the node. Returns the number
// of servers detached.
func (c *Cache) DetachAllFromNetwork(ctx context.Context, networkID string) (int64, error) {
	ids, err := c.st.DetachAllFromNetwork(ctx, networkID)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		c.repushSpec(ctx, id)
	}
	return int64(len(ids)), nil
}

// DeleteNetworkCascade write-through: deletes the network (id, accountID) and
// detaches every server that was attached to it, atomically at the store
// layer (store.Store.DeleteNetworkCascade keeps the single-transaction
// semantics — see its doc for why ownership-scoped delete must run before the
// detach), then repushes each affected server's spec so DB-less agents learn
// about the cascade detach without waiting for a reconnect (task-6 fix wave
// I1). Returns the number of network rows deleted (0 = not found or not
// owned by accountID; nothing is detached or repushed in that case).
func (c *Cache) DeleteNetworkCascade(ctx context.Context, id, accountID string) (int64, error) {
	n, ids, err := c.st.DeleteNetworkCascade(ctx, id, accountID)
	if err != nil {
		return 0, err
	}
	for _, sid := range ids {
		c.repushSpec(ctx, sid)
	}
	return n, nil
}

// NetworkProxyForNode resolves which proxy of networkID serves nodeID
// (multi-region networks, Task 5): a pure read-through to the store, no
// caching. Replaces ProxyServerIDForNetwork's single-anchor lookup — with
// one proxy per node, a backend's proxy is derived from (networkID,
// nodeID), not from networkID alone. Callers: the WatchServers spec-push
// path (clustersvc/controlserver.go's specForWatch) and the control node's
// own resolveID enrichment (cmd/controlplane/main.go's enrichBackend, one
// lookup per network-port join) — both must scope the lookup to the
// resolved backend's own node. Neither is tick-hot, and node→proxy
// membership changes only on network administration (AddProxyToNetwork),
// so a cache isn't worth its invalidation cost.
func (c *Cache) NetworkProxyForNode(ctx context.Context, networkID, nodeID string) (string, error) {
	return c.st.NetworkProxyForNode(ctx, networkID, nodeID)
}

// BackendsOnNode is a pure read-through to the store, no caching — same
// technique as NetworkProxyForNode above (node→backend membership only
// changes on network administration, not tick-hot). Used by clustersvc's
// WatchServers spec push (specForWatch) to fill a VELOCITY proxy's
// NetworkMembers with the backends on its own node (network-config-ownership
// Task 3).
func (c *Cache) BackendsOnNode(ctx context.Context, networkID, nodeID string) ([]string, error) {
	return c.st.BackendsOnNode(ctx, networkID, nodeID)
}

// NetworkAuthMode is a pure read-through to the store, no caching — same
// technique as NetworkProxyForNode/BackendsOnNode above
// (network-config-ownership Task 6 addendum §3.1). Its only caller is
// clustersvc's WatchServers spec push (specForWatch, via the ServerSource
// interface this Cache also implements), which calls it on EVERY push so a
// control-plane restart never leaves a spec stuck on a stale in-memory mode.
func (c *Cache) NetworkAuthMode(ctx context.Context, networkID string) (string, error) {
	return c.st.NetworkAuthMode(ctx, networkID)
}

// AttachServerToNetwork write-through: allocates id the lowest free
// node-local Velocity edge port in [portFrom,portTo] and attaches it to
// networkID (task-3, ADR-0050 phase 1b port-routing, migration 0054),
// mirroring AddServerPort's write-through pattern — store call, then
// repushSpec (which itself re-reads the row and put(fromStore(...))s it) so
// a DB-less agent (eu-1, na-2) learns the allocated port without waiting for
// a reconnect. Returns the allocated port; the caller (API layer's
// AttachServer) re-reads the full row via GetServer to build its response,
// same as AddServerPort's callers do. On store.ErrNetworkPortsExhausted
// nothing was written, so nothing is repushed.
func (c *Cache) AttachServerToNetwork(ctx context.Context, id, networkID string, private bool, portFrom, portTo int) (int, error) {
	port, err := c.st.AttachServerToNetwork(ctx, id, networkID, private, portFrom, portTo)
	if err != nil {
		return 0, err
	}
	c.repushSpec(ctx, id)
	// The new member's entry lives in the PROXY's [servers] block, not in its
	// own spec — see repushNetworkProxies (whole-branch review C4).
	c.repushNetworkProxies(ctx, networkID)
	return port, nil
}

// RepushServerSpecs re-emits a fresh "put" cache event for each listed
// server id (task 8, multi-region networks): unlike every other write-through
// method above, which repushes only the single row it just wrote, this is
// for a NODE-level change that affects OTHER servers' specs indirectly — a
// network's proxy composition changing on a node. AttachProxy (internal/api)
// calls this for BackendsOnNode(networkID, nodeID) after adding a proxy,
// since those backends' own rows didn't change but the proxy id (and
// forwarding.secret) their spec should carry now has. Best-effort per id,
// same as repushSpec: a vanished row logs and moves on rather than aborting
// the whole batch.
func (c *Cache) RepushServerSpecs(ctx context.Context, ids []string) {
	for _, id := range ids {
		c.repushSpec(ctx, id)
	}
}

// ResendServerSpecs re-sends each listed server's spec to the node that owns
// it, for a change that altered nothing on Backend — a mods add or remove
// (internal/api): the mods list is in the spec, and WatchServers reads the
// whole spec from the store when it sends a "put" (clustersvc toSliceEvent).
// Unlike RepushServerSpecs it reads no row and writes nothing into the cache,
// so it cannot revert a NodeID, Plan or QuotaExceeded that a write-through
// (SetServerNode, SetServerPlan, the quota sweep) landed while a row read was
// in flight. The event is SpecOnly: it carries no state for the node to
// apply, so it cannot roll back a state the node reached ahead of the
// control plane either. An id the cache does not hold is skipped.
func (c *Cache) ResendServerSpecs(ids []string) {
	for _, id := range ids {
		c.mu.RLock()
		b, ok := c.byID[id]
		var snap Backend
		if ok {
			snap = *b
		}
		c.mu.RUnlock()
		if !ok {
			log.Printf("registry: resend spec %s: not in cache", id)
			continue
		}
		c.emit(CacheEvent{Kind: "put", ID: id, Backend: snap, SpecOnly: true}, snap.NodeID)
	}
}

// CountServerPorts delegates to the store (extra-ports feature).
func (c *Cache) CountServerPorts(ctx context.Context, id string) (int64, error) {
	return c.st.CountServerPorts(ctx, id)
}

// ListServerPorts delegates to the store (extra-ports feature).
func (c *Cache) ListServerPorts(ctx context.Context, id string) ([]store.ServerPort, error) {
	return c.st.ListServerPorts(ctx, id)
}
