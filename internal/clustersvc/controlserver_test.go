package clustersvc_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/registry"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

// fakeGates implements clustersvc.Gates for unit tests.
type fakeGates struct {
	serverExists  bool
	quotaExceeded bool
	account       string
	plan          string // "" defaults to "metered" in AccountAndFlags below
	balance       bool
	email         bool
	grant         bool
	spendCap      bool
	frozen        bool // true = account IS frozen (FrozenOK returns !frozen)
	moving        map[string]bool
}

func (f fakeGates) AccountAndFlags(_ context.Context, _ string) (string, bool, string, bool) {
	plan := f.plan
	if plan == "" {
		plan = "metered"
	}
	return f.account, f.quotaExceeded, plan, f.serverExists
}

func (f fakeGates) BalanceOK(_ context.Context, _ string) bool  { return f.balance }
func (f fakeGates) EmailOK(_ context.Context, _ string) bool    { return f.email }
func (f fakeGates) GrantOK(_ context.Context, _ string) bool    { return f.grant }
func (f fakeGates) SpendCapOK(_ context.Context, _ string) bool { return f.spendCap }
func (f fakeGates) FrozenOK(_ context.Context, _ string) bool   { return !f.frozen }
func (f fakeGates) Moving(serverID string) bool                 { return f.moving[serverID] }

// fakeNodes records MarkAlive calls.
type fakeNodes struct {
	calls int
}

func (n *fakeNodes) MarkAlive(_ string, _ *clusterv1.CapacitySnapshot, _ []*clusterv1.ContainerState) {
	n.calls++
}

// fakeSink records SetState calls and no-ops SetAddr.
type fakeSink struct {
	mu     sync.Mutex
	states map[string]lifecycle.State
	addrs  map[string]string
	writes int // number of SetState calls (write-on-change assertions)
}

func (f *fakeSink) SetState(id string, s lifecycle.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	if f.states == nil {
		f.states = map[string]lifecycle.State{}
	}
	f.states[id] = s
}

func (f *fakeSink) SetAddr(_ context.Context, id, addr string) error {
	if f.addrs == nil {
		f.addrs = map[string]string{}
	}
	f.addrs[id] = addr
	return nil
}

// fakeSource returns an empty slice and a closed subscribe channel.
type fakeSource struct {
	records []lifecycle.ServerRecord
	events  chan registry.CacheEvent
	// netIDs optionally overrides the NetworkID a GetServer(id) response
	// carries (server-networks phase 1c tests); "" (default) = unnetworked.
	netIDs map[string]string
	// proxyByNode backs NetworkProxyForNode: node id -> proxy id on that node
	// (multi-region networks, Task 5 — one proxy per node, not one per
	// network, so the lookup key is the backend's OWN node, not the network
	// alone).
	proxyByNode map[string]string
	// proxyErr, when non-nil, makes NetworkProxyForNode fail regardless of
	// proxyByNode — covers specForWatch's err!=nil branch (a genuine store
	// error, as opposed to the normal "no proxy on this node yet" empty
	// answer).
	proxyErr error
	// types/hostnames/networkPorts optionally enrich the store.Server GetServer
	// returns beyond the bare ID/NodeID/NetworkID fields above — needed for the
	// network-composition tests (network-config-ownership Task 3), which read
	// a record's Type (to gate VELOCITY), Hostname (the [servers] key), and
	// NetworkPort (the value) off of GetServer's return.
	types        map[string]string
	hostnames    map[string]string
	networkPorts map[string]int
	// backendsByNode backs BackendsOnNode: node id -> backend ids on that
	// node. Keyed by node only, same simplifying assumption proxyByNode makes
	// (this fake only ever backs one network per test).
	backendsByNode map[string][]string
	// backendsErr, when non-nil, makes BackendsOnNode fail — covers
	// specForWatch's err!=nil branch for the composition lookup, fail-open
	// same as the NetworkProxyId branch.
	backendsErr error
	// authModeByNetwork backs NetworkAuthMode: network id -> auth mode
	// (network-config-ownership Task 6 addendum §3.1). Populated directly by
	// tests — standing in for a fresh DB read, with NO SetNetworkAuthMode RPC
	// call anywhere in the fixture, to prove specForWatch sources this live
	// rather than from any in-memory copy.
	authModeByNetwork map[string]string
	// authModeErr, when non-nil, makes NetworkAuthMode fail — covers
	// specForWatch's err!=nil branch, which must leave the field empty rather
	// than guess "premium" (addendum §3.2).
	authModeErr error
}

func (f fakeSource) ListForNode(_ string) []lifecycle.ServerRecord {
	return f.records
}

func (f fakeSource) Subscribe(_ string) (<-chan registry.CacheEvent, func()) {
	ch := f.events
	if ch == nil {
		c := make(chan registry.CacheEvent)
		close(c)
		return c, func() {}
	}
	return ch, func() {}
}

func (f fakeSource) GetServer(_ context.Context, id string) (store.Server, bool) {
	for _, r := range f.records {
		if r.ID == id {
			return store.Server{
				ID:          r.ID,
				NodeID:      r.NodeID,
				NetworkID:   f.netIDs[r.ID],
				Type:        f.types[r.ID],
				Hostname:    f.hostnames[r.ID],
				NetworkPort: f.networkPorts[r.ID],
			}, true
		}
	}
	return store.Server{}, false
}

func (f fakeSource) Get(id string) (lifecycle.ServerRecord, bool) {
	for _, r := range f.records {
		if r.ID == id {
			return r, true
		}
	}
	return lifecycle.ServerRecord{}, false
}

// NeedsPersist is always false for fakeSource: it has no notion of a failed
// store write (records are just a fixed slice). Tests that need to exercise
// the needs-persist retry path use fakeStateCache instead.
func (f fakeSource) NeedsPersist(_ string) bool { return false }

// NetworkProxyForNode mirrors registry.Cache.NetworkProxyForNode: looks up
// f.proxyByNode by nodeID (the network id is part of the interface but this
// fake only ever backs one network per test, so it is not needed to key the
// lookup). "" with a nil error is the normal "no proxy on this node yet"
// answer — not an error (store.Store.NetworkProxyForNode's contract).
func (f fakeSource) NetworkProxyForNode(_ context.Context, _, nodeID string) (string, error) {
	if f.proxyErr != nil {
		return "", f.proxyErr
	}
	return f.proxyByNode[nodeID], nil
}

// BackendsOnNode mirrors registry.Cache.BackendsOnNode: looks up
// f.backendsByNode by nodeID, same node-only keying simplification
// NetworkProxyForNode above makes (network-config-ownership Task 3).
func (f fakeSource) BackendsOnNode(_ context.Context, _, nodeID string) ([]string, error) {
	if f.backendsErr != nil {
		return nil, f.backendsErr
	}
	return f.backendsByNode[nodeID], nil
}

// NetworkAuthMode mirrors registry.Cache.NetworkAuthMode: looks up
// f.authModeByNetwork by networkID (network-config-ownership Task 6
// addendum §3.1) — a live DB read stand-in, deliberately NOT influenced by
// any prior SetNetworkAuthMode RPC in the fixture.
func (f fakeSource) NetworkAuthMode(_ context.Context, networkID string) (string, error) {
	if f.authModeErr != nil {
		return "", f.authModeErr
	}
	return f.authModeByNetwork[networkID], nil
}

// fakeEvents records RecordServerEvent calls for forensic-event tests (Task 3).
type fakeEvents struct {
	mu  sync.Mutex
	evs []store.ServerEvent
}

func (f *fakeEvents) RecordServerEvent(_ context.Context, e store.ServerEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evs = append(f.evs, e)
	return nil
}

func (f *fakeEvents) snapshot() []store.ServerEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.ServerEvent, len(f.evs))
	copy(out, f.evs)
	return out
}

// fakeStateCache backs both StateSink and ServerSource with one shared,
// mutable map — mirroring how registry.Cache backs both the sink and src
// arguments in production (main.go: NewControlServer(gates, nodeLiveness,
// cache, cache, ..., nil)). This is what lets ReportState's change-check observe
// its own prior SetState on a subsequent GetServer within a single test.
type fakeStateCache struct {
	mu      sync.Mutex
	servers map[string]store.Server

	// setStateCalls counts SetState invocations per id — used by the
	// needs-persist retry test to assert Heartbeat actually retried the
	// write instead of skipping it as "no change".
	setStateCalls map[string]int
	// failNext[id], when > 0, makes the next N SetState(id, ...) calls behave
	// like registry.Cache does on a failed store write: the in-memory state
	// (servers[id].State) IS updated (mirrors SetState updating the cache
	// before the store call), but needsPersist[id] is set instead of cleared —
	// simulating a store write that never landed.
	failNext     map[string]int
	needsPersist map[string]bool
}

func newFakeStateCache(servers ...store.Server) *fakeStateCache {
	m := make(map[string]store.Server, len(servers))
	for _, s := range servers {
		m[s.ID] = s
	}
	return &fakeStateCache{servers: m}
}

func (c *fakeStateCache) SetState(id string, s lifecycle.State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.setStateCalls == nil {
		c.setStateCalls = map[string]int{}
	}
	c.setStateCalls[id]++
	if srv, ok := c.servers[id]; ok {
		srv.State = s.DBString()
		c.servers[id] = srv
	}
	if c.needsPersist == nil {
		c.needsPersist = map[string]bool{}
	}
	if c.failNext[id] > 0 {
		c.failNext[id]--
		c.needsPersist[id] = true
		return
	}
	c.needsPersist[id] = false
}

// NeedsPersist mirrors registry.Cache.NeedsPersist for the failure simulated
// via failNext above.
func (c *fakeStateCache) NeedsPersist(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.needsPersist[id]
}

func (c *fakeStateCache) SetAddr(_ context.Context, id, addr string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if srv, ok := c.servers[id]; ok {
		srv.Addr = addr
		c.servers[id] = srv
	}
	return nil
}

func (c *fakeStateCache) GetServer(_ context.Context, id string) (store.Server, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	srv, ok := c.servers[id]
	return srv, ok
}

// Get mirrors GetServer but returns the lifecycle.ServerRecord projection
// ServerSource now requires (write-on-change comparison in Heartbeat).
func (c *fakeStateCache) Get(id string) (lifecycle.ServerRecord, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	srv, ok := c.servers[id]
	if !ok {
		return lifecycle.ServerRecord{}, false
	}
	st, _ := lifecycle.ParseState(srv.State)
	return lifecycle.ServerRecord{ID: srv.ID, NodeID: srv.NodeID, State: st}, true
}

// NetworkProxyForNode is not exercised by the fakeStateCache-backed tests
// (they don't touch WatchServers); "" with a nil error is the honest
// not-exercised answer — it matches the real "no proxy on this node" case
// rather than pretending a lookup failure occurred.
func (c *fakeStateCache) NetworkProxyForNode(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

// BackendsOnNode is not exercised by the fakeStateCache-backed tests (they
// don't touch WatchServers) — nil/nil is the honest not-exercised answer,
// same convention as NetworkProxyForNode above.
func (c *fakeStateCache) BackendsOnNode(_ context.Context, _, _ string) ([]string, error) {
	return nil, nil
}

// NetworkAuthMode is not exercised by the fakeStateCache-backed tests (they
// don't touch WatchServers) — "" with a nil error is the honest
// not-exercised answer, same convention as BackendsOnNode/NetworkProxyForNode
// above (network-config-ownership Task 6).
func (c *fakeStateCache) NetworkAuthMode(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (c *fakeStateCache) ListForNode(_ string) []lifecycle.ServerRecord { return nil }

func (c *fakeStateCache) Subscribe(_ string) (<-chan registry.CacheEvent, func()) {
	ch := make(chan registry.CacheEvent)
	close(ch)
	return ch, func() {}
}

func TestAuthorizeWakeGates(t *testing.T) {
	t.Run("balance_fail", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: false, email: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "balance" {
			t.Fatalf("got %+v, want ok=false reason=balance", resp)
		}
	})

	t.Run("positive", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: true, email: true, spendCap: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Ok || resp.Reason != "" {
			t.Fatalf("got %+v, want ok=true reason=''", resp)
		}
	})

	t.Run("email_fail", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: true, email: false}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "email" {
			t.Fatalf("got %+v, want ok=false reason=email", resp)
		}
	})

	t.Run("quota", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", quotaExceeded: true, balance: true, email: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "quota" {
			t.Fatalf("got %+v, want ok=false reason=quota", resp)
		}
	})

	// Admin-ops slice 3: a frozen account is refused with reason "frozen",
	// checked FIRST after the account lookup — before quota/balance/email.
	t.Run("frozen", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: true, email: true, frozen: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "frozen" {
			t.Fatalf("got %+v, want ok=false reason=frozen", resp)
		}
	})

	// Frozen must win even when quota/balance/email would ALSO fail — the
	// caller should see "frozen", not an unrelated reason, since freeze is
	// checked first.
	t.Run("frozen_wins_over_other_gates", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", quotaExceeded: true, balance: false, email: false, frozen: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "frozen" {
			t.Fatalf("got %+v, want ok=false reason=frozen (checked before quota/balance/email)", resp)
		}
	})

	// Переезжающий сервер не будит НИ один путь: контейнер, стартовавший на
	// источнике посреди копирования, делает копию протухшей.
	t.Run("moving", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: true, email: true, moving: map[string]bool{"s1": true}}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "moving" {
			t.Fatalf("got %+v, want ok=false reason=moving", resp)
		}
	})

	// Not economic: moving wins over quota/balance/email, same as frozen.
	t.Run("moving_wins_over_money_gates", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", quotaExceeded: true, balance: false, email: false, moving: map[string]bool{"s1": true}}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "moving" {
			t.Fatalf("got %+v, want ok=false reason=moving (checked before quota/balance/email)", resp)
		}
	})

	t.Run("unknown_server", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: false}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "missing"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "unknown" {
			t.Fatalf("got %+v, want ok=false reason=unknown", resp)
		}
	})

	// Task 7: free-grant gate — scoped to free-plan servers only.
	t.Run("grant_fail_free_plan", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", plan: "free", balance: true, email: true, grant: false}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "grant" {
			t.Fatalf("got %+v, want ok=false reason=grant", resp)
		}
	})

	t.Run("grant_ok_free_plan", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", plan: "free", balance: true, email: true, grant: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Ok || resp.Reason != "" {
			t.Fatalf("got %+v, want ok=true reason=''", resp)
		}
	})

	// A metered (paid) server must NEVER be grant-blocked, even when GrantOK
	// would return false for the account — the grant ceiling applies only to
	// the free-plan server itself (spec §5a).
	t.Run("metered_server_never_grant_blocked", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", plan: "metered", balance: true, email: true, grant: false, spendCap: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Ok || resp.Reason != "" {
			t.Fatalf("got %+v, want ok=true reason='' (metered server must never be grant-blocked)", resp)
		}
	})

	// Spend-cap gate (spec 2026-07-07): scoped to metered-plan servers only.
	t.Run("spend_cap_fail_metered_plan", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", plan: "metered", balance: true, email: true, spendCap: false}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Ok || resp.Reason != "spend_cap" {
			t.Fatalf("got %+v, want ok=false reason=spend_cap", resp)
		}
	})

	t.Run("spend_cap_ok_metered_plan", func(t *testing.T) {
		srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", plan: "metered", balance: true, email: true, spendCap: true}, nil, nil, nil, nil, nil, nil)
		resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Ok || resp.Reason != "" {
			t.Fatalf("got %+v, want ok=true reason=''", resp)
		}
	})

	// A flat or free server must NEVER be spend-cap-blocked, even when
	// SpendCapOK would return false for the account — the cap ceiling applies
	// only to the account's metered-plan server(s) (spec 2026-07-07).
	t.Run("flat_or_free_server_never_spend_cap_blocked", func(t *testing.T) {
		for _, plan := range []string{"flat", "free"} {
			t.Run(plan, func(t *testing.T) {
				srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", plan: plan, balance: true, email: true, grant: true, spendCap: false}, nil, nil, nil, nil, nil, nil)
				resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
				if err != nil {
					t.Fatal(err)
				}
				if !resp.Ok || resp.Reason != "" {
					t.Fatalf("got %+v, want ok=true reason='' (%s server must never be spend-cap-blocked)", resp, plan)
				}
			})
		}
	})
}

func TestHeartbeat(t *testing.T) {
	nodes := &fakeNodes{}
	srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: true, email: true}, nodes, nil, nil, nil, nil, nil)

	_, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
		NodeId:     "node-eu-1",
		Capacity:   &clusterv1.CapacitySnapshot{ActiveServers: 3},
		Containers: []*clusterv1.ContainerState{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if nodes.calls != 1 {
		t.Fatalf("expected MarkAlive called once, got %d", nodes.calls)
	}
}

func TestHeartbeatNilNodes(t *testing.T) {
	// nodes=nil must not panic
	srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: true, email: true}, nil, nil, nil, nil, nil, nil)
	_, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{NodeId: "n1"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReportStateWritesThrough(t *testing.T) {
	sink := &fakeSink{}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, fakeSource{}, nil, nil, nil)
	_, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{NodeId: "eu-1", ServerId: "s1", State: "running"})
	if err != nil {
		t.Fatal(err)
	}
	if sink.states["s1"] != lifecycle.StateRunning {
		t.Fatalf("SetState not called with running: %+v", sink.states)
	}
}

func TestReportStateBadState(t *testing.T) {
	sink := &fakeSink{}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, fakeSource{}, nil, nil, nil)
	_, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{NodeId: "eu-1", ServerId: "s1", State: "bogus"})
	if err == nil {
		t.Fatal("expected error for bad state, got nil")
	}
}

func TestReportStateSetsAddr(t *testing.T) {
	sink := &fakeSink{}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, fakeSource{}, nil, nil, nil)
	_, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{
		NodeId:   "eu-1",
		ServerId: "s1",
		State:    "running",
		Addr:     "10.0.0.1:25565",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sink.addrs["s1"] != "10.0.0.1:25565" {
		t.Fatalf("SetAddr not called: %+v", sink.addrs)
	}
}

// TestReportStateRecordsForensicEventOnChange proves Task 3's change-check: a
// ReportState that changes the stored state to running/hibernated records
// exactly one forensic event, and an identical repeat (the Heartbeat-backstop
// path re-reports the same state on every heartbeat) records nothing further.
func TestReportStateRecordsForensicEventOnChange(t *testing.T) {
	cache := newFakeStateCache(store.Server{ID: "s1", NodeID: "eu-1", AccountID: "acc1", State: "hibernated"})
	events := &fakeEvents{}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, cache, cache, nil, nil, nil)
	srv.SetEventRecorder(events)

	_, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{NodeId: "eu-1", ServerId: "s1", State: "running"})
	if err != nil {
		t.Fatal(err)
	}

	// The recording happens in a background goroutine (mirrors the
	// OnTransition precedent) — poll briefly instead of asserting immediately.
	deadline := time.Now().Add(time.Second)
	for len(events.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := events.snapshot()
	if len(got) != 1 {
		t.Fatalf("expected 1 event after a state change, got %d: %+v", len(got), got)
	}
	if got[0].Kind != "state.running" || got[0].ServerID != "s1" || got[0].AccountID != "acc1" {
		t.Fatalf("unexpected event: %+v", got[0])
	}

	// Repeat with the SAME state (simulates a Heartbeat-backstop re-report of
	// an already-running server): must NOT add another event.
	_, err = srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{NodeId: "eu-1", ServerId: "s1", State: "running"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // let a stray goroutine fire if the change-check is broken
	if got := events.snapshot(); len(got) != 1 {
		t.Fatalf("repeated ReportState with unchanged state must not record another event, got %d: %+v", len(got), got)
	}
}

// TestReportStateUnknownServerRecordsNoEvent proves Finding 1: a server the
// source doesn't know about must never generate forensic events, no matter
// how many times the same state is reported. Before the fix, prevState stayed
// "" for an unknown server, so `prevState != st.DBString()` was always true —
// every identical ReportState for an unknown server recorded another
// synthetic (AccountID "") event with zero dedup.
func TestReportStateUnknownServerRecordsNoEvent(t *testing.T) {
	sink := &fakeSink{}
	events := &fakeEvents{}
	// fakeSource{} has no records, so GetServer("ghost") always returns ok=false.
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, fakeSource{}, nil, nil, nil)
	srv.SetEventRecorder(events)

	for i := 0; i < 3; i++ {
		_, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{
			NodeId: "eu-1", ServerId: "ghost", State: "running",
		})
		if err != nil {
			t.Fatalf("call %d: unexpected error: %v", i, err)
		}
	}

	// The state write-through must still happen exactly as before.
	if sink.states["ghost"] != lifecycle.StateRunning {
		t.Fatalf("SetState not called with running: %+v", sink.states)
	}

	// Poll briefly to let any stray goroutine land before asserting zero events.
	time.Sleep(200 * time.Millisecond)
	if got := events.snapshot(); len(got) != 0 {
		t.Fatalf("expected 0 events for a server unknown to src, got %d: %+v", len(got), got)
	}
}

// TestReportStateNilEventsNoop verifies that a ControlServer with no event
// recorder configured (the default) does not panic and simply skips recording
// — matches the nil-safe convention of sink/src/nodes/statsCache.
func TestReportStateNilEventsNoop(t *testing.T) {
	sink := &fakeSink{}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, fakeSource{}, nil, nil, nil)
	_, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{NodeId: "eu-1", ServerId: "s1", State: "running"})
	if err != nil {
		t.Fatalf("ReportState with nil events must not error, got: %v", err)
	}
}

// TestReportStateCrashNotifies verifies that a ReportState carrying a reason
// reaches the operator notifier exactly once, and that an identical repeat
// inside the cooldown stays silent (the heartbeat backstop re-reports state,
// so a crash must not alert on every tick).
func TestReportStateCrashNotifies(t *testing.T) {
	sink := &fakeSink{}
	src := fakeSource{records: []lifecycle.ServerRecord{
		{ID: "s1", NodeID: "na-2", State: lifecycle.StateRunning},
	}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, src, nil, nil, nil)

	var got []string
	now := time.Unix(1700000000, 0)
	srv.SetCrashNotifier(func(serverID, nodeID, reason string) {
		got = append(got, serverID+"|"+nodeID+"|"+reason)
	}, 10*time.Minute, func() time.Time { return now })

	req := &clusterv1.ReportStateRequest{
		NodeId: "na-2", ServerId: "s1", State: "hibernated",
		Reason: "crash: exit 255",
	}
	if _, err := srv.ReportState(context.Background(), req); err != nil {
		t.Fatalf("ReportState: %v", err)
	}
	if len(got) != 1 || got[0] != "s1|na-2|crash: exit 255" {
		t.Fatalf("notifications = %v, want one s1 crash", got)
	}

	// Identical repeat inside the cooldown — silent.
	now = now.Add(time.Minute)
	if _, err := srv.ReportState(context.Background(), req); err != nil {
		t.Fatalf("ReportState repeat: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("repeat inside cooldown notified again: %v", got)
	}

	// Past the cooldown — allowed again.
	now = now.Add(11 * time.Minute)
	if _, err := srv.ReportState(context.Background(), req); err != nil {
		t.Fatalf("ReportState after cooldown: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("after cooldown notifications = %v, want 2", got)
	}
}

// TestReportStateWithoutReasonDoesNotNotify keeps ordinary transitions quiet.
func TestReportStateWithoutReasonDoesNotNotify(t *testing.T) {
	sink := &fakeSink{}
	src := fakeSource{records: []lifecycle.ServerRecord{
		{ID: "s1", NodeID: "na-2", State: lifecycle.StateRunning},
	}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, src, nil, nil, nil)
	called := 0
	srv.SetCrashNotifier(func(string, string, string) { called++ }, time.Minute, time.Now)

	if _, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{
		NodeId: "na-2", ServerId: "s1", State: "hibernated",
	}); err != nil {
		t.Fatalf("ReportState: %v", err)
	}
	if called != 0 {
		t.Fatalf("plain transition notified %d times, want 0", called)
	}
}

// fakeStream is a minimal in-memory implementation of
// clusterv1.ControlService_WatchServersServer for WatchServers tests.
type fakeStream struct {
	ctx    context.Context
	events []*clusterv1.ServerSliceEvent
}

func (f *fakeStream) Send(ev *clusterv1.ServerSliceEvent) error {
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeStream) Context() context.Context { return f.ctx }

// grpc.ServerStream stubs — fakeStream only needs Send + Context for our tests.
func (f *fakeStream) SendMsg(m any) error             { return nil }
func (f *fakeStream) RecvMsg(m any) error             { return nil }
func (f *fakeStream) SendHeader(md metadata.MD) error { return nil }
func (f *fakeStream) SetHeader(md metadata.MD) error  { return nil }
func (f *fakeStream) SetTrailer(md metadata.MD)       {}

func TestWatchServersInitialSnapshot(t *testing.T) {
	rec := lifecycle.ServerRecord{ID: "s1", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh) // no live deltas

	src := fakeSource{
		records: []lifecycle.ServerRecord{rec},
		events:  evCh,
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately so the select loop exits
	stream := &fakeStream{ctx: ctx}

	err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream)
	// context.Canceled is acceptable (loop exited via ctx.Done), nil also fine
	// when ch closed before ctx.Done fires.
	if err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	ev := stream.events[0]
	if ev.Kind != clusterv1.ServerSliceEvent_PUT {
		t.Fatalf("expected PUT, got %v", ev.Kind)
	}
	if ev.State != "running" {
		t.Fatalf("expected state running, got %q", ev.State)
	}
}

// TestWatchServersStampsProxyOfBackendsOwnNode proves the WatchServers
// snapshot push resolves a network-member backend's proxy by the backend's
// OWN node, not just its network (multi-region networks, Task 5): with one
// proxy per node, "the network's proxy" is not a single value any more —
// stamping a eu-1 backend with na-1's proxy id would make limbo verify the
// forwarding HMAC against the wrong region's forwarding.secret and the
// login would die silently on the client side with no useful server log
// (see NetworkProxyForNode's doc comment). The fixture deliberately puts a
// DIFFERENT proxy on each node so a same-network mix-up would be caught.
func TestWatchServersStampsProxyOfBackendsOwnNode(t *testing.T) {
	rec := lifecycle.ServerRecord{ID: "s1", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh) // no live deltas

	src := fakeSource{
		records:     []lifecycle.ServerRecord{rec},
		events:      evCh,
		netIDs:      map[string]string{"s1": "net-1"},
		proxyByNode: map[string]string{"na-1": "px-na", "eu-1": "px-eu"},
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	spec := stream.events[0].Spec
	if spec.NetworkId != "net-1" {
		t.Fatalf("spec.NetworkId = %q, want net-1", spec.NetworkId)
	}
	if spec.NetworkProxyId != "px-eu" {
		t.Fatalf("spec.NetworkProxyId = %q, want px-eu (the backend's own node's proxy)", spec.NetworkProxyId)
	}
}

// TestWatchServersNetworkProxyIDAbsentOnNodeLeavesEmpty proves a network
// that has no proxy yet ON THE BACKEND'S NODE leaves NetworkProxyId empty
// rather than borrowing another node's proxy or failing the push. "" is
// NetworkProxyForNode's normal answer for "no proxy here yet" (the region
// may not have received one), not an error.
func TestWatchServersNetworkProxyIDAbsentOnNodeLeavesEmpty(t *testing.T) {
	rec := lifecycle.ServerRecord{ID: "s1", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records: []lifecycle.ServerRecord{rec},
		events:  evCh,
		netIDs:  map[string]string{"s1": "net-1"},
		// proxyByNode deliberately omits "eu-1": the network has a proxy on
		// na-1 only, not yet on the backend's own node.
		proxyByNode: map[string]string{"na-1": "px-na"},
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	if got := stream.events[0].Spec.NetworkProxyId; got != "" {
		t.Fatalf("NetworkProxyId = %q, want \"\" when no proxy exists on the backend's own node", got)
	}
}

// TestWatchServersNetworkProxyIDLookupErrorLeavesEmpty proves a genuine
// store error (as opposed to the normal "no proxy on this node" empty
// answer) also leaves NetworkProxyId empty rather than failing the whole
// push — the agent's forwarding-secret read then simply no-ops (fail-open).
func TestWatchServersNetworkProxyIDLookupErrorLeavesEmpty(t *testing.T) {
	rec := lifecycle.ServerRecord{ID: "s1", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records:  []lifecycle.ServerRecord{rec},
		events:   evCh,
		netIDs:   map[string]string{"s1": "net-1"},
		proxyErr: errors.New("store unavailable"),
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	if got := stream.events[0].Spec.NetworkProxyId; got != "" {
		t.Fatalf("NetworkProxyId = %q, want \"\" on lookup error", got)
	}
}

// TestWatchServersStampsNetworkMembersForProxy proves a VELOCITY proxy's
// pushed spec carries its own-node network composition (network-config-
// ownership Task 3): the agent renders these into velocity.toml's [servers]
// block. The member's key is the backend hostname's first label (matching
// the panel's own slug), the value is the backend's own node-local
// network_port. A fully-resolved composition must also stamp
// NetworkMembersComplete true (review round 1) — the renderer trusts
// NetworkMembers only when this is set.
func TestWatchServersStampsNetworkMembersForProxy(t *testing.T) {
	proxy := lifecycle.ServerRecord{ID: "px-eu", NodeID: "eu-1", State: lifecycle.StateRunning}
	backend := lifecycle.ServerRecord{ID: "s-survival", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records: []lifecycle.ServerRecord{proxy, backend},
		events:  evCh,
		netIDs:  map[string]string{"px-eu": "net-1"},
		types:   map[string]string{"px-eu": "VELOCITY", "s-survival": "PAPER"},
		hostnames: map[string]string{
			"s-survival": "survival.eu.truetick.gg",
		},
		networkPorts:   map[string]int{"s-survival": 30001},
		backendsByNode: map[string][]string{"eu-1": {"s-survival"}},
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	// ListForNode/GetServer on this fake return every record regardless of
	// node (see fakeSource.ListForNode's doc), so both the proxy's own PUT
	// and its backend's PUT are pushed here; only the proxy's spec is under
	// test.
	if len(stream.events) != 2 {
		t.Fatalf("expected 2 snapshot PUTs (proxy + backend), got %d", len(stream.events))
	}
	var proxySpec *clusterv1.ServerSpec
	for _, ev := range stream.events {
		if ev.Spec.Id == "px-eu" {
			proxySpec = ev.Spec
		}
	}
	if proxySpec == nil {
		t.Fatalf("no PUT event found for px-eu among %+v", stream.events)
	}
	members := proxySpec.NetworkMembers
	if len(members) != 1 || members[0].Name != "survival" || members[0].Port != 30001 {
		t.Fatalf("NetworkMembers = %+v, want one member {survival 30001}", members)
	}
	if !proxySpec.NetworkMembersComplete {
		t.Fatalf("NetworkMembersComplete = false, want true for a fully-resolved composition")
	}
}

// TestWatchServersLeavesNetworkMembersEmptyForBackend proves a non-VELOCITY
// networked server (a backend) never carries NetworkMembers, even though it
// IS networked — only the proxy needs the composition (ServerSpec.
// network_members's doc comment; a backend gets its OWN listing repushed via
// BackendsOnNode too, which would fabricate a self-referential member list if
// this gate were missing).
func TestWatchServersLeavesNetworkMembersEmptyForBackend(t *testing.T) {
	rec := lifecycle.ServerRecord{ID: "s-survival", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records:        []lifecycle.ServerRecord{rec},
		events:         evCh,
		netIDs:         map[string]string{"s-survival": "net-1"},
		types:          map[string]string{"s-survival": "PAPER"},
		backendsByNode: map[string][]string{"eu-1": {"s-survival"}},
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	if members := stream.events[0].Spec.NetworkMembers; len(members) != 0 {
		t.Fatalf("NetworkMembers = %+v, want empty for a non-VELOCITY server", members)
	}
}

// TestWatchServersNetworkMembersLookupErrorLeavesEmpty proves a genuine
// BackendsOnNode store error leaves NetworkMembers empty AND
// NetworkMembersComplete false (review round 1) — the flag is what lets the
// agent's future renderer tell "empty network" apart from "couldn't build the
// list" and refuse to touch its managed [servers] block on the latter,
// instead of silently failing the whole push (the precedent this branch
// follows: internal/api/networks.go:584-588 treats the SAME BackendsOnNode
// call's error as fatal, never as "proceed as if empty").
func TestWatchServersNetworkMembersLookupErrorLeavesEmpty(t *testing.T) {
	proxy := lifecycle.ServerRecord{ID: "px-eu", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records:     []lifecycle.ServerRecord{proxy},
		events:      evCh,
		netIDs:      map[string]string{"px-eu": "net-1"},
		types:       map[string]string{"px-eu": "VELOCITY"},
		backendsErr: errors.New("store unavailable"),
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	spec := stream.events[0].Spec
	if members := spec.NetworkMembers; len(members) != 0 {
		t.Fatalf("NetworkMembers = %+v, want empty on lookup error", members)
	}
	if spec.NetworkMembersComplete {
		t.Fatalf("NetworkMembersComplete = true, want false on a BackendsOnNode error")
	}
}

// TestWatchServersSourcesNetworkAuthModeFromStore proves specForWatch reads a
// network's auth mode fresh from the store on EVERY push, not from any
// in-memory value a prior SetNetworkAuthMode RPC might have left behind
// (network-config-ownership Task 6 addendum §3.1): a control-plane restart
// repopulates ServerSource's projection straight from GetServer/ListServers,
// neither of which carries NetworkAuthMode (it lives on server_networks, not
// servers — see store.Server.NetworkAuthMode's doc comment), so relying on an
// in-memory copy would silently blank the mode on every push after a
// restart. This fixture calls WatchServers with NO SetNetworkAuthMode call
// anywhere in the test — src.authModeByNetwork is populated directly,
// standing in for exactly what a fresh DB read returns. Both a proxy AND a
// backend are asserted (design spec §3.1: the mode rides to both sides,
// unlike NetworkMembers, which is proxy-only).
func TestWatchServersSourcesNetworkAuthModeFromStore(t *testing.T) {
	proxy := lifecycle.ServerRecord{ID: "px-eu", NodeID: "eu-1", State: lifecycle.StateRunning}
	backend := lifecycle.ServerRecord{ID: "s-survival", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records:           []lifecycle.ServerRecord{proxy, backend},
		events:            evCh,
		netIDs:            map[string]string{"px-eu": "net-1", "s-survival": "net-1"},
		types:             map[string]string{"px-eu": "VELOCITY", "s-survival": "PAPER"},
		authModeByNetwork: map[string]string{"net-1": "offline"},
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 2 {
		t.Fatalf("expected 2 snapshot PUTs (proxy + backend), got %d", len(stream.events))
	}
	for _, ev := range stream.events {
		if got := ev.Spec.NetworkAuthMode; got != "offline" {
			t.Fatalf("%s NetworkAuthMode = %q, want offline (sourced fresh from the store, no RPC involved)", ev.Spec.Id, got)
		}
	}
}

// TestWatchServersNetworkAuthModeLookupErrorLeavesEmpty proves a genuine
// store error never turns into a guessed "premium" (addendum §3.2): "" is
// the legitimate "don't know yet" state both renderers already treat as a
// safe no-op, and a fabricated default would be worse than either honest
// answer (empty or offline).
func TestWatchServersNetworkAuthModeLookupErrorLeavesEmpty(t *testing.T) {
	proxy := lifecycle.ServerRecord{ID: "px-eu", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records:     []lifecycle.ServerRecord{proxy},
		events:      evCh,
		netIDs:      map[string]string{"px-eu": "net-1"},
		types:       map[string]string{"px-eu": "VELOCITY"},
		authModeErr: errors.New("store unavailable"),
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	if got := stream.events[0].Spec.NetworkAuthMode; got != "" {
		t.Fatalf("NetworkAuthMode = %q, want \"\" on lookup error, never a guessed value", got)
	}
}

// TestWatchServersLeavesNetworkAuthModeEmptyForUnnetworkedServer proves a
// server with no network at all never triggers the lookup (nothing to
// source, and no networkID to source it FOR) — mirrors the analogous gate on
// NetworkProxyId/NetworkMembers.
func TestWatchServersLeavesNetworkAuthModeEmptyForUnnetworkedServer(t *testing.T) {
	rec := lifecycle.ServerRecord{ID: "s1", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records: []lifecycle.ServerRecord{rec},
		events:  evCh,
		// netIDs deliberately omits "s1": unnetworked.
		authModeByNetwork: map[string]string{"net-1": "offline"},
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 snapshot PUT, got %d", len(stream.events))
	}
	if got := stream.events[0].Spec.NetworkAuthMode; got != "" {
		t.Fatalf("NetworkAuthMode = %q, want \"\" for an unnetworked server", got)
	}
}

// TestWatchServersNetworkMembersIncompleteOnGetServerMiss proves a GetServer
// miss on just ONE of the ids BackendsOnNode returned taints the WHOLE
// composition — NetworkMembersComplete false AND NetworkMembers empty, not a
// silent per-member skip that ships a partial (and therefore misleadingly
// trustworthy-looking) list (review round 1, Minor promoted to Important: a
// partial [servers] block is more dangerous than an empty one because it
// looks legitimate to the renderer).
//
// The fixture DELIBERATELY names TWO candidates, one that resolves and one
// that doesn't (review round 2 finding): a single-candidate fixture cannot
// tell "drop the whole batch on any miss" apart from "publish whatever
// resolved and just flag the batch incomplete" — both produce an empty list
// when the lone candidate is the one that misses. With two candidates, the
// leaking variant would publish the one member that DID resolve; only the
// correct all-or-nothing behavior leaves NetworkMembers empty here.
func TestWatchServersNetworkMembersIncompleteOnGetServerMiss(t *testing.T) {
	proxy := lifecycle.ServerRecord{ID: "px-eu", NodeID: "eu-1", State: lifecycle.StateRunning}
	// "s-survival" IS in records (resolves via GetServer); "s-creative" is
	// named by BackendsOnNode but deliberately absent from records (misses),
	// simulating a row that vanished between the BackendsOnNode read and the
	// GetServer follow-up.
	resolvable := lifecycle.ServerRecord{ID: "s-survival", NodeID: "eu-1", State: lifecycle.StateRunning}
	evCh := make(chan registry.CacheEvent)
	close(evCh)

	src := fakeSource{
		records: []lifecycle.ServerRecord{proxy, resolvable},
		events:  evCh,
		netIDs:  map[string]string{"px-eu": "net-1"},
		types:   map[string]string{"px-eu": "VELOCITY", "s-survival": "PAPER"},
		hostnames: map[string]string{
			"s-survival": "survival.eu.truetick.gg",
		},
		networkPorts:   map[string]int{"s-survival": 30001},
		backendsByNode: map[string][]string{"eu-1": {"s-survival", "s-creative"}},
	}

	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeStream{ctx: ctx}

	if err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream); err != nil && err != context.Canceled {
		t.Fatalf("unexpected error: %v", err)
	}
	// ListForNode/GetServer on this fake return every record regardless of
	// node (see fakeSource.ListForNode's doc), so both the proxy's own PUT
	// and its resolvable backend's PUT are pushed; only the proxy's spec is
	// under test.
	if len(stream.events) != 2 {
		t.Fatalf("expected 2 snapshot PUTs (proxy + resolvable backend), got %d", len(stream.events))
	}
	var proxySpec *clusterv1.ServerSpec
	for _, ev := range stream.events {
		if ev.Spec.Id == "px-eu" {
			proxySpec = ev.Spec
		}
	}
	if proxySpec == nil {
		t.Fatalf("no PUT event found for px-eu among %+v", stream.events)
	}
	if members := proxySpec.NetworkMembers; len(members) != 0 {
		t.Fatalf("NetworkMembers = %+v, want empty — NOT the one member that DID resolve — when one of two candidates misses", members)
	}
	if proxySpec.NetworkMembersComplete {
		t.Fatalf("NetworkMembersComplete = true, want false when one of two candidates misses")
	}
}

// TestHeartbeatReconcilesToDB verifies the Heartbeat-backstop (Fix I1):
// a Heartbeat carrying container states must write each state into the sink so
// that crashed / locally-repaired remote servers reach the central DB even when
// they never fired OnTransition→ReportState.
func TestHeartbeatReconcilesToDB(t *testing.T) {
	sink := &fakeSink{}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, nil, nil, nil, nil)

	_, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
		NodeId: "eu-1",
		Containers: []*clusterv1.ContainerState{
			{Id: "s1", State: "hibernated"},
		},
	})
	if err != nil {
		t.Fatalf("Heartbeat returned error: %v", err)
	}
	if sink.states["s1"] != lifecycle.StateHibernated {
		t.Fatalf("expected s1→StateHibernated in sink, got %+v", sink.states)
	}
}

// TestHeartbeatReconcilesBadStateSkipped verifies that an unparseable container
// state in a Heartbeat is skipped without returning an error.
func TestHeartbeatReconcilesBadStateSkipped(t *testing.T) {
	sink := &fakeSink{}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, nil, nil, nil, nil)

	_, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
		NodeId: "eu-1",
		Containers: []*clusterv1.ContainerState{
			{Id: "s1", State: "bogus"},
			{Id: "s2", State: "running"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, has := sink.states["s1"]; has {
		t.Fatalf("s1 with bogus state should have been skipped, sink=%+v", sink.states)
	}
	if sink.states["s2"] != lifecycle.StateRunning {
		t.Fatalf("expected s2→StateRunning, got %+v", sink.states)
	}
}

// TestHeartbeatSkipsUnchangedState verifies the 2026-07-27 livelock fix: an
// unchanged container state must NOT be written through. registry.Cache.SetState
// emits a cache event on EVERY call, and the agent applies that event via
// WatchServers — so an unconditional write echoed the stale state back and
// overwrote the reconciler's local repair (teaksmp, 18 minutes down).
func TestHeartbeatSkipsUnchangedState(t *testing.T) {
	sink := &fakeSink{}
	src := fakeSource{records: []lifecycle.ServerRecord{
		{ID: "s1", NodeID: "na-2", State: lifecycle.StateRunning},
	}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, src, nil, nil, nil)

	// Same state as the projection → no write, no event, no echo.
	if _, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
		NodeId:     "na-2",
		Containers: []*clusterv1.ContainerState{{Id: "s1", State: "running"}},
	}); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if n := sink.writes; n != 0 {
		t.Fatalf("unchanged state wrote %d times, want 0", n)
	}

	// Changed state → exactly one write.
	if _, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
		NodeId:     "na-2",
		Containers: []*clusterv1.ContainerState{{Id: "s1", State: "hibernated"}},
	}); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if n := sink.writes; n != 1 {
		t.Fatalf("changed state wrote %d times, want 1", n)
	}
	if sink.states["s1"] != lifecycle.StateHibernated {
		t.Fatalf("s1 = %v, want hibernated", sink.states["s1"])
	}
}

// TestHeartbeatDoesNotRewriteStaleState models the write-on-change half of
// the 2026-07-27 incident shape: a heartbeat that still carries the
// pre-repair state (in flight when the node's reconciler repaired locally)
// must not be written through — that write is what re-echoed the stale
// state back to the node via WatchServers and undid the local repair. This
// test does not model the echo itself (nothing here applies the emitted
// event back to a store) — it only proves the write-on-change comparison
// that makes the echo path a no-op stays no-op across repeated stale
// reports, and that the repair itself still lands once reported.
func TestHeartbeatDoesNotRewriteStaleState(t *testing.T) {
	sink := &fakeSink{}
	src := fakeSource{records: []lifecycle.ServerRecord{
		{ID: "s1", NodeID: "na-2", State: lifecycle.StateRunning},
	}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, src, nil, nil, nil)

	// Heartbeat still carrying the pre-repair state (in flight when the
	// reconciler repaired) — must not be written back.
	for i := 0; i < 3; i++ {
		if _, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
			NodeId:     "na-2",
			Containers: []*clusterv1.ContainerState{{Id: "s1", State: "running"}},
		}); err != nil {
			t.Fatalf("heartbeat %d: %v", i, err)
		}
	}
	if sink.writes != 0 {
		t.Fatalf("stale-state heartbeats wrote %d times, want 0", sink.writes)
	}

	// The repair arrives once and lands.
	if _, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
		NodeId:     "na-2",
		Containers: []*clusterv1.ContainerState{{Id: "s1", State: "hibernated"}},
	}); err != nil {
		t.Fatalf("repair heartbeat: %v", err)
	}
	if sink.writes != 1 || sink.states["s1"] != lifecycle.StateHibernated {
		t.Fatalf("writes=%d state=%v, want 1 / hibernated", sink.writes, sink.states["s1"])
	}
}

// TestHeartbeatRetriesWhilePersistFailedThenGoesQuiet exercises the
// write-on-change comparison against the DB, not just the in-memory
// projection. registry.Cache.SetState updates the in-memory projection first
// and, on a store-write error, deliberately leaves it updated (see its doc
// comment and the NeedsPersist doc comment on the ServerSource interface
// above) — so comparing only "cur.State == st" sees the SAME state on a
// repeated heartbeat and skips the write forever, even though the DB row
// never actually changed. Without NeedsPersist gating the skip, the DB stays
// wrong (billing/panel read it) until a control-plane restart repopulates
// the cache from the DB. This test fails without that gate: heartbeat 2's
// SetState-call count would stay at 1 instead of retrying to 2.
func TestHeartbeatRetriesWhilePersistFailedThenGoesQuiet(t *testing.T) {
	cache := newFakeStateCache(store.Server{ID: "s1", NodeID: "na-2", State: "running"})
	cache.failNext = map[string]int{"s1": 1} // first SetState write "fails"
	srv := clustersvc.NewControlServer(fakeGates{}, nil, cache, cache, nil, nil, nil)

	hb := func(state string) {
		t.Helper()
		if _, err := srv.Heartbeat(context.Background(), &clusterv1.HeartbeatRequest{
			NodeId:     "na-2",
			Containers: []*clusterv1.ContainerState{{Id: "s1", State: state}},
		}); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
	}

	// Heartbeat 1: reports hibernated (a change from running). SetState is
	// called; the simulated store write fails → NeedsPersist("s1") becomes true.
	hb("hibernated")
	if n := cache.setStateCalls["s1"]; n != 1 {
		t.Fatalf("heartbeat 1: SetState calls = %d, want 1", n)
	}
	if !cache.NeedsPersist("s1") {
		t.Fatal("heartbeat 1: NeedsPersist(s1) = false after a failed write, want true")
	}

	// Heartbeat 2: reports the SAME state (hibernated) again. The in-memory
	// projection already says hibernated, but the store write never landed —
	// must retry, not skip.
	hb("hibernated")
	if n := cache.setStateCalls["s1"]; n != 2 {
		t.Fatalf("heartbeat 2 (retry while persist failure outstanding): SetState calls = %d, want 2", n)
	}
	if cache.NeedsPersist("s1") {
		t.Fatal("heartbeat 2: NeedsPersist(s1) still true after the retried write landed")
	}

	// Heartbeat 3: reports the same state again — this time the write already
	// landed on heartbeat 2, so it must go quiet.
	hb("hibernated")
	if n := cache.setStateCalls["s1"]; n != 2 {
		t.Fatalf("heartbeat 3: SetState calls = %d, want 2 (quiet once persisted)", n)
	}
}

// TestReportStateNilSinkReturnsUnimplemented verifies Fix M1: ReportState on a
// ControlServer built with nil sink must return codes.Unimplemented, not panic.
func TestReportStateNilSinkReturnsUnimplemented(t *testing.T) {
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, nil, nil, nil)
	_, err := srv.ReportState(context.Background(), &clusterv1.ReportStateRequest{
		NodeId: "eu-1", ServerId: "s1", State: "running",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.Unimplemented {
		t.Fatalf("expected codes.Unimplemented, got %v", err)
	}
}

func TestWatchServersLiveDelta(t *testing.T) {
	evCh := make(chan registry.CacheEvent, 1)
	evCh <- registry.CacheEvent{Kind: "state", ID: "s2", Backend: registry.Backend{State: lifecycle.StateStopping}}
	close(evCh)

	src := fakeSource{events: evCh}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &fakeStream{ctx: ctx}

	err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "eu-1"}, stream)
	// ch closed → loop returns nil
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stream.events) != 1 {
		t.Fatalf("expected 1 delta event, got %d", len(stream.events))
	}
	ev := stream.events[0]
	if ev.Kind != clusterv1.ServerSliceEvent_STATE {
		t.Fatalf("expected STATE, got %v", ev.Kind)
	}
	if ev.ServerId != "s2" {
		t.Fatalf("expected server_id s2, got %q", ev.ServerId)
	}
	if ev.State != "stopping" {
		t.Fatalf("expected state stopping, got %q", ev.State)
	}
}

// TestReportStats verifies that ReportStats stores samples in the StatsCache
// and they are retrievable via Latest.
func TestReportStats(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)

	now := time.Now()
	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu-1",
		Samples: []*clusterv1.StatsSample{
			{ServerId: "s1", Tps: 19.5, Mspt: 42.1, Players: 3, AtUnix: now.Unix()},
		},
	})
	if err != nil {
		t.Fatalf("ReportStats returned error: %v", err)
	}
	got, ok := cache.Latest("s1")
	if !ok {
		t.Fatal("Latest returned !ok after ReportStats")
	}
	if got.TPS != 19.5 {
		t.Fatalf("expected TPS=19.5, got %v", got.TPS)
	}
	if got.Players != 3 {
		t.Fatalf("expected Players=3, got %v", got.Players)
	}
}

// TestReportStatsNilCache verifies that ReportStats with a nil cache is a no-op
// (doesn't panic, returns nil error).
func TestReportStatsNilCache(t *testing.T) {
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, nil, nil, nil)
	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId:  "eu-1",
		Samples: []*clusterv1.StatsSample{{ServerId: "s1", Tps: 20.0, AtUnix: time.Now().Unix()}},
	})
	if err != nil {
		t.Fatalf("ReportStats with nil cache must not error, got: %v", err)
	}
}

// TestReportStatsCarriesResourceFields verifies that ReportStats propagates the
// CPU/RAM/TickLive resource fields from StatsSample into the StatsCache so
// CompositeMetrics can serve them for EU servers.
func TestReportStatsCarriesResourceFields(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu",
		Samples: []*clusterv1.StatsSample{{
			ServerId: "s1", Tps: 19.9, Mspt: 12, Players: 3, AtUnix: time.Now().Unix(),
			CpuPercent: 55, MemUsedMb: 2048, MemLimitMb: 8192, TickLive: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := cache.Latest("s1")
	if !ok || got.CPUPercent != 55 || got.MemUsedMB != 2048 || got.MemLimitMB != 8192 || !got.TickLive {
		t.Fatalf("resource fields not carried: %+v ok=%v", got, ok)
	}
}

// TestReportStatsCarriesHeapFields verifies that ReportStats propagates the
// JVM heap gauges (HeapUsedMb/HeapMaxMb) from StatsSample into the
// StatsCache, mirroring the container-RSS fields above — a field dropped
// mid-path on this cluster hop is silent (no error, just a blank tile).
func TestReportStatsCarriesHeapFields(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu",
		Samples: []*clusterv1.StatsSample{{
			ServerId: "s1", Tps: 19.9, Mspt: 12, Players: 3, AtUnix: time.Now().Unix(),
			CpuPercent: 55, MemUsedMb: 2048, MemLimitMb: 8192, TickLive: true,
			HeapUsedMb: 4096, HeapMaxMb: 12800,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := cache.Latest("s1")
	if !ok || got.HeapUsedMB != 4096 || got.HeapMaxMB != 12800 {
		t.Fatalf("heap fields not carried: %+v ok=%v", got, ok)
	}
}

// TPSSource must survive the agent → control hop intact, for all three wire
// values. This used to be impossible to test cleanly: the wire only carried a
// bool (tps_derived), which could not distinguish TPSSourceCore from
// TPSSourceUnspecified at all — both sent `false`, and the receiver had to
// guess. Now that the wire carries the real three-state enum directly (this
// round's fix), there is nothing left to guess: each value round-trips
// exactly. Most of the fleet lives on agent nodes, so losing this here would
// mean the panel and the public metrics endpoint mislabel a TPS source for
// nearly every server we host on one (ADR-0057).
func TestReportStatsKeepsTPSSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire clusterv1.TPSSource
		want serverstats.TPSSource
	}{
		{"unspecified", clusterv1.TPSSource_TPS_SOURCE_UNSPECIFIED, serverstats.TPSSourceUnspecified},
		{"core", clusterv1.TPSSource_TPS_SOURCE_CORE, serverstats.TPSSourceCore},
		{"measured", clusterv1.TPSSource_TPS_SOURCE_MEASURED, serverstats.TPSSourceMeasured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := clustersvc.NewStatsCache(60, time.Hour)
			srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
			id := "v-" + tc.name

			_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
				NodeId: "eu-1",
				Samples: []*clusterv1.StatsSample{{
					ServerId: id, Tps: 20, Mspt: 0.2, TickLive: true,
					TpsSource: tc.wire, AtUnix: time.Now().Unix(),
				}},
			})
			if err != nil {
				t.Fatalf("ReportStats: %v", err)
			}
			got, ok := cache.Latest(id)
			if !ok {
				t.Fatal("Latest returned !ok after ReportStats")
			}
			if got.TPSSource != tc.want {
				t.Fatalf("TPSSource = %v, want %v", got.TPSSource, tc.want)
			}
		})
	}
}

// A wire value this build doesn't recognize (say, a future TPSSource variant
// sent by a newer agent) must fall back to Unspecified — fromWireTPSSource's
// explicit switch, not a numeric cast, is what guarantees this. A cast would
// silently reinterpret an unrecognized ordinal as whatever TPSSource happens
// to share that number today, which is exactly the kind of fabricated label
// this whole round exists to close off.
func TestReportStatsUnknownWireTPSSourceCollapsesToUnspecified(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)

	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu-1",
		Samples: []*clusterv1.StatsSample{{
			ServerId: "p1", Tps: 0, Mspt: 0.2, TickLive: true,
			TpsSource: clusterv1.TPSSource(99), AtUnix: time.Now().Unix(),
		}},
	})
	if err != nil {
		t.Fatalf("ReportStats: %v", err)
	}
	got, ok := cache.Latest("p1")
	if !ok {
		t.Fatal("Latest returned !ok after ReportStats")
	}
	if got.TPSSource != serverstats.TPSSourceUnspecified {
		t.Fatalf("TPSSource = %v, want Unspecified for an unrecognized wire value", got.TPSSource)
	}
}

// An agent node on an older build sends proto3 zeros for the new fields. That
// must read as "this node did not tell us", never as "measured 0 TPS" — the
// same shape of defect that made the capacity gate trust a zeroed core split.
func TestReportStatsLegacyNodeIsUnspecified(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)

	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu-1",
		Samples: []*clusterv1.StatsSample{
			{ServerId: "old", Tps: 19.5, Mspt: 42.1, Players: 3, AtUnix: time.Now().Unix(), TickLive: true},
		},
	})
	if err != nil {
		t.Fatalf("ReportStats: %v", err)
	}
	got, _ := cache.Latest("old")
	if got.TPSSource != serverstats.TPSSourceUnspecified {
		t.Fatalf("TPSSource = %v, want unspecified for a node that sent no source", got.TPSSource)
	}
	if got.TargetTPS != 0 || got.MSPTp95 != 0 || got.TickStatus != "" {
		t.Fatal("absent target/tail/status must stay absent, not become zeros with meaning")
	}
	// tick_count/tick_count_live/players_live (Task 7 review): a legacy sender
	// omits these too, and the receiver must not treat the resulting
	// TickCountLive=false as "measured a stopped counter" — it must read as
	// "this node told us nothing about its counter," identical in spirit to
	// the TPSSource check above.
	if got.TickCountLive || got.TickCount != 0 || got.PlayersLive {
		t.Fatalf("tick counter/players-live must stay absent for a legacy sender, got %+v", got)
	}
}

// The positive case for the same hop: a node that DOES send the three new
// fields must have all four (tps_source + target/tail/status) survive intact.
func TestReportStatsCarriesNewFields(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)

	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu-2",
		Samples: []*clusterv1.StatsSample{{
			ServerId: "ashsmp", Tps: 17.55, Mspt: 54.3, MsptP95: 59.6, TargetTps: 20,
			TickStatus: "lagging", TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED,
			Players: 20, AtUnix: time.Now().Unix(), TickLive: true,
		}},
	})
	if err != nil {
		t.Fatalf("ReportStats: %v", err)
	}
	got, _ := cache.Latest("ashsmp")
	if got.TPSSource != serverstats.TPSSourceMeasured || got.MSPTp95 != 59.6 || got.TickStatus != "lagging" {
		t.Fatalf("fields lost in transit: %+v", got)
	}
	if got.TargetTPS != 20 {
		t.Fatalf("TargetTPS = %v, want 20", got.TargetTPS)
	}
}

// TestReportStatsCarriesTickCounter is the Task 7 review's finding 2, at the
// wire-mapping level: tick_count/tick_count_live/players_live did not exist
// on cluster.StatsSample at all until this fix, so every remote-node sample
// arrived with TickCountLive permanently false — HeadlineTPS/aggregateMinute
// could never produce a counter-based reading for any server off the control
// node. This proves the three fields now survive the hop intact.
func TestReportStatsCarriesTickCounter(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)

	_, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu-1",
		Samples: []*clusterv1.StatsSample{{
			ServerId: "ashsmp", Tps: 17.6, Mspt: 54.3, Players: 3, AtUnix: time.Now().Unix(),
			TickLive: true, TickCount: 100_600, TickCountLive: true, PlayersLive: true,
		}},
	})
	if err != nil {
		t.Fatalf("ReportStats: %v", err)
	}
	got, _ := cache.Latest("ashsmp")
	if !got.TickCountLive || got.TickCount != 100_600 {
		t.Fatalf("tick counter lost in transit: %+v", got)
	}
	if !got.PlayersLive {
		t.Fatal("players_live lost in transit")
	}
}

// TestReportStatsEnablesHeadlineTPSAcrossTwoPushes proves the fix end to end,
// using exactly the shape an agent node actually sends (agent.go pushes one
// StatsSample per server per poll, built from its OWN local Collector's
// latest sample — see cmd/controlplane/agent.go): two ReportStats pushes 30s
// apart must now let serverstats.HeadlineTPS compute a real counter-based
// reading off the StatsCache's own Series, exactly as it already could for a
// local-node server. Before tick_count crossed the wire this was impossible
// for ANY remote-node server — the scope the review measured against the
// prod fleet (24 of 30 servers, on eu-1/eu-2/na-2).
func TestReportStatsEnablesHeadlineTPSAcrossTwoPushes(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	t0 := time.Now().Add(-30 * time.Second)
	t1 := time.Now()

	push := func(at time.Time, ticks int64) {
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1",
			Samples: []*clusterv1.StatsSample{{
				ServerId: "ashsmp", AtUnix: at.Unix(), TickLive: true,
				TickCount: ticks, TickCountLive: true,
			}},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}
	push(t0, 100_000)
	push(t1, 100_600) // 600 ticks / 30s = 20.0

	tps, actual, ok := serverstats.HeadlineTPS(cache.Series("ashsmp"), time.Minute, t1)
	if !ok {
		t.Fatal("two agent-node pushes must be enough for a real headline now that tick_count crosses the wire")
	}
	if tps < 19.9 || tps > 20.1 {
		t.Fatalf("tps = %v, want ~20.0", tps)
	}
	if actual < 29*time.Second || actual > 31*time.Second {
		t.Fatalf("actual = %v, want ~30s", actual)
	}
}

// TestReportStatsFeedsDipDetectorForAgentNodeServers is lag-diagnostics Task
// 10b's own regression test — the one that would have failed before this
// round. cmd/controlplane/main.go's own running() closure excludes
// remote-node servers from the local serverstats.Collector on purpose ("their
// RCON isn't local"), and Task 10 fed the local collector's DipDetector from
// THAT closure only — so a dip on any server hosted on an agent node (most of
// a multi-region fleet) never reached Observe, DipDown never fired, and
// OnDip was never called. ReportStats is the one path agent-node samples
// actually take; before this round it only wrote into the StatsCache and fed
// nothing else. Mirrors TestCollectorFeedsDipDetectorUnderSameGateAsAlerter's
// shape exactly (3 low samples, needed==3), just driven through ReportStats
// instead of collector.tick().
func TestReportStatsFeedsDipDetectorForAgentNodeServers(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	d := serverstats.NewDipDetector()
	var dipped []string
	srv.SetDipDetector(d, func(serverID string) { dipped = append(dipped, serverID) })

	now := time.Now()
	push := func(seq int) {
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1",
			Samples: []*clusterv1.StatsSample{{
				ServerId: "s1", Tps: 10, Mspt: 80, TickLive: true,
				TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED,
				AtUnix:    now.Add(time.Duration(seq) * time.Second).Unix(),
			}},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}
	push(0)
	push(1)
	if len(dipped) != 0 {
		t.Fatalf("dipped after 2 low samples = %v, want none — DipDetector needs 3", dipped)
	}
	push(2)
	if len(dipped) != 1 || dipped[0] != "s1" {
		t.Fatalf("dipped = %v, want exactly [s1] on the third consecutive low sample", dipped)
	}
}

// TestReportStatsIgnoresUnspecifiedTPSSourceForDipDetection: an agent node on
// an older build (or one that genuinely never took a reading) sends proto3
// zeros — TPSSourceUnspecified, TPS==0 — and that honest absence must never
// read as "TPS dropped to 0.0" and count toward a dip streak. Mirrors
// DipDetector.Observe's own TestDipDetectorIgnoresUnspecifiedSource, driven
// through ReportStats so the wire hop's TPSSource conversion (fromWireTPSSource)
// is exercised too, not just the detector in isolation.
func TestReportStatsIgnoresUnspecifiedTPSSourceForDipDetection(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	d := serverstats.NewDipDetector()
	var dipped []string
	srv.SetDipDetector(d, func(serverID string) { dipped = append(dipped, serverID) })

	now := time.Now()
	for i := 0; i < 5; i++ {
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1",
			Samples: []*clusterv1.StatsSample{{
				ServerId: "s1", Tps: 0, TickLive: true, // TpsSource left at wire zero value (unspecified)
				AtUnix: now.Add(time.Duration(i) * time.Second).Unix(),
			}},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}
	if len(dipped) != 0 {
		t.Fatalf("dipped = %v, want none — TPSSourceUnspecified must never count as a dip", dipped)
	}
}

// TestReportStatsRequiresTickLiveAlongsideTPSSource: ruling for lag-
// diagnostics Task 10b's own brief — "проверь, что сэмплы с провода не
// приезжают с фальшивым источником" (check that wire samples do not arrive
// with a fake source). DipDetector.Observe on its own only refuses
// TPSSourceUnspecified; it has no way to notice a sample that claims a real
// TPSSource (Core/Measured) while TickLive is false — a shape a well-behaved
// collector never actually produces (TickLive is set unconditionally
// alongside TPSSource in scrapeRCON), but nothing on the wire STRUCTURALLY
// forbids a future or buggy agent build from sending it. ReportStats' own
// outer gate (TickLive && HasTPSReading(), mirroring
// serverstats.Collector.scrapeAndStore's identical gate for the local path)
// is the second, independent check that catches exactly that mismatch — this
// test proves it is enforced at THIS layer, not merely assumed safe because
// dip.go's own gate happens to cover the one case exercised above.
func TestReportStatsRequiresTickLiveAlongsideTPSSource(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	d := serverstats.NewDipDetector()
	var dipped []string
	srv.SetDipDetector(d, func(serverID string) { dipped = append(dipped, serverID) })

	now := time.Now()
	for i := 0; i < 5; i++ {
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1",
			Samples: []*clusterv1.StatsSample{{
				// A real TPSSource with a genuinely low TPS, but TickLive
				// left false — the malformed/inconsistent shape no honest
				// collector produces.
				ServerId: "s1", Tps: 5, TickLive: false,
				TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED,
				AtUnix:    now.Add(time.Duration(i) * time.Second).Unix(),
			}},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}
	if len(dipped) != 0 {
		t.Fatalf("dipped = %v, want none — TickLive=false must gate out even a real TPSSource", dipped)
	}
}

// TestReportStatsDipDetectorNilSafe: SetDipDetector is not wired unless
// main.go calls it — ReportStats must not panic feeding a nil detector, same
// nil-safety guarantee the collector gives (TestCollectorDipDetectorNilSafe).
func TestReportStatsDipDetectorNilSafe(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
		NodeId: "eu-1",
		Samples: []*clusterv1.StatsSample{{
			ServerId: "s1", Tps: 10, TickLive: true,
			TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED,
			AtUnix:    time.Now().Unix(),
		}},
	}); err != nil {
		t.Fatalf("ReportStats: %v", err)
	}
}

// TestReportStatsOnDipCalledSynchronously: mirrors collector.SetDipDetector's
// documented contract exactly (dip.go / collector.go's own doc comments) —
// onDip is called synchronously from ReportStats itself, not spun off into a
// goroutine by this package. The caller (cmd/controlplane/main.go's wiring
// closure) is responsible for handing off real work to its own goroutine,
// same as the local collector's wiring already does
// (`go autoSnapshotter.OnDip(...)`) — ReportStats must not silently start
// doing that itself, which would make the two paths' onDip contracts
// diverge for whoever wires this next.
func TestReportStatsOnDipCalledSynchronously(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	d := serverstats.NewDipDetector()
	called := false
	srv.SetDipDetector(d, func(serverID string) { called = true })

	now := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1",
			Samples: []*clusterv1.StatsSample{{
				ServerId: "s1", Tps: 10, TickLive: true,
				TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED,
				AtUnix:    now.Add(time.Duration(i) * time.Second).Unix(),
			}},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}
	// If onDip were spun off into its own goroutine by ReportStats, this
	// read would race with the write above (and often lose the race
	// entirely) — go test -race must catch that if it regresses.
	if !called {
		t.Fatal("onDip was not called synchronously within the third ReportStats call")
	}
}

// TestReportStatsDropsForeignNodeSample (review finding api-11): ReportStats
// stored every sample in the push-cache — which the panel's live tiles, the
// public /s/<slug> page and the badge read for every agent-node server —
// without asking whether the server lives on the calling node, although its
// neighbours ReportState and ReportStartError both refuse a foreign node's
// server. A misconfigured or compromised agent could overwrite another
// node's TPS, MSPT and player count, and feed its dip detector.
func TestReportStatsDropsForeignNodeSample(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	src := fakeSource{records: []lifecycle.ServerRecord{
		{ID: "s2", NodeID: "eu-2"},
		{ID: "s3", NodeID: "eu-3"},
	}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, cache, nil, nil)
	var dipped []string
	srv.SetDipDetector(serverstats.NewDipDetector(), func(serverID string) { dipped = append(dipped, serverID) })

	now := time.Now()
	for i := 0; i < 3; i++ {
		at := now.Add(time.Duration(i) * time.Second).Unix()
		if _, err := srv.ReportStats(peerCtx("eu-2"), &clusterv1.ReportStatsRequest{
			NodeId: "eu-2",
			Samples: []*clusterv1.StatsSample{
				// eu-3's server, reported by eu-2: low enough to dip three times over.
				{ServerId: "s3", Tps: 5, Mspt: 200, TickLive: true, TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED, AtUnix: at},
				// eu-2's own server.
				{ServerId: "s2", Tps: 19.9, Mspt: 12, TickLive: true, TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED, AtUnix: at},
			},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}

	// The request body's NodeId is the agent's own claim; only the verified
	// certificate says who is calling. Claiming to be eu-3 changes nothing.
	if _, err := srv.ReportStats(peerCtx("eu-2"), &clusterv1.ReportStatsRequest{
		NodeId: "eu-3",
		Samples: []*clusterv1.StatsSample{
			{ServerId: "s3", Tps: 5, Mspt: 200, TickLive: true, TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED, AtUnix: now.Add(3 * time.Second).Unix()},
		},
	}); err != nil {
		t.Fatalf("ReportStats: %v", err)
	}

	if got, ok := cache.Latest("s3"); ok {
		t.Fatalf("eu-2's sample for eu-3's server landed in the push-cache: %+v", got)
	}
	if n := len(cache.Series("s3")); n != 0 {
		t.Fatalf("eu-3's server has %d samples from eu-2 in its series, want 0", n)
	}
	if len(dipped) != 0 {
		t.Fatalf("dipped = %v, want none — a foreign node's samples must not feed the dip detector", dipped)
	}
	if got, ok := cache.Latest("s2"); !ok || got.TPS != 19.9 {
		t.Fatalf("the caller's own server must still be stored: %+v ok=%v", got, ok)
	}
}

// TestReportStatsCountsARepushedSampleOnce: an agent node pushes
// collector.Latest for each of its servers on its own ticker, and Latest
// keeps serving one sample until it goes stale (three polls). So when a
// scrape fails — or lands just after the push — the next push carries the
// SAME measurement again, same at_unix. The local collector observes each
// scrape exactly once; a streak machine fed through ReportStats must too, or
// one low reading followed by two failed scrapes reads as three consecutive
// lows.
func TestReportStatsCountsARepushedSampleOnce(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	var dipped []string
	srv.SetDipDetector(serverstats.NewDipDetector(), func(serverID string) { dipped = append(dipped, serverID) })

	push := func(at time.Time) {
		t.Helper()
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1",
			Samples: []*clusterv1.StatsSample{{
				ServerId: "s1", Tps: 10, Mspt: 80, TickLive: true,
				TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED,
				AtUnix:    at.Unix(),
			}},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}
	t0 := time.Now()
	for i := 0; i < 3; i++ {
		push(t0) // one measurement, pushed three times
	}
	if len(dipped) != 0 {
		t.Fatalf("dipped = %v after one low measurement pushed three times, want none", dipped)
	}
	// Two genuinely new low measurements complete the streak.
	push(t0.Add(5 * time.Second))
	push(t0.Add(10 * time.Second))
	if len(dipped) != 1 || dipped[0] != "s1" {
		t.Fatalf("dipped = %v, want exactly [s1] on the third distinct low measurement", dipped)
	}
	// The repeat is still stored, as every push always was: the panel reads
	// the push-cache for this server, and the reading is still the latest one.
	if got, ok := cache.Latest("s1"); !ok || got.TPS != 10 {
		t.Fatalf("latest = %+v ok=%v, want the pushed reading", got, ok)
	}
}

// A repeat is the SAME measurement (equal at_unix), not merely an older one:
// an agent whose clock steps back (an NTP correction) goes on producing new
// measurements stamped earlier than the last, and each must still count.
// Treating "not after the last one" as a repeat would silence the server's
// streak until its clock caught up — for as long as the step was.
func TestReportStatsCountsNewSamplesAfterAgentClockStepsBack(t *testing.T) {
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	var dipped []string
	srv.SetDipDetector(serverstats.NewDipDetector(), func(serverID string) { dipped = append(dipped, serverID) })

	t0 := time.Now()
	for _, at := range []time.Time{t0, t0.Add(-time.Hour), t0.Add(-time.Hour + 5*time.Second)} {
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1",
			Samples: []*clusterv1.StatsSample{{
				ServerId: "s1", Tps: 10, Mspt: 80, TickLive: true,
				TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED,
				AtUnix:    at.Unix(),
			}},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}
	if len(dipped) != 1 || dipped[0] != "s1" {
		t.Fatalf("dipped = %v, want [s1] — three distinct low measurements, whatever their clock", dipped)
	}
}

// ownerWebhook stands in for a server owner's Discord webhook: a real HTTP
// endpoint that hands every POST body to the test in arrival order. The TPS
// alert's POST is detached from ReportStats (Alerter.ObserveDetached), so the
// test waits for posts instead of reading a slice.
type ownerWebhook struct {
	url   string
	posts chan string
	// hold, when non-nil, keeps every request open until it is closed — a
	// Discord that hangs.
	hold chan struct{}
}

func newOwnerWebhook(t *testing.T, hold chan struct{}) *ownerWebhook {
	t.Helper()
	w := &ownerWebhook{posts: make(chan string, 16), hold: hold}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if w.hold != nil {
			<-w.hold
		}
		w.posts <- string(body)
		rw.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	w.url = srv.URL
	return w
}

// next returns the next POST body, failing the test if none arrives.
func (w *ownerWebhook) next(t *testing.T) string {
	t.Helper()
	select {
	case body := <-w.posts:
		return body
	case <-time.After(5 * time.Second):
		t.Fatal("no POST reached the owner's webhook")
		return ""
	}
}

// none fails the test if a POST arrives within a short grace period: the
// POST is detached, so "nothing yet" needs a moment to mean "nothing".
func (w *ownerWebhook) none(t *testing.T, why string) {
	t.Helper()
	select {
	case body := <-w.posts:
		t.Fatalf("%s; got a POST: %s", why, body)
	case <-time.After(300 * time.Millisecond):
	}
}

// lowTPS/healthyTPS build one agent-node sample the way agent.go ships it:
// measured TPS, tick stats live, stamped at `at`.
func lowTPS(id string, at time.Time) *clusterv1.StatsSample {
	return &clusterv1.StatsSample{ServerId: id, Tps: 12, Mspt: 80, TickLive: true,
		TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED, AtUnix: at.Unix()}
}

func healthyTPS(id string, at time.Time) *clusterv1.StatsSample {
	return &clusterv1.StatsSample{ServerId: id, Tps: 19.9, Mspt: 3, TickLive: true,
		TpsSource: clusterv1.TPSSource_TPS_SOURCE_MEASURED, AtUnix: at.Unix()}
}

// TestReportStatsFeedsRemoteAlerter (review findings perf-01 / tri-04): the
// owner's Discord TPS alert was fed only by the control node's own collector,
// which never sees an agent-node server. On every agent node — most of the
// fleet — an owner who saved a webhook heard nothing when TPS sank or
// recovered, although the Alerts pane promises both. Three low measurements
// through ReportStats must post exactly one down alert to that server's
// webhook, and the recovery exactly one more. A re-pushed sample (same
// at_unix) is not a measurement and must not count toward the three.
func TestReportStatsFeedsRemoteAlerter(t *testing.T) {
	hook := newOwnerWebhook(t, nil)
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	srv.SetAlerter(serverstats.NewAlerter(), func(serverID string) (string, string, bool) {
		if serverID != "s1" {
			return "", "", false
		}
		return "smp.example", hook.url, true
	})
	push := func(s *clusterv1.StatsSample) {
		t.Helper()
		if _, err := srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
			NodeId: "eu-1", Samples: []*clusterv1.StatsSample{s},
		}); err != nil {
			t.Fatalf("ReportStats: %v", err)
		}
	}

	t0 := time.Now()
	push(lowTPS("s1", t0))
	push(lowTPS("s1", t0)) // re-pushed: the same measurement
	push(lowTPS("s1", t0.Add(5*time.Second)))
	hook.none(t, "two low measurements must not post yet")

	push(lowTPS("s1", t0.Add(10*time.Second)))
	if body := hook.next(t); !strings.Contains(body, "smp.example") || !strings.Contains(body, "dropped to 12.0") {
		t.Fatalf("down post must name the server and carry the TPS it dropped to, got %s", body)
	}
	hook.none(t, "one dip must post one down alert")

	push(healthyTPS("s1", t0.Add(15*time.Second)))
	if body := hook.next(t); !strings.Contains(body, "recovered to 19.9") {
		t.Fatalf("second post must be the recovery, got %s", body)
	}
	hook.none(t, "one recovery must post once")
}

// TestReportStatsDoesNotWaitOnTheOwnersWebhook: an agent gives ReportStats 5
// seconds, and one batch carries every server on its node. A Discord that
// hangs (the webhook client allows it 10 seconds) must not hold the RPC — the
// same rule SetDipDetector's doc sets for onDip.
func TestReportStatsDoesNotWaitOnTheOwnersWebhook(t *testing.T) {
	hold := make(chan struct{})
	hook := newOwnerWebhook(t, hold)
	defer close(hold)
	cache := clustersvc.NewStatsCache(60, time.Hour)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, nil, cache, nil, nil)
	srv.SetAlerter(serverstats.NewAlerter(), func(string) (string, string, bool) {
		return "smp.example", hook.url, true
	})

	returned := make(chan struct{})
	go func() {
		defer close(returned)
		t0 := time.Now()
		for i := 0; i < 4; i++ { // the third posts; the fourth must not queue behind it
			_, _ = srv.ReportStats(context.Background(), &clusterv1.ReportStatsRequest{
				NodeId:  "eu-1",
				Samples: []*clusterv1.StatsSample{lowTPS("s1", t0.Add(time.Duration(i)*5*time.Second))},
			})
		}
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("ReportStats waited on a hanging owner webhook")
	}
}

// startHookCalls records SetStartHooks calls. The hooks run inline on the RPC
// path, so the test goroutine that made the call reads them race-free.
type startHookCalls struct {
	failed, recovered []string
}

func (c *startHookCalls) wire(srv *clustersvc.ControlServer) {
	srv.SetStartHooks(
		func(id string) { c.failed = append(c.failed, id) },
		func(id string) { c.recovered = append(c.recovered, id) },
	)
}

func heartbeatState(t *testing.T, srv *clustersvc.ControlServer, node, id, state string) {
	t.Helper()
	if _, err := srv.Heartbeat(peerCtx(node), &clusterv1.HeartbeatRequest{
		NodeId:     node,
		Containers: []*clusterv1.ContainerState{{Id: id, State: state}},
	}); err != nil {
		t.Fatalf("Heartbeat %s=%s: %v", id, state, err)
	}
}

// TestAgentStartFailedFiresOwnerWebhook (review findings tri-04 / diag-02):
// the owner's "failed to start" Discord post hangs off the control node's own
// lifecycle controller (ControllerConfig.OnStartFailed). An agent node's
// controller has no such hook — it is DB-less, with no webhook — and its
// latch produced no event anyone listened to: failStart writes start_failed
// to the agent's own store, and the next Heartbeat carries it here as a plain
// state. So an agent-node server latched without its owner ever hearing of
// it. main.go passes ctlCfg.OnStartFailed — the na-1 hook that posts to the
// owner's webhook — to SetStartHooks; this pins that the latch reaches it
// exactly once, and only from the server's own node.
func TestAgentStartFailedFiresOwnerWebhook(t *testing.T) {
	cache := newFakeStateCache(store.Server{ID: "s1", NodeID: "eu-1", State: "starting"})
	srv := clustersvc.NewControlServer(fakeGates{}, nil, cache, cache, nil, nil, nil)
	var calls startHookCalls
	calls.wire(srv)

	// Another node reporting s1 is skipped before anything is written.
	heartbeatState(t, srv, "eu-2", "s1", "start_failed")
	if len(calls.failed) != 0 {
		t.Fatalf("failed = %v after eu-2 reported eu-1's server, want none", calls.failed)
	}

	heartbeatState(t, srv, "eu-1", "s1", "start_failed")
	if len(calls.failed) != 1 || calls.failed[0] != "s1" {
		t.Fatalf("failed = %v, want [s1] once the latch reaches control", calls.failed)
	}
	// Every later heartbeat still carries the latch; it is one event, not many.
	heartbeatState(t, srv, "eu-1", "s1", "start_failed")
	if len(calls.failed) != 1 {
		t.Fatalf("failed = %v, want still [s1] — a standing latch is not a new failure", calls.failed)
	}
	if len(calls.recovered) != 0 {
		t.Fatalf("recovered = %v, want none", calls.recovered)
	}
}

// The recovery half. After an announced latch, the owner retries: the agent's
// heartbeat reports starting, and its OnTransition reports running through
// ReportState — so control never sees start_failed → running directly, and a
// check for exactly that pair would never fire. A server that reaches running
// after an announced failure posts the recovery once; one whose failure was
// never announced posts nothing (a "started successfully" answering no alert
// is noise). A retry that latches again is a new failure and posts again, as
// the control node's own controller does on every latch.
func TestAgentStartRecoveredAfterAnnouncedFailure(t *testing.T) {
	cache := newFakeStateCache(
		store.Server{ID: "s1", NodeID: "eu-1", State: "starting"},
		store.Server{ID: "s2", NodeID: "eu-1", State: "starting"},
	)
	srv := clustersvc.NewControlServer(fakeGates{}, nil, cache, cache, nil, nil, nil)
	var calls startHookCalls
	calls.wire(srv)
	report := func(id, state string) {
		t.Helper()
		if _, err := srv.ReportState(peerCtx("eu-1"), &clusterv1.ReportStateRequest{NodeId: "eu-1", ServerId: id, State: state}); err != nil {
			t.Fatalf("ReportState %s=%s: %v", id, state, err)
		}
	}

	// s2 simply starts: nothing was announced, nothing to recover from.
	report("s2", "running")
	if len(calls.recovered) != 0 {
		t.Fatalf("recovered = %v, want none for a server whose failure was never announced", calls.recovered)
	}

	heartbeatState(t, srv, "eu-1", "s1", "start_failed")
	heartbeatState(t, srv, "eu-1", "s1", "starting") // the owner's retry
	heartbeatState(t, srv, "eu-1", "s1", "start_failed")
	if len(calls.failed) != 2 {
		t.Fatalf("failed = %v, want [s1 s1] — the retry latched again", calls.failed)
	}

	heartbeatState(t, srv, "eu-1", "s1", "starting")
	report("s1", "running")
	if len(calls.recovered) != 1 || calls.recovered[0] != "s1" {
		t.Fatalf("recovered = %v, want [s1] when the announced server reaches running", calls.recovered)
	}

	// Sleeping and waking later is an ordinary day, not another recovery.
	report("s1", "hibernated")
	report("s1", "running")
	heartbeatState(t, srv, "eu-1", "s1", "running")
	if len(calls.recovered) != 1 {
		t.Fatalf("recovered = %v, want still [s1] — one recovery per announced failure", calls.recovered)
	}
}

// An agent build that reports the latch through ReportState (none does today:
// OnTransition only carries running and hibernated) must fire the hook once
// too, and the heartbeat that follows with the same state must not fire it
// again — both RPCs run one transition check against the same cache.
func TestAgentStartFailedViaReportStateFiresOnce(t *testing.T) {
	cache := newFakeStateCache(store.Server{ID: "s1", NodeID: "eu-1", State: "starting"})
	srv := clustersvc.NewControlServer(fakeGates{}, nil, cache, cache, nil, nil, nil)
	var calls startHookCalls
	calls.wire(srv)

	if _, err := srv.ReportState(peerCtx("eu-1"), &clusterv1.ReportStateRequest{NodeId: "eu-1", ServerId: "s1", State: "start_failed"}); err != nil {
		t.Fatalf("ReportState: %v", err)
	}
	heartbeatState(t, srv, "eu-1", "s1", "start_failed")
	if len(calls.failed) != 1 || calls.failed[0] != "s1" {
		t.Fatalf("failed = %v, want [s1] exactly once across both RPCs", calls.failed)
	}
}

// Task 16b fix round 1, I2: a held rename (or a move) on a FROZEN account must
// answer "moving", not "frozen" — the agent's reconciler asks AuthorizeWake
// before it reprovisions a missing container, and only "moving"/"unknown"
// stop it. A frozen account's container is still recreated (that is not a
// wake); a held id's must not be.
func TestAuthorizeWakeMovingWinsOverFrozen(t *testing.T) {
	srv := clustersvc.NewControlServer(fakeGates{serverExists: true, account: "acc1", balance: true, email: true, frozen: true, moving: map[string]bool{"s1": true}}, nil, nil, nil, nil, nil, nil)
	resp, err := srv.AuthorizeWake(context.Background(), &clusterv1.AuthorizeWakeRequest{ServerId: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Ok || resp.Reason != "moving" {
		t.Fatalf("got %+v, want ok=false reason=moving (a held id on a frozen account)", resp)
	}
}
