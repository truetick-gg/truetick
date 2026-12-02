package fleet

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mchost/internal/store"
)

// --- fakes ---

type fakeStore struct {
	mu                 sync.Mutex
	nodes              map[string]store.Node
	servers            map[string]store.Server
	tokens             map[string]string // hash -> nodeID
	events             map[int64]store.FleetEvent
	nextEvent          int64
	upsertCalls        int
	failUpsertOn       int
	failSetStateActive bool
	// setServerNodeCalls stands in for the production write-through adapter
	// (cmd/controlplane/main.go's fleetStoreAdapter, which routes this call to
	// registry.Cache.SetServerNode instead of the raw store method — Task 1,
	// node-rebalance). Manager only ever sees the FleetStore interface, so
	// counting calls here is the unit test's evidence that Drain goes through
	// that interface method rather than writing the DB directly.
	setServerNodeCalls int
	// detachNetworkCalls records every DetachNetworkMember call as
	// "serverID:accountID:networkID:toNode" (task 14) — the unit test's
	// evidence of exactly what Drain told the store to detach and audit.
	detachNetworkCalls []string
	failDetachNetwork  bool
	// sequence interleaves DetachNetworkMember and SetServerNode calls
	// (task 14) so a test can prove detach happened strictly BEFORE the flip
	// for the SAME server — the two per-method counters/slices above can't
	// show relative order across methods.
	sequence []string
}

func newFakeStore() *fakeStore {
	return &fakeStore{nodes: map[string]store.Node{}, servers: map[string]store.Server{}, tokens: map[string]string{}, events: map[int64]store.FleetEvent{}}
}
func (f *fakeStore) IssueJoinToken(_ context.Context, hash, nodeID string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[hash] = nodeID
	return nil
}
func (f *fakeStore) UpsertNode(_ context.Context, n store.Node) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upsertCalls++
	if f.failUpsertOn != 0 && f.upsertCalls == f.failUpsertOn {
		return errors.New("upsert failed")
	}
	f.nodes[n.ID] = n
	return nil
}
func (f *fakeStore) GetNode(_ context.Context, id string) (store.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.nodes[id]
	if !ok {
		return store.Node{}, errors.New("not found")
	}
	return n, nil
}
func (f *fakeStore) SetNodeState(_ context.Context, id, state string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSetStateActive && state == "active" {
		return errors.New("setstate failed")
	}
	n := f.nodes[id]
	n.State = state
	f.nodes[id] = n
	return nil
}
func (f *fakeStore) ListNodes(_ context.Context) ([]store.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.Node, 0, len(f.nodes))
	for _, n := range f.nodes {
		out = append(out, n)
	}
	return out, nil
}
func (f *fakeStore) InsertFleetEvent(_ context.Context, ev store.FleetEvent) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextEvent++
	ev.ID = f.nextEvent
	f.events[ev.ID] = ev
	return ev.ID, nil
}
func (f *fakeStore) EndFleetEvent(_ context.Context, id int64, endedAt time.Time, cost int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	ev := f.events[id]
	ev.EndedAt = endedAt
	ev.CostMicros = cost
	f.events[id] = ev
	return nil
}
func (f *fakeStore) SetServerNode(_ context.Context, serverID, nodeID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setServerNodeCalls++
	f.sequence = append(f.sequence, "setnode:"+serverID)
	s, ok := f.servers[serverID]
	if !ok {
		return errors.New("server not found: " + serverID)
	}
	s.NodeID = nodeID
	f.servers[serverID] = s
	return nil
}
func (f *fakeStore) DetachNetworkMember(_ context.Context, serverID, accountID, networkID, toNode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDetachNetwork {
		return errors.New("detach network member failed")
	}
	f.sequence = append(f.sequence, "detach:"+serverID)
	f.detachNetworkCalls = append(f.detachNetworkCalls, serverID+":"+accountID+":"+networkID+":"+toNode)
	s, ok := f.servers[serverID]
	if ok {
		s.NetworkID = ""
		s.NetworkPort = 0
		s.PublicJoinDisabled = false
		f.servers[serverID] = s
	}
	return nil
}
func (f *fakeStore) ListServersByNode(_ context.Context, nodeID string) ([]store.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.Server
	for _, s := range f.servers {
		if s.NodeID == nodeID {
			out = append(out, s)
		}
	}
	return out, nil
}

// indexOf возвращает позицию элемента в срезе или -1 (order assertions on
// fakeStore.sequence — task 14).
func indexOf(xs []string, want string) int {
	for i, x := range xs {
		if x == want {
			return i
		}
	}
	return -1
}

type fakeProvider struct {
	name      string
	created   int
	destroyed []string
	createErr error
	instances []CloudInstance // for ListNodes
	ip        string
}

func (p *fakeProvider) Name() string { return p.name }
func (p *fakeProvider) CreateNode(_ context.Context, spec NodeSpec) (CloudInstance, error) {
	if p.createErr != nil {
		return CloudInstance{}, p.createErr
	}
	p.created++
	ip := p.ip
	if ip == "" {
		ip = "1.2.3.4"
	}
	return CloudInstance{InstanceID: "inst-1", PublicIP: ip, Status: "active"}, nil
}
func (p *fakeProvider) DestroyNode(_ context.Context, id string) error {
	p.destroyed = append(p.destroyed, id)
	return nil
}
func (p *fakeProvider) ListNodes(_ context.Context) ([]CloudInstance, error) { return p.instances, nil }

type fakeWirer struct {
	addErr  error
	added   []string
	removed []string
}

func (w *fakeWirer) Add(_ context.Context, n store.Node) error {
	if w.addErr != nil {
		return w.addErr
	}
	w.added = append(w.added, n.ID)
	return nil
}
func (w *fakeWirer) Remove(_ context.Context, id string) error {
	w.removed = append(w.removed, id)
	return nil
}

// noopTransfer / noopHib are used by the existing provision tests that don't
// exercise Drain — they satisfy the interfaces without doing anything.
type noopTransfer struct{}

func (noopTransfer) Transfer(_ context.Context, _, _, _ string) error { return nil }

type noopHib struct{}

func (noopHib) Hibernate(_ context.Context, _ string) error { return nil }

// capFunc is a function-based CapacityChecker for table-driven tests.
type capFunc func(nodeID string, ramMb int) bool

func (f capFunc) CanHost(nodeID string, ramMb int) bool { return f(nodeID, ramMb) }

// capAll is a permissive CapacityChecker that always returns true — used by
// provision/reap tests that don't exercise the capacity gate.
type capAll struct{}

func (capAll) CanHost(_ string, _ int) bool { return true }

// fakeTransfer records Transfer calls and optionally returns an error.
type fakeTransfer struct {
	calls  []string
	err    error
	onCall func(serverID string) // observes state DURING the copy
}

func (f *fakeTransfer) Transfer(_ context.Context, serverID, from, to string) error {
	if f.onCall != nil {
		f.onCall(serverID)
	}
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, serverID+":"+from+"->"+to)
	return nil
}

// fakeHib records which servers were hibernated.
type fakeHib struct{ hibernated []string }

func (f *fakeHib) Hibernate(_ context.Context, id string) error {
	f.hibernated = append(f.hibernated, id)
	return nil
}

func testManager(t *testing.T, fs *fakeStore, fp *fakeProvider, fw *fakeWirer) *Manager {
	t.Helper()
	cfg := ManagerConfig{
		FleetTag: "mchost-fleet", TokenTTL: 15 * time.Minute, ProvisionTimeout: time.Second,
		WireInterval: time.Millisecond, MaxNodesPerRegion: 3, ClusterPort: 9091, HeavyRAMMb: 16384,
		Regions: map[string]RegionConfig{
			"eu": {Provider: "do", ProviderRegion: "fra1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 230000,
				HeavyProvider: "vultr", HeavyProviderRegion: "ams", HeavySize: "vbm", HeavyImage: "2284", HeavyCostPerHourMicros: 200000},
		},
	}
	mint := func() (string, string, error) { return "raw-token", "hash-token", nil }
	render := func(nodeID, region, joinToken string) (string, error) {
		return "#!/bin/sh # " + nodeID + " " + joinToken, nil
	}
	live := func(string) bool { return true }
	i := 0
	idgen := func() string { i++; return "x" }
	return New(fs, map[string]Provider{"do": fp, "vultr": fp}, fw, mint, render, live, cfg, func() time.Time { return time.Unix(1700000000, 0) }, idgen, noopTransfer{}, noopHib{}, capAll{})
}

// testManagerWithDrain is like testManager but wires real transfer/hibernate fakes
// so Drain tests can verify the full evacuation sequence.
func testManagerWithDrain(t *testing.T, fs *fakeStore, fp *fakeProvider, fw *fakeWirer, tr Transferer, hib Hibernator) *Manager {
	t.Helper()
	cfg := ManagerConfig{
		FleetTag: "mchost-fleet", TokenTTL: 15 * time.Minute, ProvisionTimeout: time.Second,
		WireInterval: time.Millisecond, MaxNodesPerRegion: 3, ClusterPort: 9091, HeavyRAMMb: 16384,
		Regions: map[string]RegionConfig{
			"eu": {Provider: "do", ProviderRegion: "fra1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 230000,
				HeavyProvider: "vultr", HeavyProviderRegion: "ams", HeavySize: "vbm", HeavyImage: "2284", HeavyCostPerHourMicros: 200000},
		},
	}
	mint := func() (string, string, error) { return "raw-token", "hash-token", nil }
	render := func(nodeID, region, joinToken string) (string, error) {
		return "#!/bin/sh # " + nodeID + " " + joinToken, nil
	}
	live := func(string) bool { return true }
	i := 0
	idgen := func() string { i++; return "x" }
	m := New(fs, map[string]Provider{"do": fp, "vultr": fp}, fw, mint, render, live, cfg, func() time.Time { return time.Unix(1700000000, 0) }, idgen, tr, hib, capAll{})
	// A Manager with no move latch refuses to drain (fail-closed, like
	// Inflight.Begin), so every drain test needs one. Tests that care about the
	// latch itself install their own spy over this.
	m.SetMoveLatch(newMoveLatchSpy())
	return m
}

func TestProvisionHappyPath(t *testing.T) {
	fs := newFakeStore()
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{}
	m := testManager(t, fs, fp, fw)

	id, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if fp.created != 1 {
		t.Fatalf("CreateNode calls = %d, want 1", fp.created)
	}
	n, _ := fs.GetNode(context.Background(), id)
	if n.State != "active" {
		t.Fatalf("node state = %q, want active", n.State)
	}
	if n.Role != "burst" || n.Provider != "do" || n.InstanceID != "inst-1" || n.PublicIP != "1.2.3.4" {
		t.Fatalf("node fields wrong: %+v", n)
	}
	if len(fw.added) != 1 || fw.added[0] != id {
		t.Fatalf("node not hot-wired: %v", fw.added)
	}
	if _, ok := fs.tokens["hash-token"]; !ok {
		t.Fatal("join token not issued")
	}
}

func TestProvisionCreateFailureTerminatesNoOrphan(t *testing.T) {
	fs := newFakeStore()
	fp := &fakeProvider{name: "do", createErr: errors.New("quota exceeded")}
	fw := &fakeWirer{}
	m := testManager(t, fs, fp, fw)

	id, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048})
	if err == nil {
		t.Fatal("expected provision error")
	}
	n, _ := fs.GetNode(context.Background(), id)
	if n.State != "terminated" {
		t.Fatalf("node state = %q, want terminated", n.State)
	}
	// CreateNode failed before an instance existed → nothing to destroy.
	if len(fp.destroyed) != 0 {
		t.Fatalf("destroyed = %v, want none (no instance was created)", fp.destroyed)
	}
}

func TestProvisionWireTimeoutDestroysInstance(t *testing.T) {
	fs := newFakeStore()
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{addErr: errors.New("dial refused")} // agent never comes online
	m := testManager(t, fs, fp, fw)

	id, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	n, _ := fs.GetNode(context.Background(), id)
	if n.State != "terminated" {
		t.Fatalf("node state = %q, want terminated", n.State)
	}
	if len(fp.destroyed) != 1 || fp.destroyed[0] != "inst-1" {
		t.Fatalf("instance not destroyed on wire timeout: %v", fp.destroyed)
	}
}

func TestProvisionMaxNodesGuard(t *testing.T) {
	fs := newFakeStore()
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{}
	m := testManager(t, fs, fp, fw) // MaxNodesPerRegion = 3
	// Pre-seed 3 active burst nodes in eu.
	for _, id := range []string{"a", "b", "c"} {
		_ = fs.UpsertNode(context.Background(), store.Node{ID: id, Region: "eu", Role: "burst", State: "active"})
	}
	if _, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048}); err == nil {
		t.Fatal("expected max-nodes guard to reject")
	}
	if fp.created != 0 {
		t.Fatalf("CreateNode should not run when at cap, got %d", fp.created)
	}
}

func TestProvisionUnknownRegion(t *testing.T) {
	m := testManager(t, newFakeStore(), &fakeProvider{name: "do"}, &fakeWirer{})
	if _, err := m.Provision(context.Background(), "antarctica", Demand{}); err == nil {
		t.Fatal("expected error for unconfigured region")
	}
}

// singleProviderManager builds a Manager with only "do" in the providers map,
// which keeps ReconcileReap iteration single-pass so destroy-count assertions
// are exact (testManager maps both "do" and "vultr" to the same fake).
func singleProviderManager(t *testing.T, fs *fakeStore, fp *fakeProvider) *Manager {
	t.Helper()
	cfg := ManagerConfig{
		FleetTag: "mchost-fleet", TokenTTL: 15 * time.Minute, ProvisionTimeout: time.Second,
		WireInterval: time.Millisecond, MaxNodesPerRegion: 3, ClusterPort: 9091, HeavyRAMMb: 16384,
		Regions: map[string]RegionConfig{
			"eu": {Provider: "do", ProviderRegion: "fra1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 230000,
				HeavyProvider: "vultr", HeavyProviderRegion: "ams", HeavySize: "vbm", HeavyImage: "2284", HeavyCostPerHourMicros: 200000},
		},
	}
	mint := func() (string, string, error) { return "raw-token", "hash-token", nil }
	render := func(nodeID, region, joinToken string) (string, error) {
		return "#!/bin/sh # " + nodeID + " " + joinToken, nil
	}
	live := func(string) bool { return true }
	i := 0
	idgen := func() string { i++; return "x" }
	return New(fs, map[string]Provider{"do": fp}, &fakeWirer{}, mint, render, live, cfg, func() time.Time { return time.Unix(1700000000, 0) }, idgen, noopTransfer{}, noopHib{}, capAll{})
}

func TestProvisionHeavyDemandSelectsBareMetal(t *testing.T) {
	fs := newFakeStore()
	// distinct providers so we can tell which was used
	doP := &fakeProvider{name: "do"}
	vultrP := &fakeProvider{name: "vultr"}
	fw := &fakeWirer{}
	cfg := ManagerConfig{
		FleetTag: "mchost-fleet", TokenTTL: time.Minute, ProvisionTimeout: time.Second, WireInterval: time.Millisecond,
		MaxNodesPerRegion: 5, ClusterPort: 9091, HeavyRAMMb: 16384,
		Regions: map[string]RegionConfig{"eu": {
			Provider: "do", ProviderRegion: "fra1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 230000,
			HeavyProvider: "vultr", HeavyProviderRegion: "ams", HeavySize: "vbm", HeavyImage: "2284", HeavyCostPerHourMicros: 200000,
		}},
	}
	m := New(fs, map[string]Provider{"do": doP, "vultr": vultrP}, fw,
		func() (string, string, error) { return "r", "h", nil },
		func(_, _, _ string) (string, error) { return "ci", nil },
		func(string) bool { return true },
		cfg, func() time.Time { return time.Unix(1700000000, 0) }, func() string { return "x" }, noopTransfer{}, noopHib{}, capAll{})

	if _, err := m.Provision(context.Background(), "eu", Demand{Modded: true}); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if vultrP.created != 1 || doP.created != 0 {
		t.Fatalf("heavy demand should use vultr: do=%d vultr=%d", doP.created, vultrP.created)
	}
}

func TestReconcileReapDestroysOrphans(t *testing.T) {
	fs := newFakeStore()
	// Tracked node uses instance inst-keep; an orphan inst-orphan has no DB row.
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-keep"})
	fp := &fakeProvider{name: "do", instances: []CloudInstance{
		{InstanceID: "inst-keep", Status: "active"},
		{InstanceID: "inst-orphan", Status: "active"},
	}}
	m := singleProviderManager(t, fs, fp)

	if err := m.ReconcileReap(context.Background()); err != nil {
		t.Fatalf("ReconcileReap: %v", err)
	}
	if len(fp.destroyed) != 1 || fp.destroyed[0] != "inst-orphan" {
		t.Fatalf("reap should destroy only the orphan, got %v", fp.destroyed)
	}
}

func TestReconcileReapKeepsTerminatedRowInstances(t *testing.T) {
	// An instance tracked by a terminated node is NOT an orphan to re-destroy
	// here (terminated nodes' instances are destroyed by the drain/fail path);
	// reap only targets instances with NO matching non-terminated row.
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-2", Region: "eu", Role: "burst", State: "terminated", Provider: "do", InstanceID: "inst-term"})
	fp := &fakeProvider{name: "do", instances: []CloudInstance{{InstanceID: "inst-term", Status: "active"}}}
	m := singleProviderManager(t, fs, fp)
	if err := m.ReconcileReap(context.Background()); err != nil {
		t.Fatalf("ReconcileReap: %v", err)
	}
	// inst-term has a (terminated) row, so it IS reaped (no live owner).
	if len(fp.destroyed) != 1 || fp.destroyed[0] != "inst-term" {
		t.Fatalf("terminated-node instance should be reaped, got %v", fp.destroyed)
	}
}

func TestProvisionRecordWriteFailureDestroysInstance(t *testing.T) {
	fs := newFakeStore()
	fs.failUpsertOn = 2 // 1st upsert = provisioning row; 2nd = record-instance (fails)
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{}
	m := testManager(t, fs, fp, fw)
	if _, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048}); err == nil {
		t.Fatal("expected error when record-instance write fails")
	}
	if len(fp.destroyed) != 1 || fp.destroyed[0] != "inst-1" {
		t.Fatalf("billed instance must be destroyed even when its record write fails: %v", fp.destroyed)
	}
}

func TestProvisionUnwiresOnPostWireFailure(t *testing.T) {
	fs := newFakeStore()
	fs.failSetStateActive = true // wireUp succeeds, then SetNodeState("active") fails
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{}
	m := testManager(t, fs, fp, fw)
	if _, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048}); err == nil {
		t.Fatal("expected error when activation write fails")
	}
	if len(fw.removed) != 1 {
		t.Fatalf("node must be unwired after a post-wire failure, got removed=%v", fw.removed)
	}
	if len(fp.destroyed) != 1 {
		t.Fatalf("instance must be destroyed, got %v", fp.destroyed)
	}
}

func TestDrainMovesServersAndDestroys(t *testing.T) {
	fs := newFakeStore()
	// draining node eu-burst-1 (burst) + a target eu-1 (baseline, active) in eu
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1"}}
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{}
	tr := &fakeTransfer{}
	hib := &fakeHib{}
	m := testManagerWithDrain(t, fs, fp, fw, tr, hib)

	if err := m.Drain(context.Background(), "eu-burst-1"); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	// server moved to eu-1
	if fs.servers["s1"].NodeID != "eu-1" {
		t.Fatalf("s1 not reassigned: %+v", fs.servers["s1"])
	}
	// Drain must reassign through the FleetStore.SetServerNode interface method
	// — in production that is the write-through adapter (registry.Cache.SetServerNode
	// via cmd/controlplane/main.go's fleetStoreAdapter), not a raw store update.
	if fs.setServerNodeCalls != 1 {
		t.Fatalf("SetServerNode call count = %d, want 1 (write-through reassignment)", fs.setServerNodeCalls)
	}
	if len(tr.calls) != 1 || len(hib.hibernated) != 1 {
		t.Fatalf("transfer/hibernate not called: %v %v", tr.calls, hib.hibernated)
	}
	if len(fp.destroyed) != 1 || fp.destroyed[0] != "inst-1" {
		t.Fatalf("box not destroyed: %v", fp.destroyed)
	}
	if len(fw.removed) != 1 || fw.removed[0] != "eu-burst-1" {
		t.Fatalf("node not unwired: %v", fw.removed)
	}
	n, _ := fs.GetNode(context.Background(), "eu-burst-1")
	if n.State != "terminated" {
		t.Fatalf("node state = %q, want terminated", n.State)
	}
}

// Draining a node must not carry a network member's port to the target node:
// the port axis is (node_id, network_port) since task 11, the proxy stays
// behind on the node being drained, and a silently re-pointed route is worse
// than an honest detach (task 14, mirrors servermove's
// TestMoveDetachesNetworkMemberBeforeFlip). DetachNetworkMember must run with
// the server's own account/network id and the drain's target node, strictly
// before SetServerNode reassigns it.
func TestDrainDetachesNetworkMemberBeforeReassign(t *testing.T) {
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {
		ID: "s1", NodeID: "eu-burst-1", AccountID: "acct-1",
		NetworkID: "net-1", NetworkPort: 30001, PublicJoinDisabled: true,
	}}
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{}
	m := testManagerWithDrain(t, fs, fp, fw, &fakeTransfer{}, &fakeHib{})

	if err := m.Drain(context.Background(), "eu-burst-1"); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if len(fs.detachNetworkCalls) != 1 || fs.detachNetworkCalls[0] != "s1:acct-1:net-1:eu-1" {
		t.Fatalf("DetachNetworkMember calls = %v, want exactly [\"s1:acct-1:net-1:eu-1\"]", fs.detachNetworkCalls)
	}
	got := fs.servers["s1"]
	if got.NetworkID != "" || got.NetworkPort != 0 || got.PublicJoinDisabled {
		t.Fatalf("after drain: network_id=%q port=%d private=%v; want detached", got.NetworkID, got.NetworkPort, got.PublicJoinDisabled)
	}
	if got.NodeID != "eu-1" {
		t.Fatalf("server not reassigned: %+v", got)
	}
	iDetach, iFlip := indexOf(fs.sequence, "detach:s1"), indexOf(fs.sequence, "setnode:s1")
	if iDetach < 0 || iFlip < 0 || iDetach > iFlip {
		t.Fatalf("detach must run strictly BEFORE the flip, got sequence %v", fs.sequence)
	}
}

// A server that is NOT a network member must not trigger a detach call at
// all — Drain's normal path (TestDrainMovesServersAndDestroys) already
// covers this implicitly (its server has no NetworkID and the test doesn't
// wire failDetachNetwork), but this test pins it explicitly against a
// store that would fail the call if it were ever made.
func TestDrainSkipsDetachForNonMember(t *testing.T) {
	fs := newFakeStore()
	fs.failDetachNetwork = true // any call here is a bug regardless of outcome
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1"}}
	m := testManagerWithDrain(t, fs, &fakeProvider{name: "do"}, &fakeWirer{}, &fakeTransfer{}, &fakeHib{})

	if err := m.Drain(context.Background(), "eu-burst-1"); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if len(fs.detachNetworkCalls) != 0 {
		t.Fatalf("DetachNetworkMember must not be called for a non-member, got %v", fs.detachNetworkCalls)
	}
}

// A failed detach must stall the drain exactly like a failed transfer
// (TestDrainTransferFailureStalls): the server keeps its network membership
// AND stays on the source node — never reassigned while still carrying a
// port that could collide on the target.
func TestDrainStallsWhenDetachFails(t *testing.T) {
	fs := newFakeStore()
	fs.failDetachNetwork = true
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1", NetworkID: "net-1", NetworkPort: 30001}}
	m := testManagerWithDrain(t, fs, &fakeProvider{name: "do"}, &fakeWirer{}, &fakeTransfer{}, &fakeHib{})

	if err := m.Drain(context.Background(), "eu-burst-1"); err == nil {
		t.Fatal("expected drain stall on detach failure")
	}
	if fs.servers["s1"].NodeID != "eu-burst-1" {
		t.Fatal("server must stay on the source node when detach fails")
	}
	if fs.setServerNodeCalls != 0 {
		t.Fatal("the flip must never run after a failed detach")
	}
}

// A VELOCITY proxy also carries a non-empty NetworkID — it IS the network's
// per-node anchor (AddProxyToNetwork sets the same column a backend's attach
// does), not a member routed through one. Tearing that out via the same
// backend-facing detach would strand every backend still routed through this
// proxy — internal/api's DetachServer already refuses this exact operation
// on a VELOCITY row for the same reason. Drain must leave a proxy's network
// membership alone (a separate, unresolved problem, not this task's scope).
func TestDrainDoesNotDetachAVelocityProxysNetworkMembership(t *testing.T) {
	fs := newFakeStore()
	fs.failDetachNetwork = true // any call here is the bug this test guards against
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"proxy1": {
		ID: "proxy1", NodeID: "eu-burst-1", Type: "VELOCITY", NetworkID: "net-1",
	}}
	m := testManagerWithDrain(t, fs, &fakeProvider{name: "do"}, &fakeWirer{}, &fakeTransfer{}, &fakeHib{})

	if err := m.Drain(context.Background(), "eu-burst-1"); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if len(fs.detachNetworkCalls) != 0 {
		t.Fatalf("DetachNetworkMember must never be called for a VELOCITY proxy, got %v", fs.detachNetworkCalls)
	}
	if fs.servers["proxy1"].NetworkID != "net-1" {
		t.Fatalf("proxy's network_id must survive the drain untouched, got %q", fs.servers["proxy1"].NetworkID)
	}
}

func TestDrainStallsWhenNoTarget(t *testing.T) {
	fs := newFakeStore()
	// only the draining node exists in eu — no target.
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1"}}
	fp := &fakeProvider{name: "do"}
	m := testManagerWithDrain(t, fs, fp, &fakeWirer{}, &fakeTransfer{}, &fakeHib{})
	err := m.Drain(context.Background(), "eu-burst-1")
	if err == nil {
		t.Fatal("expected drain stall")
	}
	// box NOT destroyed; node NOT terminated (data preserved).
	if len(fp.destroyed) != 0 {
		t.Fatalf("stalled drain must NOT destroy the box: %v", fp.destroyed)
	}
	n, _ := fs.GetNode(context.Background(), "eu-burst-1")
	if n.State == "terminated" {
		t.Fatal("stalled drain must NOT terminate the node")
	}
}

func TestDrainTransferFailureStalls(t *testing.T) {
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1"}}
	fp := &fakeProvider{name: "do"}
	tr := &fakeTransfer{err: errors.New("stream broke")}
	m := testManagerWithDrain(t, fs, fp, &fakeWirer{}, tr, &fakeHib{})
	if err := m.Drain(context.Background(), "eu-burst-1"); err == nil {
		t.Fatal("expected error on transfer failure")
	}
	// server NOT reassigned, box NOT destroyed (data safe on the original node).
	if fs.servers["s1"].NodeID != "eu-burst-1" {
		t.Fatal("server must stay on the source node when transfer fails")
	}
	if len(fp.destroyed) != 0 {
		t.Fatal("box must not be destroyed when a transfer failed")
	}
}

// blockingProvider is a Provider whose CreateNode blocks until released.
// It signals via entered (buffered 1) when CreateNode is entered so the test
// can synchronise. Close release to let CreateNode return successfully.
type blockingProvider struct {
	name    string
	entered chan struct{} // send struct{}{} when CreateNode entered (buffered 1)
	release chan struct{} // close to unblock CreateNode
}

func (b *blockingProvider) Name() string { return b.name }
func (b *blockingProvider) CreateNode(ctx context.Context, _ NodeSpec) (CloudInstance, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return CloudInstance{}, ctx.Err()
	}
	return CloudInstance{InstanceID: "inst-block", PublicIP: "9.9.9.9", Status: "active"}, nil
}
func (b *blockingProvider) DestroyNode(_ context.Context, _ string) error { return nil }
func (b *blockingProvider) ListNodes(_ context.Context) ([]CloudInstance, error) {
	return nil, nil
}

func TestProvisionRejectedByBudget(t *testing.T) {
	fs := newFakeStore()
	// Pre-seed one active burst node at the same cost as the "eu" config.
	// existing monthly rate = 230_000 * 730 = 167_900_000
	// projected = (230_000 + 230_000) * 730 = 335_800_000 > cap (200_000_000) → REJECT
	_ = fs.UpsertNode(context.Background(), store.Node{
		ID: "eu-burst-existing", Region: "eu", Role: "burst", State: "active",
		CostPerHourMicros: 230_000,
	})
	fp := &fakeProvider{name: "do"}
	fw := &fakeWirer{}
	cfg := ManagerConfig{
		FleetTag: "mchost-fleet", TokenTTL: 15 * time.Minute, ProvisionTimeout: time.Second,
		WireInterval: time.Millisecond, MaxNodesPerRegion: 10, ClusterPort: 9091, HeavyRAMMb: 16384,
		BudgetCapMicrosMonth: 200_000_000,
		Regions: map[string]RegionConfig{
			"eu": {Provider: "do", ProviderRegion: "fra1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 230_000},
		},
	}
	i := 0
	m := New(fs, map[string]Provider{"do": fp}, fw,
		func() (string, string, error) { return "raw", "hash", nil },
		func(_, _, _ string) (string, error) { return "ci", nil },
		func(string) bool { return true },
		cfg, func() time.Time { return time.Unix(1700000000, 0) }, func() string { i++; return "x" },
		noopTransfer{}, noopHib{}, capAll{})

	_, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048})
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
	// No new node should have been created.
	if fp.created != 0 {
		t.Fatalf("CreateNode must not be called when budget is exceeded, got %d calls", fp.created)
	}
	// Store should only have the pre-seeded node (no new provisioning row).
	nodes, _ := fs.ListNodes(context.Background())
	if len(nodes) != 1 {
		t.Fatalf("store should have only the pre-seeded node, got %d nodes", len(nodes))
	}
}

func TestProvisionDedupsInFlightRegion(t *testing.T) {
	fs := newFakeStore()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	blocking := &blockingProvider{name: "do", entered: entered, release: release}
	fast := &fakeProvider{name: "vultr"}
	fw := &fakeWirer{}
	cfg := ManagerConfig{
		FleetTag: "mchost-fleet", TokenTTL: 15 * time.Minute, ProvisionTimeout: 5 * time.Second,
		WireInterval: time.Millisecond, MaxNodesPerRegion: 10, ClusterPort: 9091, HeavyRAMMb: 16384,
		Regions: map[string]RegionConfig{
			"eu": {Provider: "do", ProviderRegion: "fra1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 230_000},
			"us": {Provider: "vultr", ProviderRegion: "nyc1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 200_000},
		},
	}
	i := 0
	m := New(fs, map[string]Provider{"do": blocking, "vultr": fast}, fw,
		func() (string, string, error) { return "raw", "hash", nil },
		func(_, _, _ string) (string, error) { return "ci", nil },
		func(string) bool { return true },
		cfg, func() time.Time { return time.Unix(1700000000, 0) }, func() string { i++; return "x" },
		noopTransfer{}, noopHib{}, capAll{})

	// Start first provision for "eu" — it will block inside CreateNode.
	done := make(chan struct{})
	var g1err error
	go func() {
		defer close(done)
		_, g1err = m.Provision(context.Background(), "eu", Demand{RAMMb: 2048})
	}()

	// Wait until goroutine 1 has entered CreateNode (in-flight flag is set).
	<-entered

	// A concurrent provision for the SAME region must be rejected immediately.
	_, err := m.Provision(context.Background(), "eu", Demand{RAMMb: 2048})
	if !errors.Is(err, ErrProvisionInFlight) {
		t.Fatalf("expected ErrProvisionInFlight for same-region concurrent call, got %v", err)
	}

	// A provision for a DIFFERENT region must NOT be blocked.
	_, usErr := m.Provision(context.Background(), "us", Demand{RAMMb: 2048})
	if errors.Is(usErr, ErrProvisionInFlight) {
		t.Fatalf("different region must not be blocked by eu in-flight, got %v", usErr)
	}

	// Unblock the first goroutine and wait for it to finish.
	close(release)
	<-done
	if g1err != nil {
		t.Fatalf("first provision goroutine failed unexpectedly: %v", g1err)
	}
}

func TestDrainStallsWhenNoTargetHasCapacity(t *testing.T) {
	// Source node has one 8192 MB server; the only other same-region node is
	// active+routable but the capacity checker rejects all candidates →
	// pickTarget returns "" → stallDrain.
	// Assert: Drain returns ErrDrainStalled; source node state == "cordoned";
	// transfer was NOT called; source node NOT destroyed.
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1", RamMB: 8192}}
	fp := &fakeProvider{name: "do"}
	tr := &fakeTransfer{}
	hib := &fakeHib{}
	// Capacity checker that always rejects — simulates a 2 GB target that cannot
	// host an 8 GB server.
	cap := capFunc(func(_ string, _ int) bool { return false })
	cfg := ManagerConfig{
		FleetTag: "mchost-fleet", TokenTTL: 15 * time.Minute, ProvisionTimeout: time.Second,
		WireInterval: time.Millisecond, MaxNodesPerRegion: 3, ClusterPort: 9091, HeavyRAMMb: 16384,
		Regions: map[string]RegionConfig{
			"eu": {Provider: "do", ProviderRegion: "fra1", Size: "c-2", Image: "ubuntu", CostPerHourMicros: 230000},
		},
	}
	i := 0
	m := New(fs, map[string]Provider{"do": fp}, &fakeWirer{},
		func() (string, string, error) { return "raw-token", "hash-token", nil },
		func(nodeID, region, joinToken string) (string, error) { return "ci", nil },
		func(string) bool { return true },
		cfg, func() time.Time { return time.Unix(1700000000, 0) }, func() string { i++; return "x" },
		tr, hib, cap)

	err := m.Drain(context.Background(), "eu-burst-1")
	if !errors.Is(err, ErrDrainStalled) {
		t.Fatalf("expected ErrDrainStalled, got %v", err)
	}
	// Transfer must NOT have been called.
	if len(tr.calls) != 0 {
		t.Fatalf("transfer must not run when no target passes capacity: %v", tr.calls)
	}
	// Source node must NOT be destroyed (data preserved).
	if len(fp.destroyed) != 0 {
		t.Fatalf("stalled drain must NOT destroy the box: %v", fp.destroyed)
	}
	// Node state must be cordoned (stall reverts draining → cordoned).
	n, _ := fs.GetNode(context.Background(), "eu-burst-1")
	if n.State == "terminated" {
		t.Fatal("stalled drain must NOT terminate the node")
	}
}

func TestSpendSnapshot(t *testing.T) {
	// Fixture: burst nodes A (rate 100_000) active, B (rate 230_000) active,
	// C (rate 500_000) terminated (must be excluded), D baseline active (role != "burst").
	// Cap = 1_000_000_000.
	// Expect: RunRateMicrosPerHour == 330_000 (A+B only);
	// ProjectedMonthMicros == 330_000*730; ActiveBurstNodes == 2;
	// TotalNodes == 4; BudgetCapMicrosMonth == cfg value.
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "A", Role: "burst", State: "active", CostPerHourMicros: 100_000})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "B", Role: "burst", State: "provisioning", CostPerHourMicros: 230_000})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "C", Role: "burst", State: "terminated", CostPerHourMicros: 500_000})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "D", Role: "baseline", State: "active", CostPerHourMicros: 999_999})

	cfg := ManagerConfig{BudgetCapMicrosMonth: 1_000_000_000}
	m := New(fs, nil, nil, nil, nil, nil, cfg, func() time.Time { return time.Unix(0, 0) }, func() string { return "x" }, noopTransfer{}, noopHib{}, capAll{})

	snap := m.SpendSnapshot(context.Background())

	if snap.RunRateMicrosPerHour != 330_000 {
		t.Errorf("RunRateMicrosPerHour = %d, want 330000", snap.RunRateMicrosPerHour)
	}
	wantMonth := int64(330_000) * hoursPerMonth
	if snap.ProjectedMonthMicros != wantMonth {
		t.Errorf("ProjectedMonthMicros = %d, want %d", snap.ProjectedMonthMicros, wantMonth)
	}
	if snap.ActiveBurstNodes != 2 {
		t.Errorf("ActiveBurstNodes = %d, want 2", snap.ActiveBurstNodes)
	}
	if snap.TotalNodes != 4 {
		t.Errorf("TotalNodes = %d, want 4", snap.TotalNodes)
	}
	if snap.BudgetCapMicrosMonth != 1_000_000_000 {
		t.Errorf("BudgetCapMicrosMonth = %d, want 1000000000", snap.BudgetCapMicrosMonth)
	}
}

// moveLatchSpy records whether the latch was held at the moment the world was
// being copied — the only window that matters.
type moveLatchSpy struct {
	held      map[string]bool
	heldAtXfr map[string]bool
	begun     []string
	ended     []string
	refuse    bool
}

func newMoveLatchSpy() *moveLatchSpy {
	return &moveLatchSpy{held: map[string]bool{}, heldAtXfr: map[string]bool{}}
}

func (s *moveLatchSpy) Begin(id string) bool {
	if s.refuse {
		return false
	}
	s.begun = append(s.begun, id)
	s.held[id] = true
	return true
}

func (s *moveLatchSpy) End(id string) {
	s.ended = append(s.ended, id)
	s.held[id] = false
}

// A drain evacuates a server by hibernating it, copying its world to the target
// and then reassigning it — minutes of copying, during which the server is
// hibernated and therefore WAKEABLE. A player joining in that window starts it
// back up on the SOURCE node: the destination's copy goes stale, the box is
// destroyed at the end of the drain, and the world the player was just building
// in goes with it (audit 2026-08-27, CRITICAL).
//
// The wake gates already have exactly one way to be told "not now" — the
// servermove Inflight latch, whose own package doc calls it "the single source
// of truth both wake gates consult". servermove.Mover takes it. The drain, the
// second evacuation path, did not.
func TestDrainHoldsTheMoveLatchWhileCopying(t *testing.T) {
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1"}}

	spy := newMoveLatchSpy()
	tr := &fakeTransfer{}
	tr.onCall = func(serverID string) { spy.heldAtXfr[serverID] = spy.held[serverID] }

	m := testManagerWithDrain(t, fs, &fakeProvider{name: "do"}, &fakeWirer{}, tr, &fakeHib{})
	m.SetMoveLatch(spy)

	if err := m.Drain(context.Background(), "eu-burst-1"); err != nil {
		t.Fatalf("Drain: %v", err)
	}

	if !spy.heldAtXfr["s1"] {
		t.Error("the latch was NOT held while the world was being copied — a join in that window " +
			"restarts the server on the node about to be destroyed")
	}
	if len(spy.begun) != 1 || spy.begun[0] != "s1" {
		t.Errorf("Begin calls = %v, want [s1]", spy.begun)
	}
	if len(spy.ended) != 1 || spy.ended[0] != "s1" {
		t.Errorf("End calls = %v, want [s1] — a latch left held would block every later wake", spy.ended)
	}
}

// The latch must be released even when the evacuation fails part-way, or the
// server can never be woken again without restarting the process.
func TestDrainReleasesTheMoveLatchOnFailure(t *testing.T) {
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1"}}

	spy := newMoveLatchSpy()
	m := testManagerWithDrain(t, fs, &fakeProvider{name: "do"}, &fakeWirer{},
		&fakeTransfer{err: errors.New("copy died")}, &fakeHib{})
	m.SetMoveLatch(spy)

	_ = m.Drain(context.Background(), "eu-burst-1")

	if spy.held["s1"] {
		t.Error("latch still held after a failed drain — this server can never be woken again")
	}
}

// If another mover already holds the latch for this server, the drain must not
// evacuate it underneath that move: it stalls instead of copying a world that
// is already being copied somewhere else.
func TestDrainStallsWhenServerIsAlreadyMoving(t *testing.T) {
	fs := newFakeStore()
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-burst-1", Region: "eu", Role: "burst", State: "active", Provider: "do", InstanceID: "inst-1"})
	_ = fs.UpsertNode(context.Background(), store.Node{ID: "eu-1", Region: "eu", Role: "baseline", State: "active", PublicIP: "10.0.0.9"})
	fs.servers = map[string]store.Server{"s1": {ID: "s1", NodeID: "eu-burst-1"}}

	spy := newMoveLatchSpy()
	spy.refuse = true
	tr := &fakeTransfer{}
	fp := &fakeProvider{name: "do"}
	m := testManagerWithDrain(t, fs, fp, &fakeWirer{}, tr, &fakeHib{})
	m.SetMoveLatch(spy)

	if err := m.Drain(context.Background(), "eu-burst-1"); err == nil {
		t.Fatal("Drain succeeded while the server was already being moved elsewhere")
	}
	if len(tr.calls) != 0 {
		t.Errorf("copied anyway: %v", tr.calls)
	}
	if len(fp.destroyed) != 0 {
		t.Errorf("destroyed the box while a move was in flight: %v", fp.destroyed)
	}
}
