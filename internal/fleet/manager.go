package fleet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"mchost/internal/store"
)

var (
	// ErrProvisionInFlight means a provision for this region is already running
	// (one-in-flight-per-region dedup).
	ErrProvisionInFlight = errors.New("fleet: provision already in flight for region")
	// ErrBudgetExceeded means adding this node would push the burst fleet's
	// monthly run-rate over the configured cap.
	ErrBudgetExceeded = errors.New("fleet: monthly budget cap would be exceeded")
)

const hoursPerMonth = 730

// FleetStore is the store subset the manager uses.
type FleetStore interface {
	IssueJoinToken(ctx context.Context, tokenHash, nodeID string, expiresAt time.Time) error
	UpsertNode(ctx context.Context, n store.Node) error
	GetNode(ctx context.Context, id string) (store.Node, error)
	SetNodeState(ctx context.Context, id, state string) error
	ListNodes(ctx context.Context) ([]store.Node, error)
	InsertFleetEvent(ctx context.Context, ev store.FleetEvent) (int64, error)
	EndFleetEvent(ctx context.Context, id int64, endedAt time.Time, costMicros int64) error
	// SetServerNode переселяет сервер write-through (registry.Cache.SetServerNode),
	// а НЕ сырым апдейтом БД: маршрутизация и рассылка спеков читают ноду из кэша.
	SetServerNode(ctx context.Context, serverID, nodeID string) error
	ListServersByNode(ctx context.Context, nodeID string) ([]store.Server, error)
	// DetachNetworkMember clears a network member's membership
	// (network_id/public_join_disabled/network_port all cleared) and audits
	// the detach, so an owner can see why their backend left a network
	// (task 14). MUST be called before SetServerNode reassigns a network
	// member — see Drain's call site for why: network_port lives on a
	// (node_id, network_port) unique index since task 11, so a still-attached
	// member's port can collide with a backend that already exists on the
	// target node, and the network's node-local proxy never follows a node
	// move anyway. accountID/networkID/toNode are for the audit trail only —
	// callers already have them off the listed server row, so this never
	// needs a second read.
	DetachNetworkMember(ctx context.Context, serverID, accountID, networkID, toNode string) error
}

// Transferer moves a server's world from one node to another (node-to-node,
// via cluster streaming — F5b). The source node must still be reachable.
type Transferer interface {
	Transfer(ctx context.Context, serverID, fromNode, toNode string) error
}

// Hibernator stops a running server so its world is flushed before transfer.
type Hibernator interface {
	Hibernate(ctx context.Context, serverID string) error
}

// CapacityChecker reports whether a node can host a server of the given RAM tier.
// It is a STATIC capacity check (total usable RAM ≥ ramMb); instantaneous
// oversell is enforced separately by wake-time admission.
type CapacityChecker interface {
	CanHost(nodeID string, ramMb int) bool
}

// ErrDrainStalled means a server could not be rehomed (no same-region target or
// a transfer failure); the node is NOT destroyed and its data is preserved.
var ErrDrainStalled = errors.New("drain stalled: could not rehome all servers")

// NodeWirer hot-wires/unwires a node into the Router (nodereg.Registry).
type NodeWirer interface {
	Add(ctx context.Context, n store.Node) error
	Remove(ctx context.Context, nodeID string) error
}

// Minter mints a single-use join token (raw for the node, hash for storage).
type Minter func() (raw, hash string, err error)

// Renderer renders the agent cloud-init for a node + its join token.
type Renderer func(nodeID, region, joinToken string) (userData string, err error)

// Liveness reports whether a node has heartbeated (clustersvc liveness).
type Liveness func(nodeID string) bool

// Demand describes what the new node is for (drives provider selection).
type Demand struct {
	RAMMb  int
	Modded bool
}

// RegionConfig maps a region to its default (and heavy-escalation) provider/spec.
type RegionConfig struct {
	Provider, ProviderRegion, Size, Image                     string
	CostPerHourMicros                                         int64
	HeavyProvider, HeavyProviderRegion, HeavySize, HeavyImage string
	HeavyCostPerHourMicros                                    int64
}

// ManagerConfig is the manager's static configuration.
type ManagerConfig struct {
	FleetTag                                   string
	TokenTTL, ProvisionTimeout, WireInterval   time.Duration
	MaxNodesPerRegion, ClusterPort, HeavyRAMMb int
	Regions                                    map[string]RegionConfig
	// F6 guardrails / autoscaler policy:
	BudgetCapMicrosMonth int64         // 0 = no budget cap
	IdleCooldown         time.Duration // scale-down: idle duration before drain
	MinLifetime          time.Duration // scale-down: min node age before drain (anti-flap)
}

// Manager provisions and reaps burst nodes.
type Manager struct {
	store     FleetStore
	providers map[string]Provider
	wirer     NodeWirer
	mint      Minter
	render    Renderer
	live      Liveness
	cfg       ManagerConfig
	now       func() time.Time
	idgen     func() string
	transfer  Transferer
	hibernate Hibernator
	capacity  CapacityChecker

	provMu    sync.Mutex
	provInFlt map[string]bool // region → provision running

	// latch is the process-wide move latch (servermove.Inflight). A drain
	// evacuates by hibernating, copying, then reassigning — and during the copy
	// the server is hibernated, therefore wakeable. Without the latch a join in
	// that window restarts it on the SOURCE node: the copy goes stale and the
	// box is destroyed at the end of the drain (audit 2026-08-27).
	latch MoveLatch
}

// MoveLatch is the subset of servermove.Inflight a drain needs. Declared here
// so fleet does not import servermove; main wires the SAME instance the movers
// and both wake gates already share — two instances would each see half the
// picture and defeat the gate.
type MoveLatch interface {
	Begin(serverID string) bool
	End(serverID string)
}

// SetMoveLatch wires the shared move latch. Wired once at startup; a Manager
// without one refuses to drain rather than copy unguarded (see Drain).
func (m *Manager) SetMoveLatch(l MoveLatch) { m.latch = l }

// New constructs a Manager.
func New(st FleetStore, providers map[string]Provider, wirer NodeWirer, mint Minter, render Renderer, live Liveness, cfg ManagerConfig, now func() time.Time, idgen func() string, transfer Transferer, hibernate Hibernator, capacity CapacityChecker) *Manager {
	return &Manager{
		store: st, providers: providers, wirer: wirer, mint: mint, render: render, live: live,
		cfg: cfg, now: now, idgen: idgen, transfer: transfer, hibernate: hibernate, capacity: capacity,
		provInFlt: map[string]bool{},
	}
}

// selectSpec picks the provider/region/size/image/cost for a demand.
func (m *Manager) selectSpec(rc RegionConfig, d Demand) (provider, region, size, image string, cost int64) {
	heavy := (d.Modded || (m.cfg.HeavyRAMMb > 0 && d.RAMMb >= m.cfg.HeavyRAMMb)) && rc.HeavyProvider != ""
	if heavy {
		return rc.HeavyProvider, rc.HeavyProviderRegion, rc.HeavySize, rc.HeavyImage, rc.HeavyCostPerHourMicros
	}
	return rc.Provider, rc.ProviderRegion, rc.Size, rc.Image, rc.CostPerHourMicros
}

// burstRunRateMicrosPerHour sums the hourly cost of all non-terminated burst
// nodes (the current burst-fleet burn rate).
func (m *Manager) burstRunRateMicrosPerHour(ctx context.Context) int64 {
	nodes, err := m.store.ListNodes(ctx)
	if err != nil {
		return 0
	}
	var rate int64
	for _, nd := range nodes {
		if nd.Role == "burst" && nd.State != "terminated" {
			rate += nd.CostPerHourMicros
		}
	}
	return rate
}

// SpendSnapshot is the fleet money picture surfaced to the admin.
type SpendSnapshot struct {
	RunRateMicrosPerHour int64
	ProjectedMonthMicros int64
	BudgetCapMicrosMonth int64
	ActiveBurstNodes     int
	TotalNodes           int
}

// SpendSnapshot computes the current burst run-rate + projected monthly cost,
// using the SAME rule as the Provision budget guard (Role=="burst" &&
// State!="terminated").
func (m *Manager) SpendSnapshot(ctx context.Context) SpendSnapshot {
	nodes, err := m.store.ListNodes(ctx)
	if err != nil {
		return SpendSnapshot{BudgetCapMicrosMonth: m.cfg.BudgetCapMicrosMonth}
	}
	var rate int64
	var burst int
	for _, nd := range nodes {
		if nd.Role == "burst" && nd.State != "terminated" {
			rate += nd.CostPerHourMicros
			burst++
		}
	}
	return SpendSnapshot{
		RunRateMicrosPerHour: rate,
		ProjectedMonthMicros: rate * hoursPerMonth,
		BudgetCapMicrosMonth: m.cfg.BudgetCapMicrosMonth,
		ActiveBurstNodes:     burst,
		TotalNodes:           len(nodes),
	}
}

// countBurst returns the number of non-terminated burst nodes in a region.
func (m *Manager) countBurst(ctx context.Context, region string) int {
	nodes, err := m.store.ListNodes(ctx)
	if err != nil {
		return 0
	}
	n := 0
	for _, nd := range nodes {
		if nd.Region == region && nd.Role == "burst" && nd.State != "terminated" {
			n++
		}
	}
	return n
}

// Provision creates one burst node end-to-end and returns its node id. It
// blocks until the node is active or the provision fails (on failure the cloud
// instance is destroyed and the node row is marked terminated).
func (m *Manager) Provision(ctx context.Context, region string, d Demand) (string, error) {
	rc, ok := m.cfg.Regions[region]
	if !ok {
		return "", fmt.Errorf("fleet: no provider configured for region %q", region)
	}

	// One-in-flight-per-region dedup.
	m.provMu.Lock()
	if m.provInFlt[region] {
		m.provMu.Unlock()
		return "", ErrProvisionInFlight
	}
	m.provInFlt[region] = true
	m.provMu.Unlock()
	defer func() {
		m.provMu.Lock()
		delete(m.provInFlt, region)
		m.provMu.Unlock()
	}()

	if m.cfg.MaxNodesPerRegion > 0 && m.countBurst(ctx, region) >= m.cfg.MaxNodesPerRegion {
		return "", fmt.Errorf("fleet: region %q at max burst nodes (%d)", region, m.cfg.MaxNodesPerRegion)
	}
	provName, provRegion, size, image, cost := m.selectSpec(rc, d)
	provider, ok := m.providers[provName]
	if !ok {
		return "", fmt.Errorf("fleet: provider %q not available", provName)
	}

	// Budget guard: reject if adding this node would push the monthly run-rate over cap.
	if m.cfg.BudgetCapMicrosMonth > 0 {
		projected := (m.burstRunRateMicrosPerHour(ctx) + cost) * hoursPerMonth
		if projected > m.cfg.BudgetCapMicrosMonth {
			return "", ErrBudgetExceeded
		}
	}

	nodeID := region + "-burst-" + m.idgen()
	node := store.Node{
		ID: nodeID, Region: region, Kind: "remote", Role: "burst", State: "provisioning",
		Provider: provName, CostPerHourMicros: cost,
	}
	if err := m.store.UpsertNode(ctx, node); err != nil {
		return "", err
	}
	evID, _ := m.store.InsertFleetEvent(ctx, store.FleetEvent{
		NodeID: nodeID, Provider: provName, Region: region, Role: "burst",
		Action: "provisioned", CostPerHourMicros: cost, StartedAt: m.now(),
	})

	if err := m.runProvision(ctx, &node, provider, provRegion, size, image); err != nil {
		m.failProvision(node, provider, evID, err)
		return nodeID, err
	}
	return nodeID, nil
}

// runProvision performs the create → record → wire flow; returns an error if
// the node does not become active in time.
func (m *Manager) runProvision(ctx context.Context, node *store.Node, provider Provider, provRegion, size, image string) error {
	raw, hash, err := m.mint()
	if err != nil {
		return fmt.Errorf("mint token: %w", err)
	}
	if err := m.store.IssueJoinToken(ctx, hash, node.ID, m.now().Add(m.cfg.TokenTTL)); err != nil {
		return fmt.Errorf("issue token: %w", err)
	}
	userData, err := m.render(node.ID, node.Region, raw)
	if err != nil {
		return fmt.Errorf("render cloud-init: %w", err)
	}
	cctx := ctx
	var cancel context.CancelFunc
	if m.cfg.ProvisionTimeout > 0 {
		cctx, cancel = context.WithTimeout(ctx, m.cfg.ProvisionTimeout)
		defer cancel()
	}
	inst, err := provider.CreateNode(cctx, NodeSpec{
		Name: node.ID, Region: provRegion, Size: size, Image: image,
		UserData: userData, Tags: []string{m.cfg.FleetTag},
	})
	if err != nil {
		return fmt.Errorf("create node: %w", err)
	}
	node.InstanceID = inst.InstanceID
	node.PublicIP = inst.PublicIP
	node.Endpoint = net.JoinHostPort(inst.PublicIP, strconv.Itoa(m.cfg.ClusterPort))
	node.ProvisionedAt = m.now()
	if err := m.store.UpsertNode(ctx, *node); err != nil {
		return fmt.Errorf("record instance: %w", err)
	}
	// Wait for the agent to come online, then hot-wire it.
	if err := m.wireUp(cctx, *node); err != nil {
		return err
	}
	return m.store.SetNodeState(ctx, node.ID, "active")
}

// wireUp polls until the node has heartbeated and the registry can dial it,
// retrying until the context (provision timeout) is done.
func (m *Manager) wireUp(ctx context.Context, node store.Node) error {
	for {
		if m.live(node.ID) {
			if err := m.wirer.Add(ctx, node); err == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("node %s did not come online in time: %w", node.ID, ctx.Err())
		case <-time.After(m.cfg.WireInterval):
		}
	}
}

// failProvision tears down a failed provision: destroy the cloud instance (no
// orphan billing), unwire it from the Router (idempotent), mark the node
// terminated, and close the fleet event as bootstrap_failed. It takes the
// in-memory node so it can destroy an instance whose id was never persisted
// (e.g. the record-instance write itself failed).
func (m *Manager) failProvision(node store.Node, provider Provider, evID int64, cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if node.InstanceID != "" {
		_ = provider.DestroyNode(ctx, node.InstanceID)
	}
	_ = m.wirer.Remove(ctx, node.ID)
	_ = m.store.SetNodeState(ctx, node.ID, "terminated")
	_, _ = m.store.InsertFleetEvent(ctx, store.FleetEvent{
		NodeID: node.ID, Action: "bootstrap_failed", StartedAt: m.now(), Note: cause.Error(),
	})
	_ = m.store.EndFleetEvent(ctx, evID, m.now(), 0)
}

// ReconcileReap destroys cloud instances tagged with the fleet tag that are not
// owned by a live (non-terminated) node in the DB — orphans from a crash
// between CreateNode and the DB write, or leftovers after termination. Errors
// from one provider don't stop the others.
func (m *Manager) ReconcileReap(ctx context.Context) error {
	// Build the set of instance ids owned by a non-terminated node.
	nodes, err := m.store.ListNodes(ctx)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, n := range nodes {
		if n.InstanceID != "" && n.State != "terminated" {
			live[n.InstanceID] = true
		}
	}
	var firstErr error
	for name, provider := range m.providers {
		insts, err := provider.ListNodes(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("reap list %s: %w", name, err)
			}
			continue
		}
		for _, inst := range insts {
			if !live[inst.InstanceID] {
				_ = provider.DestroyNode(ctx, inst.InstanceID)
			}
		}
	}
	return firstErr
}

// Drain cordons a node, moves every server it hosts to another node in the same
// region, then destroys the box. If any server cannot be rehomed, it STALLS:
// the node stays (cordoned) and its data is preserved.
func (m *Manager) Drain(ctx context.Context, nodeID string) error {
	node, err := m.store.GetNode(ctx, nodeID)
	if err != nil {
		return err
	}
	if node.State == "terminated" {
		return nil
	}
	// 1. Cordon — admission stops placing here (SetNodeRegistry indexes only active).
	if err := m.store.SetNodeState(ctx, nodeID, "cordoned"); err != nil {
		return err
	}
	servers, err := m.store.ListServersByNode(ctx, nodeID)
	if err != nil {
		return m.stallDrain(ctx, nodeID, "list servers: "+err.Error())
	}
	// 2. Mark draining and evacuate each server.
	if err := m.store.SetNodeState(ctx, nodeID, "draining"); err != nil {
		return m.stallDrain(ctx, nodeID, "set draining: "+err.Error())
	}
	for _, s := range servers {
		target := m.pickTarget(ctx, node.Region, nodeID, s.RamMB)
		if target == "" {
			return m.stallDrain(ctx, nodeID, "no same-region target for "+s.ID)
		}
		// Hold the move latch for this server's whole evacuation. Both wake
		// gates consult it (lifecycle.admit on the source node,
		// clustersvc.AuthorizeWake on control), so this is what stops a player
		// from waking the server on a box whose data is being copied away and
		// which is about to be destroyed. servermove.Mover has always taken it;
		// this second evacuation path did not.
		//
		// Fail closed on a missing latch: Inflight.Begin does the same, and for
		// the same reason — an unguarded copy is the failure this prevents.
		if m.latch == nil {
			return m.stallDrain(ctx, nodeID, "no move latch wired — refusing to evacuate "+s.ID+" unguarded")
		}
		if !m.latch.Begin(s.ID) {
			return m.stallDrain(ctx, nodeID, "server "+s.ID+" is already being moved")
		}
		err := m.evacuateServer(ctx, nodeID, target, s)
		m.latch.End(s.ID)
		if err != nil {
			return m.stallDrain(ctx, nodeID, err.Error())
		}
	}
	// 3. Deregister + destroy.
	_ = m.wirer.Remove(ctx, nodeID)
	if node.InstanceID != "" {
		provider, ok := m.providers[node.Provider]
		if ok {
			_ = provider.DestroyNode(ctx, node.InstanceID)
		}
	}
	_ = m.store.SetNodeState(ctx, nodeID, "terminated")
	_, _ = m.store.InsertFleetEvent(ctx, store.FleetEvent{
		NodeID: nodeID, Provider: node.Provider, Region: node.Region, Role: node.Role,
		Action: "terminated", StartedAt: m.now(),
	})
	return nil
}

// evacuateServer moves one server off nodeID onto target: hibernate, copy the
// data, detach any network membership, then reassign. Split out of Drain so the
// move latch can wrap exactly this span — the window in which the server is
// hibernated, its data is being copied, and a join would otherwise wake it on
// the node being destroyed.
func (m *Manager) evacuateServer(ctx context.Context, nodeID, target string, s store.Server) error {
	if err := m.hibernate.Hibernate(ctx, s.ID); err != nil {
		return fmt.Errorf("hibernate %s: %w", s.ID, err)
	}
	if err := m.transfer.Transfer(ctx, s.ID, nodeID, target); err != nil {
		return fmt.Errorf("transfer %s: %w", s.ID, err)
	}
	// Detach any network membership STRICTLY before the reassignment
	// below, with nothing in between (task 14) — a server must never
	// exist, even for one write, as "new node, old network_port": since
	// task 11 that port lives on a (node_id, network_port) unique index,
	// so a still-attached member's port could collide with an existing
	// backend on target the instant SetServerNode writes the new
	// node_id, and even absent a collision the network's proxy is
	// node-local and never follows this move. Mirrors
	// servermove.Mover.Move's identical ordering for the admin-triggered
	// single-server migrate path — two independent evacuation paths, one
	// invariant.
	// VELOCITY excluded on purpose: a proxy carries network_id too (it IS
	// the network's per-node anchor — AddProxyToNetwork sets the same
	// column a backend's attach does, query.sql's NetworkProxyForNode/
	// ListNetworkProxies both filter on type='VELOCITY'), and clearing it
	// here would silently strand every backend still routed through that
	// proxy — a strictly worse outcome than the stalled-drain this task
	// is fixing for backends. internal/api's DetachServer already refuses
	// exactly this operation on a VELOCITY row for the same reason
	// ("a network's proxy is now a real per-node member"). A proxy
	// landing in a drain's server list is a separate, unresolved problem
	// (task 14 scope is the backend/network_port axis from task 11) —
	// left as pre-existing behavior, not silently "fixed" into something
	// worse.
	if s.NetworkID != "" && s.Type != "VELOCITY" {
		if err := m.store.DetachNetworkMember(ctx, s.ID, s.AccountID, s.NetworkID, target); err != nil {
			return fmt.Errorf("detach network member %s: %w", s.ID, err)
		}
	}
	if err := m.store.SetServerNode(ctx, s.ID, target); err != nil {
		return fmt.Errorf("reassign %s: %w", s.ID, err)
	}
	return nil
}

// pickTarget returns an active, routable, same-region node (other than exclude)
// that can host a server needing ramMb, or "".
func (m *Manager) pickTarget(ctx context.Context, region, exclude string, ramMb int) string {
	nodes, err := m.store.ListNodes(ctx)
	if err != nil {
		return ""
	}
	for _, n := range nodes {
		if n.Region == region && n.ID != exclude && n.State == "active" && n.PublicIP != "" {
			if m.capacity != nil && !m.capacity.CanHost(n.ID, ramMb) {
				continue
			}
			return n.ID
		}
	}
	return ""
}

// stallDrain reverts the node to cordoned (keeping it + its data) and records
// a drain_stalled event. The node is NEVER destroyed and the box is preserved.
func (m *Manager) stallDrain(ctx context.Context, nodeID, reason string) error {
	_ = m.store.SetNodeState(ctx, nodeID, "cordoned")
	_, _ = m.store.InsertFleetEvent(ctx, store.FleetEvent{
		NodeID: nodeID, Action: "drain_stalled", StartedAt: m.now(), Note: reason,
	})
	return fmt.Errorf("%w: %s", ErrDrainStalled, reason)
}
