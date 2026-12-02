// Package clustersvc implements the NodeService gRPC server and the in-memory
// DB-less server registry used by the agent's controller.
package clustersvc

import (
	"log"
	"strconv"
	"sync"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/protocol"
	"mchost/internal/store"
)

// entry holds the full store.Server spec plus the runtime state, keyed by ID.
type entry struct {
	spec  store.Server
	state lifecycle.State
	addr  string
}

// AgentStore is a DB-less, in-memory server registry for the agent's controller.
// It holds full store.Server specs (received via NodeService RPCs) and per-server
// runtime state. Thread-safe.
//
// It implements lifecycle.ServerStore and the cpuSummer optional interface.
type AgentStore struct {
	mu     sync.RWMutex
	byID   map[string]*entry
	byHost map[string]*entry

	// renamedAway tombstones ids a rename moved off this node's store
	// (ADR-0083): a PUT for one is ignored until REMOVE(id) arrives — the
	// control plane's signal that it committed — or the rename is reversed.
	renamedAway map[string]string // old id -> new id

	// freeze holds the ids a rename left unconfirmed on this node (see
	// RenameFreeze). Its own mutex: it is read from the lifecycle gates,
	// never under a.mu.
	freeze RenameFreeze
}

// RenameFrozen reports whether a rename left id frozen on this node. The
// agent wires it as its lifecycle ControllerConfig.Moving, so the reconciler
// and every wake path leave a frozen id alone.
func (a *AgentStore) RenameFrozen(id string) bool { return a.freeze.Frozen(id) }

// FreezeRename freezes both ids of a rename whose outcome on this node is
// unconfirmed, as a pair. UnfreezeRename runs when a rename of oldID -> newID
// ends clean: it lifts every pair either id was frozen in (Task 16b item 6).
func (a *AgentStore) FreezeRename(oldID, newID string)   { a.freeze.Freeze(oldID, newID) }
func (a *AgentStore) UnfreezeRename(oldID, newID string) { a.freeze.Lift(oldID, newID) }

// NewAgentStore creates an empty AgentStore.
func NewAgentStore() *AgentStore {
	return &AgentStore{
		byID:        make(map[string]*entry),
		byHost:      make(map[string]*entry),
		renamedAway: make(map[string]string),
	}
}

// Put upserts the full server spec. If the server already exists, its runtime
// State and the addr this agent bound (see SetAddr) are preserved; otherwise
// the new entry starts at StateHibernated with the spec's addr.
//
// created reports that this call inserted the entry: false when the id was
// already held (the spec was updated) and when the spec was ignored as renamed
// away. A caller that has a state to go with the spec applies it only when
// created — for an id this node holds, its own runtime state is the fresher
// copy (see cmd/controlplane applyWatchEvent).
func (a *AgentStore) Put(srv store.Server) (created bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, gone := a.renamedAway[srv.ID]; gone {
		log.Printf("agentstore: ignoring spec for %s — renamed away (ADR-0083); REMOVE(%s) lifts this", srv.ID, srv.ID)
		return false
	}
	// A PUT for srv.ID proves the control plane has this id live in its own
	// cache — which, for a rename, only happens after it committed the
	// rename and re-keyed that cache. That is the same proof Remove(oldID)
	// carries, and it must lift any tombstone that points AT srv.ID the same
	// way: registry.Cache.emit drops events on a full subscriber channel, so
	// the REMOVE(oldID) signal this normally rides on can be lost, and
	// without this the tombstone on oldID would then never lift (task-13
	// controller ruling 3).
	for old, target := range a.renamedAway {
		if target == srv.ID {
			delete(a.renamedAway, old)
		}
	}
	if e, ok := a.byID[srv.ID]; ok {
		// Drop every host key the PREVIOUS spec owned (primary + aliases) before
		// re-indexing: a renamed primary or a retired alias must stop resolving.
		a.unindexHostsLocked(e.spec)
		// preserve existing runtime state
		// The addr this agent bound wins over the spec's: the control node only
		// echoes back the port an agent reported, so a re-sent spec can lag a
		// re-provision. Keeping it in e.spec too means EnsureCurrent (reads Spec)
		// builds the container on the same port the readiness probe (reads Get)
		// dials. Only SetAddr moves it.
		if e.addr != "" {
			srv.Addr = e.addr
		}
		e.spec = srv
		a.indexHostsLocked(srv, e)
		return false
	}
	e := &entry{spec: srv, state: lifecycle.StateHibernated}
	a.byID[srv.ID] = e
	a.indexHostsLocked(srv, e)
	return true
}

// hostKey normalizes a hostname into the key used by byHost. Same reason as
// registry.hostKey on the control side: DNS is case-insensitive and the client
// sends the handshake hostname exactly as typed; and an SRV join sends it with
// a trailing dot (wake-02). Both are protocol.RoutingHost, the routing key the
// edge and the front-proxy look up by as well.
func hostKey(h string) string { return protocol.RoutingHost(h) }

// indexHostsLocked registers the primary hostname AND every alias, so a player
// arriving by either address resolves to the same server. The agent is DB-less
// and resolves purely from the spec, so aliases that never reach it here simply
// do not exist for players on this node (region-less hostnames, ADR-0046;
// 2026-07-16 incident). Caller must hold a.mu.
func (a *AgentStore) indexHostsLocked(srv store.Server, e *entry) {
	if srv.Hostname != "" {
		a.byHost[hostKey(srv.Hostname)] = e
	}
	for _, alias := range srv.HostnameAliases {
		if alias != "" && alias != srv.Hostname {
			a.byHost[hostKey(alias)] = e
		}
	}
}

// unindexHostsLocked removes every byHost key owned by srv. Caller must hold a.mu.
func (a *AgentStore) unindexHostsLocked(srv store.Server) {
	delete(a.byHost, hostKey(srv.Hostname))
	for _, alias := range srv.HostnameAliases {
		delete(a.byHost, hostKey(alias))
	}
}

// Get returns a lifecycle.ServerRecord for the given id. Satisfies lifecycle.ServerStore.
func (a *AgentStore) Get(id string) (lifecycle.ServerRecord, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	e, ok := a.byID[id]
	if !ok {
		return lifecycle.ServerRecord{}, false
	}
	s := e.spec
	addr := e.addr
	if addr == "" {
		addr = s.Addr
	}
	return lifecycle.ServerRecord{
		ID:                 s.ID,
		NodeID:             s.NodeID,
		Container:          s.Container,
		Addr:               addr,
		State:              e.state,
		RamMB:              s.RamMB,
		Baked:              s.BakedAt != nil,
		Modded:             moddedServer(s),
		Type:               s.Type,
		Version:            s.Version,
		Plan:               s.Plan,
		AlertWebhookURL:    s.AlertWebhookURL,
		AccountID:          s.AccountID,
		QuotaExceeded:      s.QuotaExceeded,
		IdleTimeoutMinutes: s.IdleTimeoutMinutes,
	}, true
}

// List returns a snapshot of all server records, with the same fields as Get.
// The caller receives a copy; mutations to the returned slice do not affect the store.
func (a *AgentStore) List() []lifecycle.ServerRecord {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]lifecycle.ServerRecord, 0, len(a.byID))
	for _, e := range a.byID {
		s := e.spec
		addr := e.addr
		if addr == "" {
			addr = s.Addr
		}
		out = append(out, lifecycle.ServerRecord{
			ID:                 s.ID,
			NodeID:             s.NodeID,
			Container:          s.Container,
			Addr:               addr,
			State:              e.state,
			RamMB:              s.RamMB,
			Baked:              s.BakedAt != nil,
			Modded:             moddedServer(s),
			Type:               s.Type,
			Version:            s.Version,
			Plan:               s.Plan,
			AlertWebhookURL:    s.AlertWebhookURL,
			AccountID:          s.AccountID,
			QuotaExceeded:      s.QuotaExceeded,
			IdleTimeoutMinutes: s.IdleTimeoutMinutes,
		})
	}
	return out
}

// SetState changes the runtime state for a server. Satisfies lifecycle.ServerStore.
// Any transition to running bakes the server locally (mirrors the control
// node's SQL COALESCE(baked_at, now()) and the registry cache): without the
// local flip the bake loop could re-pick an already-baked server until the
// next WatchServers sync delivers the refreshed BakedAt.
func (a *AgentStore) SetState(id string, s lifecycle.State) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e, ok := a.byID[id]; ok {
		e.state = s
		if s == lifecycle.StateRunning && e.spec.BakedAt == nil {
			now := time.Now()
			e.spec.BakedAt = &now
		}
	}
}

// SetAddr records the addr this agent bound for a server, in both the runtime
// addr and the spec's Addr. It is the only way the addr moves once set: a later
// Put keeps it (a re-sent spec carries the control node's possibly stale copy).
func (a *AgentStore) SetAddr(id, addr string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e, ok := a.byID[id]; ok {
		e.addr = addr
		e.spec.Addr = addr
	}
}

// Spec returns the full store.Server spec for id.
func (a *AgentStore) Spec(id string) (store.Server, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	e, ok := a.byID[id]
	if !ok {
		return store.Server{}, false
	}
	return e.spec, true
}

// Remove deletes the entry for id. It also lifts any renamedAway tombstone
// on id: the control plane sends REMOVE(old) only once it has committed the
// rename to its own store, so from that point a PUT for id is a legitimate
// new/reused server, not a stale snapshot racing the rekey. For the same
// reason it lifts a rename freeze on id — and on the id it was frozen
// together with (RenameFreeze is pair-scoped, Task 16b item 6).
func (a *AgentStore) Remove(id string) {
	a.freeze.Lift(id)
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.renamedAway, id)
	if e, ok := a.byID[id]; ok {
		a.unindexHostsLocked(e.spec)
		delete(a.byID, id)
	}
}

// Rekey moves oldID's entry — spec, runtime state and runtime addr — to
// newID, updating the spec's ID and Container. The runtime addr is the whole
// point: a fresh addr means a fresh game port, and every extra port
// (Bedrock, voice) derives from it. Hostnames are left as they were; the
// control plane's PUT after its commit brings the new ones.
//
// Three cases (fix round 1, I3 — reviewer-confirmed probe: the first two used
// to plant a tombstone nothing would ever lift):
//
//  1. Idempotent (oldID absent, newID already present): an earlier call
//     already moved oldID's entry to newID. Nothing left to move, and
//     renamedAway is left UNTOUCHED — a late/retried RPC for an
//     already-committed rename must never plant a FRESH tombstone on oldID,
//     because the control plane already sent its one REMOVE(oldID) and
//     lifted the first one; nothing will ever send a second.
//  2. Reverse (renamedAway[newID] == oldID before moving): this call undoes
//     an earlier Rekey(newID, oldID) — oldID was only ever a temporary name.
//     The entry moves back to newID and the stale newID->oldID tombstone is
//     lifted, but oldID is NOT tombstoned: the rename was undone, not
//     committed, so the control plane will never send REMOVE(oldID) to lift
//     one.
//  3. Genuine forward (anything else): as before — tombstone oldID pointing
//     at newID, and lift any (unrelated) leftover tombstone on newID.
//
// Known limitation (fix round 2, N3): case 2 decides "this is an undo" from
// LOCAL state alone (renamedAway), with no way to ask the control plane
// whether the forward it's undoing ever actually committed there. If all
// three of these land — the control plane's REMOVE(a) for a committed a->b
// is dropped, its PUT(b) is also dropped (so this node's own committed a->b
// never gets independently reconfirmed either), and a LATER Rekey(b, a)
// (undoing that same rename) then runs and commits — no tombstone is
// planted on b, and a stale snapshot PUT(b) arriving afterward would be
// accepted as a legitimate live entry instead of being refused as stale.
// Three independent drops/races have to coincide for this to matter;
// accepted as a known gap rather than fixed here — see ADR-0083.
//
// Refuses and changes nothing when BOTH oldID and newID already name live
// entries: that is not a rename in progress, and moving oldID's entry onto
// newID would silently clobber whatever is already there under newID.
// Reports true when the entry is at newID afterwards, false otherwise.
func (a *AgentStore) Rekey(oldID, newID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, ok := a.byID[oldID]
	if !ok {
		if _, done := a.byID[newID]; done {
			// Case 1: idempotent, nothing to move, nothing to tombstone.
			return true
		}
		return false
	}
	if _, conflict := a.byID[newID]; conflict {
		// Both ids are live: refuse rather than overwrite newID's entry.
		return false
	}
	delete(a.byID, oldID)
	e.spec.ID = newID
	e.spec.Container = "mc_" + newID
	a.byID[newID] = e
	if a.renamedAway[newID] != oldID {
		// Case 3: genuine forward — tombstone oldID.
		a.renamedAway[oldID] = newID
	}
	// Cases 2 and 3 both lift newID's own (stale, or now-superseded) entry:
	// case 2 clears the tombstone this call is reversing; case 3 clears any
	// unrelated leftover so a live newID is never shadowed by one.
	delete(a.renamedAway, newID)
	return true
}

// RunningAllocationForNode returns the count and summed RAM (MB) of active
// (non-hibernated, non-install-failed) servers. If nodeID is "", all nodes are
// counted. Satisfies lifecycle.ServerStore.
func (a *AgentStore) RunningAllocationForNode(nodeID string) (count int, ramMB int) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, e := range a.byID {
		if nodeID != "" && e.spec.NodeID != nodeID {
			continue
		}
		if isActive(e.state) {
			count++
			ramMB += e.spec.RamMB
		}
	}
	return
}

// RunningAllocation returns count and summed RAM of active servers across all
// nodes. Delegates to RunningAllocationForNode(""). Satisfies lifecycle.ServerStore.
func (a *AgentStore) RunningAllocation() (int, int) {
	return a.RunningAllocationForNode("")
}

// RunningCPUsForNode sums the guaranteed CPUs of active servers on nodeID using
// cpusForRAM to map each server's RAM to its tier quota. nodeID == "" means all
// nodes. Satisfies the cpuSummer interface.
func (a *AgentStore) RunningCPUsForNode(nodeID string, cpusForRAM func(ramMB int) float64) float64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var sum float64
	for _, e := range a.byID {
		if nodeID != "" && e.spec.NodeID != nodeID {
			continue
		}
		if isActive(e.state) {
			sum += cpusForRAM(e.spec.RamMB)
		}
	}
	return sum
}

// RunningCPUs sums the guaranteed CPUs of active servers across all nodes.
// Delegates to RunningCPUsForNode("", f). Satisfies the cpuSummer interface.
func (a *AgentStore) RunningCPUs(f func(int) float64) float64 {
	return a.RunningCPUsForNode("", f)
}

// RunningCPUsForNodePlan is RunningCPUsForNode scoped to a single plan tier:
// free=true sums only free-plan servers, free=false sums every other plan
// (paid). Mirrors registry.Cache's method of the same name — required so the
// agent's controller (which uses AgentStore, not registry.Cache) also gets the
// free-pool moat's separate CPU accounting (spec §5a) instead of silently
// falling back to the legacy count×CpusPerServer path when this method is
// missing from the cpuSummer interface.
func (a *AgentStore) RunningCPUsForNodePlan(nodeID string, free bool, cpusForRAM func(ramMB int) float64) float64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var sum float64
	for _, e := range a.byID {
		if nodeID != "" && e.spec.NodeID != nodeID {
			continue
		}
		if (e.spec.Plan == "free") != free {
			continue
		}
		if isActive(e.state) {
			sum += cpusForRAM(e.spec.RamMB)
		}
	}
	return sum
}

// UsedPorts returns all host ports extracted from stored server addrs (non-empty).
// The NodeServer passes this to the Provisioner so port allocation avoids
// already-assigned ports.
func (a *AgentStore) UsedPorts() []int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]int, 0, len(a.byID))
	for _, e := range a.byID {
		addr := e.addr
		if addr == "" {
			addr = e.spec.Addr
		}
		if port := portFromAddr(addr); port > 0 {
			out = append(out, port)
		}
	}
	return out
}

// maxPlayersFromProps parses the "max-players" server property, defaulting to 20.
// Mirrors registry.maxPlayersFromProps.
func maxPlayersFromProps(props map[string]string) int {
	if v, ok := props["max-players"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 20
}

// ResolveByHost maps a join hostname to a server id + its sleeping-ping fields.
func (a *AgentStore) ResolveByHost(hostname string) (id, motd string, maxPlayers int, ok bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	e, found := a.byHost[hostKey(hostname)]
	if !found {
		return "", "", 0, false
	}
	if e.spec.PublicJoinDisabled {
		// private backend: answer exactly like a missing server (spec §5)
		return "", "", 0, false
	}
	return e.spec.ID, e.spec.Motd, maxPlayersFromProps(e.spec.Properties), true
}

// PortBinding is one node-local port->server_id mapping this agent currently
// holds (server-networks phase 1b, ADR-0050); a package-local mirror of
// edgesvc.PortBinding — kept separate so this low-level, DB-less registry
// package does not depend on the gRPC-facing edgesvc package. The
// cmd/controlplane agent-side EdgeService adapter converts between the two.
type PortBinding struct {
	Port     int
	ServerID string
	// Public = bind this port on 0.0.0.0 (external-backend, 2026-07-21
	// design), not loopback+docker0 (network member). Default false keeps
	// every existing (network_port) binding node-local.
	Public bool
}

// ResolveByID looks up a server's sleeping-ping fields (motd/max-players) by
// id — the port-routed counterpart to ResolveByHost (server-networks phase
// 1b). Deliberately does NOT gate on PublicJoinDisabled: unlike
// ResolveByHost, which serves players typing a (possibly private) public
// hostname, ResolveByID serves the network port path, where a connection
// arriving on the server's own dedicated allocated port has already gone
// through the network's own join surface. ADR-0050 п.4 gates the hostname
// path only.
func (a *AgentStore) ResolveByID(id string) (motd string, maxPlayers int, ok bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	e, found := a.byID[id]
	if !found {
		return "", 0, false
	}
	return e.spec.Motd, maxPlayersFromProps(e.spec.Properties), true
}

// NetworkPortBindings returns every node-local port->server_id mapping this
// agent currently holds: every spec with an allocated network_port (>0),
// regardless of runtime state — the edge must keep listening on the port
// even while the backend is hibernated so a join on it can wake the server
// (server-networks phase 1b, ADR-0050). It also emits every spec with an
// allocated external_backend_port (>0), marked Public — an external proxy on
// another host dials this one on 0.0.0.0, unlike the network_port bindings
// above which stay loopback+docker0 (external-backend design, 2026-07-21).
func (a *AgentStore) NetworkPortBindings() []PortBinding {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := []PortBinding{}
	for _, e := range a.byID {
		if e.spec.NetworkPort > 0 {
			out = append(out, PortBinding{Port: e.spec.NetworkPort, ServerID: e.spec.ID})
		}
		if e.spec.ExternalBackendPort > 0 {
			out = append(out, PortBinding{Port: e.spec.ExternalBackendPort, ServerID: e.spec.ID, Public: true})
		}
	}
	return out
}

// isActive mirrors registry.Cache's active-state filter:
// active == not hibernated AND not install_failed AND not start_failed.
func isActive(s lifecycle.State) bool {
	return s != lifecycle.StateHibernated && s != lifecycle.StateInstallFailed && s != lifecycle.StateStartFailed
}

// moddedServer derives the Modded flag from a store row (same logic as registry).
func moddedServer(s store.Server) bool {
	return s.ModpackPlatform != "" || s.Type == "FORGE" || s.Type == "NEOFORGE" || s.Type == "FABRIC"
}

// portFromAddr parses the host port from an "host:port" addr string.
func portFromAddr(addr string) int {
	if addr == "" {
		return 0
	}
	i := len(addr) - 1
	for i >= 0 && addr[i] != ':' {
		i--
	}
	if i < 0 {
		return 0
	}
	n := 0
	for _, c := range addr[i+1:] {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}
