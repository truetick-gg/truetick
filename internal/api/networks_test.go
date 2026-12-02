package api

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeNetworks is an in-memory NetworksStore for the network RPC tests —
// network-ROW CRUD (CreateNetwork/ListNetworksByAccount/NetworkExistsForProxy)
// PLUS the per-node proxy-membership reads/writes (AddProxyToNetwork/
// NetworkProxyForNode/ListNetworkProxies, task-6, 2026-08-15 spec) since those
// stay on NetworksStore in production too — see the doc comment on the real
// interface in networks.go (narrowed by review fix-round I3: the repush gap
// only closes for a node with no backends yet; a node that already has
// backends attached needs task 8's BackendsOnNode repush when its proxy
// changes, not implemented here). task-6 fix wave I1 moved the
// server-ROW-mutating methods (SetServerNetwork, DeleteNetworkCascade) onto
// fakeCache instead (mirrors production: those repush the affected server's
// spec through registry.Cache); AddProxyToNetwork is a server-row mutation
// too (servers.network_id) but stays here regardless, matching production.
//
// fakeNetworks.nets is handed to newNetworksTestService's fakeCache as a
// SHARED map (not a copy) so fakeCache.DeleteNetworkCascade's ownership check
// sees the exact same rows fakeNetworks.CreateNetwork/ListNetworksByAccount
// do; fakeNetworks.servers is likewise wired to the SAME fc.m map so
// AddProxyToNetwork/NetworkProxyForNode/ListNetworkProxies see the exact same
// server rows AttachServer/DetachServer (fakeCache) mutate — mirroring
// production, where s.networks and s.cache both ultimately read/write the
// same `servers`/`server_networks` tables through *store.Store.
type fakeNetworks struct {
	nets map[string]store.Network
	// servers is wired to fakeCache.m by newNetworksTestService (see doc
	// above) — AddProxyToNetwork/NetworkProxyForNode/ListNetworkProxies read
	// and write server rows (servers.network_id) the same way the real
	// store's does via the WHERE type='VELOCITY' UPDATE.
	servers map[string]store.Server
	// createErr, when set, is returned by CreateNetwork instead of doing the
	// insert — lets a test simulate the store hitting
	// server_networks_proxy_server_id_idx's unique-violation path (e.g.
	// store.ErrProxyAlreadyAnchored) independently of NetworkExistsForProxy's
	// fast-path check, the same way a real concurrent race would (both
	// callers' fast-path checks pass, one insert wins, the other gets the
	// typed error). Mirrors fakeCache.createErr (service_test.go).
	createErr error
	// backendsOnNodeErr, when set, is returned by BackendsOnNode instead of a
	// scan — lets a test simulate a store failure AFTER AddProxyToNetwork has
	// already committed (review round 1, Important I-2: AttachProxy's audit
	// event must survive that failure, since the attach itself already
	// happened).
	backendsOnNodeErr error
}

func newFakeNetworks() *fakeNetworks {
	return &fakeNetworks{nets: map[string]store.Network{}}
}

// CreateNetwork mirrors the real store's atomic contract (task-6, 2026-08-15
// spec correction): the creating proxy becomes a member of its own network
// in the same call, not a separate step a caller could forget or a crash
// could interrupt. addProxyLocked failing here (e.g. proxyServerID isn't a
// VELOCITY row in f.servers) rolls the network insert back too, same as the
// real store.CreateNetwork's transaction.
func (f *fakeNetworks) CreateNetwork(ctx context.Context, id, accountID, proxyServerID, region string) (store.Network, error) {
	if f.createErr != nil {
		return store.Network{}, f.createErr
	}
	n := store.Network{ID: id, AccountID: accountID, ProxyServerID: proxyServerID, Region: region, CreatedAt: time.Now()}
	f.nets[id] = n
	if err := f.AddProxyToNetwork(ctx, proxyServerID, id); err != nil {
		delete(f.nets, id)
		return store.Network{}, err
	}
	return n, nil
}

func (f *fakeNetworks) ListNetworksByAccount(_ context.Context, accountID string) ([]store.Network, error) {
	var out []store.Network
	for _, n := range f.nets {
		if n.AccountID == accountID {
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *fakeNetworks) NetworkExistsForProxy(_ context.Context, proxyServerID string) (bool, error) {
	for _, n := range f.nets {
		if n.ProxyServerID == proxyServerID {
			return true, nil
		}
	}
	return false, nil
}

// AddProxyToNetwork mirrors the real store's UPDATE ... WHERE type='VELOCITY'
// AND a network_id predicate that only matches a blank network_id or one
// already equal to networkID (networks.go/query.sql, task-6 review
// fix-round, Critical) plus the per-node unique index
// (migration 0066's server_networks_proxy_per_node_idx): a network holds at
// most one proxy per node, AND a proxy already claimed by a DIFFERENT
// network can never be silently reassigned here. Before the
// srv.NetworkID != "" && != networkID check below existed, this fake (like
// the real store's UPDATE before the same fix) overwrote NetworkID
// unconditionally — reproduced and confirmed red by
// TestFakeNetworksAddProxyToNetworkRefusesToStealFromAnotherNetwork /
// TestCreateNetworkRefusesToStealProxyFromAnotherNetwork before this fix
// landed.
func (f *fakeNetworks) AddProxyToNetwork(_ context.Context, proxyServerID, networkID string) error {
	srv, ok := f.servers[proxyServerID]
	if !ok || srv.Type != "VELOCITY" {
		return store.ErrProxyNotUpdated
	}
	if srv.NetworkID != "" && srv.NetworkID != networkID {
		return store.ErrProxyInOtherNetwork
	}
	for id, other := range f.servers {
		if id != proxyServerID && other.Type == "VELOCITY" && other.NetworkID == networkID && other.NodeID == srv.NodeID {
			return store.ErrProxyAlreadyOnNode
		}
	}
	srv.NetworkID = networkID
	f.servers[proxyServerID] = srv
	return nil
}

// NetworkProxyForNode mirrors the real store's per-node derivation: the id of
// networkID's VELOCITY member on nodeID, or "" (not an error) if there is
// none.
func (f *fakeNetworks) NetworkProxyForNode(_ context.Context, networkID, nodeID string) (string, error) {
	for _, srv := range f.servers {
		if srv.Type == "VELOCITY" && srv.NetworkID == networkID && srv.NodeID == nodeID {
			return srv.ID, nil
		}
	}
	return "", nil
}

// ListNetworkProxies mirrors the real store's panel listing: every VELOCITY
// member of networkID, and nothing else.
func (f *fakeNetworks) ListNetworkProxies(_ context.Context, networkID string) ([]string, error) {
	var out []string
	for id, srv := range f.servers {
		if srv.Type == "VELOCITY" && srv.NetworkID == networkID {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// BackendsOnNode mirrors the real store's query.sql predicate: every
// non-VELOCITY member of networkID whose node_id is nodeID, ordered by id
// (task 8, proxyHasBackends / AttachProxy's post-write repush).
func (f *fakeNetworks) BackendsOnNode(_ context.Context, networkID, nodeID string) ([]string, error) {
	if f.backendsOnNodeErr != nil {
		return nil, f.backendsOnNodeErr
	}
	var out []string
	for id, srv := range f.servers {
		if srv.Type != "VELOCITY" && srv.NetworkID == networkID && srv.NodeID == nodeID {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// SetNetworkAuthMode mirrors the real store's plain UPDATE (task 6): no
// membership predicate, no mode validation — mode validity is the API
// layer's job (internal/api/networks.go's SetNetworkAuthMode), not the
// store's, same division AddProxyToNetwork's callers already respect for
// their own guards. A network id that doesn't exist is a silent no-op,
// mirroring a real UPDATE ... WHERE id = $1 matching zero rows.
func (f *fakeNetworks) SetNetworkAuthMode(_ context.Context, networkID, mode string) error {
	n, ok := f.nets[networkID]
	if !ok {
		return nil
	}
	n.AuthMode = mode
	f.nets[networkID] = n
	return nil
}

// ListNetworkServers mirrors the real store's union-of-every-member query
// (task 6): every server whose network_id is networkID, proxy or backend,
// on any node — unlike ListNetworkProxies (VELOCITY only) and BackendsOnNode
// (one node only), the whole-network repush SetNetworkAuthMode needs the
// full membership.
func (f *fakeNetworks) ListNetworkServers(_ context.Context, networkID string) ([]string, error) {
	var out []string
	for id, srv := range f.servers {
		if srv.NetworkID == networkID {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// newNetworksTestService wires a Service with fakeCache/fakeNetworks sharing
// one server map AND one network map (see fakeNetworks's doc), and a
// two-region node registry (na-1/eu-1) so regionForNode has something to
// resolve.
func newNetworksTestService() (*Service, *fakeCache, *fakeNetworks) {
	fn := newFakeNetworks()
	fc := &fakeCache{m: map[string]store.Server{}, nets: fn.nets}
	fn.servers = fc.m
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNetworksStore(fn)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "eu-1", Region: "eu", State: "active"},
	})
	// AttachServer allocates from this range (task-3, ADR-0050 phase 1b);
	// every network test gets a valid, non-zero range unless it explicitly
	// wants to exercise exhaustion.
	svc.SetNetworkPortRange(33000, 33999)
	return svc, fc, fn
}

// TestCreateNetworkRequiresOwnVelocityProxy covers the task-6 brief's core
// CreateNetwork guard: only an owned proxy of type VELOCITY may anchor a
// network. A foreign proxy is masked as NotFound (no cross-tenant existence
// leak, mirrors ownServer); a non-VELOCITY proxy is InvalidArgument.
func TestCreateNetworkRequiresOwnVelocityProxy(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["proxy-a"] = store.Server{ID: "proxy-a", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1"}
	fc.m["paper-a"] = store.Server{ID: "paper-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}

	// Foreign proxy: acc-B calling with acc-A's proxy id.
	if _, err := svc.CreateNetwork(ownerCtx("acc-B"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign proxy: want NotFound, got %v", err)
	}
	// Non-VELOCITY proxy, owned.
	if _, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "paper-a"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("non-VELOCITY proxy: want InvalidArgument, got %v", err)
	}
	// Missing proxy id.
	if _, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing proxy: want NotFound, got %v", err)
	}
}

// TestCreateNetworkSuccess covers the happy path: region is derived from the
// proxy's node, and the returned Network carries the caller's account.
func TestCreateNetworkSuccess(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	fc.m["proxy-a"] = store.Server{ID: "proxy-a", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}

	got, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"})
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	if got.AccountId != "acc-A" || got.ProxyServerId != "proxy-a" || got.Region != "eu" {
		t.Fatalf("CreateNetwork response = %+v, want account=acc-A proxy=proxy-a region=eu", got)
	}
	if got.Id == "" {
		t.Fatal("CreateNetwork returned an empty network id")
	}
	if _, ok := fn.nets[got.Id]; !ok {
		t.Fatal("network was not persisted in the store")
	}
	// task-6 hole-fix (2026-08-15 spec correction): the creating proxy must be
	// a real per-node member of its own network from the moment it's created,
	// not just the legacy anchor column — otherwise the very next AttachProxy/
	// AttachServer call on this same node would refuse with "no proxy on this
	// node yet" moments after the owner created the network on exactly this
	// proxy.
	if len(got.ProxyServerIds) != 1 || got.ProxyServerIds[0] != "proxy-a" {
		t.Fatalf("CreateNetwork response ProxyServerIds = %v, want exactly [proxy-a]", got.ProxyServerIds)
	}
}

// TestCreateNetworkProxyAlreadyAnchorsNetwork covers the task-6 fix wave I2
// guard: a proxy may anchor at most one network — a second CreateNetwork
// call on the same already-networked proxy must be rejected (ambiguous for
// the 1b resolver: which network does a join through this proxy belong to?).
// Deleting the first network must free the proxy up again.
func TestCreateNetworkProxyAlreadyAnchorsNetwork(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["proxy-a"] = store.Server{ID: "proxy-a", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat"}

	first, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"})
	if err != nil {
		t.Fatalf("first CreateNetwork: %v", err)
	}

	_, err = svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("second CreateNetwork on same proxy: want AlreadyExists, got %v", err)
	}

	// Deleting the first network frees the proxy up for a new one.
	if _, err := svc.DeleteNetwork(ownerCtx("acc-A"), &pb.DeleteNetworkRequest{Id: first.Id}); err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}
	if _, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"}); err != nil {
		t.Fatalf("CreateNetwork after freeing the proxy: %v", err)
	}
}

// TestCreateNetworkStoreRaceMapsToAlreadyExists covers the TOCTOU fix
// (task-6 re-review "Important" finding): CreateNetwork's
// NetworkExistsForProxy fast-path check is not race-safe on its own — two
// concurrent CreateNetwork calls for the same proxy can both pass it before
// either insert lands. This simulates exactly that: the fast-path check
// still says "no network yet" (fn.nets is empty), but the store-level insert
// itself reports the race loss via store.ErrProxyAlreadyAnchored (as the
// real store now does on the server_networks_proxy_server_id_idx unique
// violation, migration 0053). The API layer must map that typed error to
// the same AlreadyExists the fast path gives in the non-racing case, not an
// opaque Internal error.
func TestCreateNetworkStoreRaceMapsToAlreadyExists(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	fc.m["proxy-a"] = store.Server{ID: "proxy-a", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat"}
	fn.createErr = store.ErrProxyAlreadyAnchored

	_, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("store-level race loss: want AlreadyExists, got %v", err)
	}
}

// TestCreateNetworkRequiresOwnerRole: a MEMBER (not owner) of the proxy's
// account must be rejected — creating a network gates which backends are
// reachable through it, so member-level access is not enough.
func TestCreateNetworkRequiresOwnerRole(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["proxy-a"] = store.Server{ID: "proxy-a", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat"}
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-A": {"member-u": "member", "owner-u": "owner"}}}
	svc.members = fm

	if _, err := svc.CreateNetwork(userCtx("acc-A", "member-u"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member role: want PermissionDenied, got %v", err)
	}
	if _, err := svc.CreateNetwork(userCtx("acc-A", "owner-u"), &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"}); err != nil {
		t.Fatalf("owner role: unexpected error %v", err)
	}
}

// seedNetwork is a test helper: creates a VELOCITY proxy in fc and a network
// anchored on it via fn, both owned by accountID in region.
func seedNetwork(t *testing.T, fc *fakeCache, fn *fakeNetworks, accountID, proxyID, region string) store.Network {
	t.Helper()
	fc.m[proxyID] = store.Server{ID: proxyID, AccountID: accountID, Type: "VELOCITY", NodeID: region + "-1"}
	n, err := fn.CreateNetwork(context.Background(), "net-"+proxyID, accountID, proxyID, region)
	if err != nil {
		t.Fatalf("seedNetwork: %v", err)
	}
	return n
}

// TestAttachServerRegionSpanningNetworkSucceedsViaNodeProxy replaces
// TestAttachServerRegionMismatch (task-7, 2026-08-16): that test enforced the
// design spec §2 "сеть в одном регионе" guard by asserting FailedPrecondition
// whenever the backend's region (via regionForNode) differed from the
// network's single net.Region field. That field is fixed once, at
// CreateNetwork time, from whichever proxy anchored the network — it was
// never updated when a SECOND proxy in a different region later joined the
// same network via AttachProxy (task-6). So under the multi-region model the
// old check no longer expresses "is this backend actually routable" — it
// only proves "does this node's region match the FIRST proxy's region",
// which a real cross-region network violates by design. The true axis was
// always the node (Velocity forwarding is node-local, task-3): once a
// network has a proxy on the backend's own node, the attach must succeed no
// matter what net.Region says, or the fix from task-6 (multiple proxies,
// multiple regions, one network) can never actually be used end to end.
// This is a genuine axis flip (old: FailedPrecondition, new: success for the
// exact same kind of cross-region fixture) carrying a Test-Oracle-Change
// trailer (ADR-0056) on the commit, not merely a relaxed assertion — see the
// task-7 report for the full reasoning.
//
// TestAttachServerRequiresProxyOnSameNode (below) covers the refusal side:
// a node with NO network proxy at all, cross-region or not, still refuses.
func TestAttachServerRegionSpanningNetworkSucceedsViaNodeProxy(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na") // net.Region = "na", proxy-na's NodeID = "na-1"
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	if _, err := svc.AttachProxy(ownerCtx("acc-A"), &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "proxy-eu"}); err != nil {
		t.Fatalf("AttachProxy: eu-1 joining the same network as a second, different-region proxy: %v", err)
	}
	fc.m["backend-eu"] = store.Server{ID: "backend-eu", AccountID: "acc-A", Type: "PAPER", NodeID: "eu-1"}

	attached, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-eu", Private: true})
	if err != nil {
		t.Fatalf("attach on a node with its own network proxy, despite net.Region=%q: %v", net.Region, err)
	}
	if attached.NetworkId != net.ID {
		t.Fatalf("attached server = %+v, want NetworkId=%q", attached, net.ID)
	}
}

// TestAttachServerProxyCannotAttachToItself: the proxy anchoring a network
// must not also be attachable to it as a backend. The proxy's Type is
// flipped to non-VELOCITY (simulating a post-create version/type change
// that slipped past the UpdateServerVersion network guard, or a
// pre-existing row) so the assertion actually exercises the standalone
// self-attach guard (networks.go, task-7 review fix wave) rather than
// passing incidentally through the VELOCITY-backend guard above it.
func TestAttachServerProxyCannotAttachToItself(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	proxy := fc.m["proxy-a"]
	proxy.Type = "PAPER"
	fc.m["proxy-a"] = proxy

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "proxy-a", Private: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("proxy self-attach: want FailedPrecondition, got %v", err)
	}
}

// TestAttachServerRejectsVelocityBackend covers the task-6 fix wave M2 guard:
// a VELOCITY server must not be attachable as a backend to ANY network, not
// just its own — before this fix only the self-attach case (srv.ID ==
// net.ProxyServerID) was blocked, so a DIFFERENT proxy owned by the same
// account could still be attached as if it were a normal backend.
// public_join_disabled on a proxy is meaningless.
func TestAttachServerRejectsVelocityBackend(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["proxy-b"] = store.Server{ID: "proxy-b", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1"}

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "proxy-b", Private: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("attach a different VELOCITY proxy as backend: want FailedPrecondition, got %v", err)
	}
	if fc.m["proxy-b"].NetworkID != "" {
		t.Fatalf("proxy-b was attached despite the guard: %+v", fc.m["proxy-b"])
	}
}

// TestAttachServerRejectsIneligibleBackendType covers finding N3 (spec §3.3a,
// "Поправка спеки 2026-08-17"): before this guard, AttachServer only checked
// srv.Type != "VELOCITY" — a VANILLA/FABRIC/FORGE/NEOFORGE/PUMPKIN/empty-type
// server could be attached successfully, and only failed hours or days later,
// at the NEXT wake, when provision's backend render refuses the type
// (networkconfig.go). Under scale-to-zero that refusal lands on a player
// trying to join, not on the owner making the decision. The gate now runs the
// same provision.NetworkBackendEligible predicate the render uses, at attach
// time, so the refusal is loud and immediate instead of silent and deferred.
//
// Asserts all three symptoms the brief calls out: the RPC itself fails
// FailedPrecondition, the server row picks up neither NetworkID nor a
// NetworkPort (nothing committed), and the network's ConfigChangedAt marker
// — which AttachServerToNetwork bumps on a real attach (store's
// TouchNetworkConfigChanged, migration 0068) — never moves, because the gate
// must return before the cache/store write is ever reached.
func TestAttachServerRejectsIneligibleBackendType(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	stamp := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
	n := fn.nets[net.ID]
	n.ConfigChangedAt = stamp
	fn.nets[net.ID] = n
	fc.m["backend-fabric"] = store.Server{ID: "backend-fabric", AccountID: "acc-A", Type: "FABRIC", NodeID: "na-1"}

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-fabric", Private: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("attach a FABRIC backend: want FailedPrecondition, got %v", err)
	}
	if fc.m["backend-fabric"].NetworkID != "" {
		t.Fatalf("backend-fabric got a NetworkID despite the guard: %+v", fc.m["backend-fabric"])
	}
	if fc.m["backend-fabric"].NetworkPort != 0 {
		t.Fatalf("backend-fabric got a network port despite the guard: %+v", fc.m["backend-fabric"])
	}
	if !fn.nets[net.ID].ConfigChangedAt.Equal(stamp) {
		t.Fatalf("network ConfigChangedAt moved from %v to %v — nothing should have been written", stamp, fn.nets[net.ID].ConfigChangedAt)
	}
}

// TestAttachServerAcceptsPaperFamilyBackendTypes is the success-side control
// for TestAttachServerRejectsIneligibleBackendType: PAPER and PURPUR are
// exactly the types provision.NetworkBackendEligible allows (they read
// config/paper-global.yml's proxies.velocity block), and the new gate must
// not touch either — attach succeeds precisely as it did before N3's fix.
func TestAttachServerAcceptsPaperFamilyBackendTypes(t *testing.T) {
	for _, typ := range []string{"PAPER", "PURPUR"} {
		t.Run(typ, func(t *testing.T) {
			svc, fc, fn := newNetworksTestService()
			net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
			id := "backend-" + typ
			fc.m[id] = store.Server{ID: id, AccountID: "acc-A", Type: typ, NodeID: "na-1"}

			attached, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: id, Private: true})
			if err != nil {
				t.Fatalf("attach a %s backend: %v", typ, err)
			}
			if attached.NetworkId != net.ID {
				t.Fatalf("attached server = %+v, want NetworkId=%q", attached, net.ID)
			}
			if fc.m[id].NetworkID != net.ID {
				t.Fatalf("underlying row not updated: %+v", fc.m[id])
			}
		})
	}
}

// TestAttachServerCrossAccountNetworkRejected: a caller cannot attach their
// OWN server to ANOTHER account's network, even though ownServer alone would
// pass — ownNetwork must independently gate the network side.
func TestAttachServerCrossAccountNetworkRejected(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-b"] = store.Server{ID: "backend-b", AccountID: "acc-B", Type: "PAPER", NodeID: "na-1"}

	_, err := svc.AttachServer(ownerCtx("acc-B"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-b", Private: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("cross-account network attach: want NotFound, got %v", err)
	}
}

// TestAttachDetachServerRoundTrip covers the happy path end to end: attach
// sets NetworkId + PublicJoinDisabled + a NetworkPort > 0 (task-3, ADR-0050
// phase 1b port-routing) on the returned (and re-fetched) Server; detach
// clears all three.
func TestAttachDetachServerRoundTrip(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}

	attached, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a", Private: true})
	if err != nil {
		t.Fatalf("AttachServer: %v", err)
	}
	if attached.NetworkId != net.ID || !attached.PublicJoinDisabled {
		t.Fatalf("attached server = %+v, want NetworkId=%q PublicJoinDisabled=true", attached, net.ID)
	}
	if attached.NetworkPort <= 0 {
		t.Fatalf("attached server NetworkPort = %d, want > 0", attached.NetworkPort)
	}
	if fc.m["backend-a"].NetworkID != net.ID || fc.m["backend-a"].NetworkPort != int(attached.NetworkPort) {
		t.Fatalf("underlying row not updated: %+v", fc.m["backend-a"])
	}

	detached, err := svc.DetachServer(ownerCtx("acc-A"), &pb.DetachServerRequest{NetworkId: net.ID, ServerId: "backend-a"})
	if err != nil {
		t.Fatalf("DetachServer: %v", err)
	}
	if detached.NetworkId != "" || detached.PublicJoinDisabled {
		t.Fatalf("detached server = %+v, want NetworkId=\"\" PublicJoinDisabled=false", detached)
	}
	if detached.NetworkPort != 0 {
		t.Fatalf("detached server = %+v, want NetworkPort=0", detached)
	}
	if fc.m["backend-a"].NetworkPort != 0 {
		t.Fatalf("underlying row NetworkPort not released: %+v", fc.m["backend-a"])
	}
	// Detaching again (already detached) must NotFound, not silently succeed.
	if _, err := svc.DetachServer(ownerCtx("acc-A"), &pb.DetachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); status.Code(err) != codes.NotFound {
		t.Fatalf("double detach: want NotFound, got %v", err)
	}
}

// TestAttachServerSameNodeGuard covers phase 1b's node-locality restriction
// (task-3 brief): a backend must run on the SAME node as one of the
// network's proxies — Velocity edge port routing is node-local (config's
// dataPlane.networkPortRange is per-node), so a proxy on na-1 cannot forward
// to a backend container living on na-2 even though both report region "na"
// via regionForNode's naming-convention fallback (no SetNodeRegistry entry
// needed for "na-2" to resolve to region "na"). As of task-7 (2026-08-16)
// this node check is the ONLY gate AttachServer applies here — there is no
// separate region check anymore (region proved not to be an independent
// axis once a network can hold proxies on more than one node/region; see
// TestAttachServerRegionSpanningNetworkSucceedsViaNodeProxy).
func TestAttachServerSameNodeGuard(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na") // proxy-a's NodeID = "na-1" (seedNetwork's convention)
	fc.m["backend-na2"] = store.Server{ID: "backend-na2", AccountID: "acc-A", Type: "PAPER", NodeID: "na-2"}

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-na2", Private: true})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("cross-node (same region) attach: want FailedPrecondition, got %v", err)
	}
	if fc.m["backend-na2"].NetworkID != "" {
		t.Fatalf("backend-na2 was attached despite the same-node guard: %+v", fc.m["backend-na2"])
	}

	// Same node ("na-1") must succeed.
	fc.m["backend-na1"] = store.Server{ID: "backend-na1", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}
	if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-na1", Private: true}); err != nil {
		t.Fatalf("same-node attach: unexpected error %v", err)
	}
}

// TestAttachServerPortsExhaustedIsResourceExhausted covers the store.
// ErrNetworkPortsExhausted → codes.ResourceExhausted mapping (task-3 brief):
// once every port in the configured range is already allocated to some
// server, a further AttachServer must fail honestly instead of allocating a
// bogus port or crashing.
func TestAttachServerPortsExhaustedIsResourceExhausted(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	svc.SetNetworkPortRange(33000, 33000) // exactly one slot on this node
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["taken"] = store.Server{ID: "taken", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkPort: 33000}
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a", Private: true})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("attach with exhausted port range: want ResourceExhausted, got %v", err)
	}
	if fc.m["backend-a"].NetworkID != "" {
		t.Fatalf("backend-a was attached despite the exhausted range: %+v", fc.m["backend-a"])
	}
}

// TestAttachServerRequiresProxyOnSameNode covers task-7's core replacement
// guard: a backend attaches only where the network has a per-node proxy on
// that EXACT node — region is no longer the axis (a region can span nodes,
// e.g. na-1 plus a na-2 burst node), and the refusal must name where the
// network's proxies actually live, or the owner has no way to act on it
// besides filing a support ticket (task-7 brief, 2026-08-16).
func TestAttachServerRequiresProxyOnSameNode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "px-eu", "eu") // px-eu's NodeID = "eu-1"
	fc.m["b-na"] = store.Server{ID: "b-na", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "b-na"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("backend on a node with no proxy: want FailedPrecondition, got %v", err)
	}
	if !strings.Contains(err.Error(), "eu-1") {
		t.Fatalf("refusal must name where the network's proxies live, got %q", err.Error())
	}
	if fc.m["b-na"].NetworkID != "" {
		t.Fatalf("b-na was attached despite the guard: %+v", fc.m["b-na"])
	}
}

// TestAttachServerNoProxiesAtAllIsHonestlyEmpty covers describeProxyNodes's
// empty case: a network with zero proxy members (should not exist in
// practice post task-6's atomic CreateNetwork membership, but a pre-task-6
// row or a future bug could still produce one) must not print an empty or
// malformed proxies list in the refusal — an honest "none yet" beats
// fabricating or omitting a claim about where proxies live (project rule 6).
func TestAttachServerNoProxiesAtAllIsHonestlyEmpty(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	// Seed a network row directly (bypassing seedNetwork/CreateNetwork, which
	// always enrolls the anchor proxy as a member) so it legitimately has no
	// per-node proxy members at all.
	fn.nets["net-empty"] = store.Network{ID: "net-empty", AccountID: "acc-A", ProxyServerID: "", Region: "na", CreatedAt: time.Now()}
	fc.m["b-na"] = store.Server{ID: "b-na", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}

	_, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: "net-empty", ServerId: "b-na"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("backend on a network with no proxies at all: want FailedPrecondition, got %v", err)
	}
	if !strings.Contains(err.Error(), "none yet") {
		t.Fatalf("refusal must honestly say there are no proxies yet, got %q", err.Error())
	}
}

// TestListNetworksScopedToCallerAccount: ListNetworks must never leak another
// account's networks.
func TestListNetworksScopedToCallerAccount(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	seedNetwork(t, fc, fn, "acc-B", "proxy-b", "na")

	resp, err := svc.ListNetworks(ownerCtx("acc-A"), &pb.ListNetworksRequest{})
	if err != nil {
		t.Fatalf("ListNetworks: %v", err)
	}
	if len(resp.Networks) != 1 || resp.Networks[0].AccountId != "acc-A" {
		t.Fatalf("ListNetworks acc-A = %+v, want exactly one acc-A network", resp.Networks)
	}
}

// TestDeleteNetworkDetachesMembers: deleting a network must clear every
// attached server's network_id/public_join_disabled (task-5 review mandate),
// and a delete of a network the caller does not own must be NotFound and
// leave everything untouched.
func TestDeleteNetworkDetachesMembers(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}
	if _, err := svc.AttachServer(ownerCtx("acc-A"), &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a", Private: true}); err != nil {
		t.Fatalf("AttachServer: %v", err)
	}

	// Foreign delete attempt: NotFound, and must not touch the real network.
	if _, err := svc.DeleteNetwork(ownerCtx("acc-B"), &pb.DeleteNetworkRequest{Id: net.ID}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign delete: want NotFound, got %v", err)
	}
	if fc.m["backend-a"].NetworkID != net.ID {
		t.Fatalf("foreign delete attempt detached a real member: %+v", fc.m["backend-a"])
	}

	if _, err := svc.DeleteNetwork(ownerCtx("acc-A"), &pb.DeleteNetworkRequest{Id: net.ID}); err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}
	if fc.m["backend-a"].NetworkID != "" || fc.m["backend-a"].PublicJoinDisabled {
		t.Fatalf("backend not detached by DeleteNetwork: %+v", fc.m["backend-a"])
	}
	resp, err := svc.ListNetworks(ownerCtx("acc-A"), &pb.ListNetworksRequest{})
	if err != nil {
		t.Fatalf("ListNetworks: %v", err)
	}
	if len(resp.Networks) != 0 {
		t.Fatalf("network still listed after delete: %+v", resp.Networks)
	}
}

// TestDeleteServerBlockedWithBackendOnNode covers task-5 review mandate c: a
// VELOCITY proxy with a backend on its node cannot be deleted out from under
// it (proxyBlocksRemoval's proxyHasBackends half — task 8, review fix round
// 1). SUPERSEDES the pre-task-8 version of this test (Test-Oracle-Change,
// see task-8-report.md), which asserted the OLD, broader rule — blocked by
// the mere EXISTENCE of a live network, even with zero backends attached.
// Deleting the network (which cascade-detaches the backend too) must unblock
// it.
func TestDeleteServerBlockedWithBackendOnNode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID}
	ctx := ownerCtx("acc-A")

	if _, err := svc.DeleteServer(ctx, &pb.DeleteServerRequest{Id: "proxy-a"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("delete proxy with a backend on its node: want FailedPrecondition, got %v", err)
	}
	if _, ok := fc.m["proxy-a"]; !ok {
		t.Fatal("proxy was deleted despite the guard")
	}

	if _, err := svc.DeleteNetwork(ctx, &pb.DeleteNetworkRequest{Id: net.ID}); err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}
	if _, err := svc.DeleteServer(ctx, &pb.DeleteServerRequest{Id: "proxy-a"}); err != nil {
		t.Fatalf("delete proxy after network (and its backend) gone: %v", err)
	}
}

// TestDeleteServerBlockedForAnchorWithEmptyNode covers proxyBlocksRemoval's
// SECOND, independent reason (task 8, review fix round 1, Critical — found
// on a live schema: goose to 0066, then `DELETE FROM servers WHERE
// id='proxy-a'`): proxy-a is the network's PERMANENT anchor
// (server_networks.proxy_server_id, `ON DELETE CASCADE`, never updated after
// CreateNetwork), and its own node has ZERO backends — the common
// multi-region shape, where the anchor's node is often empty and every real
// backend lives behind a DIFFERENT proxy in another region. proxyHasBackends
// alone (task 8's first cut) would have allowed this delete, cascading the
// WHOLE server_networks row away and silently orphaning every other member.
// This must stay refused, and the refusal text must say what to do
// differently from the backends case: delete the network, not detach a
// backend (there is none to detach).
func TestDeleteServerBlockedForAnchorWithEmptyNode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	ctx := ownerCtx("acc-A")

	_, err := svc.DeleteServer(ctx, &pb.DeleteServerRequest{Id: "proxy-a"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("delete an empty-node anchor: want FailedPrecondition, got %v", err)
	}
	// "anchors a network", not the weaker "network" (final review #5, minor):
	// proxyHasBackends' own refusal text also contains the word "network"
	// ("...backends on its node; detach them (or delete the network)
	// first"), so the old substring check couldn't actually distinguish the
	// two refusal branches this test exists to tell apart.
	if !strings.Contains(err.Error(), "anchors a network") {
		t.Fatalf("refusal must point at the network, not backends: %v", err)
	}
	if _, ok := fc.m["proxy-a"]; !ok {
		t.Fatal("anchor was deleted despite the guard")
	}
}

// TestDeleteServerAllowedForNonAnchorProxyWithoutBackends is the case
// proxyBlocksRemoval must NOT block: proxy-eu joined net's SECOND node via
// AttachProxy (task-6) — it is a real per-node member but NOT the network's
// anchor (net.ProxyServerID still names proxy-na) — and has zero backends on
// its own node. Deleting it neither strands a backend nor cascades the
// network row away, so it must succeed (M-1, review fix round 1: assert the
// row is actually gone from the fake, not just that err == nil — a silent
// no-op regression would pass an err-only check).
func TestDeleteServerAllowedForNonAnchorProxyWithoutBackends(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{ServerId: "proxy-eu", NetworkId: net.ID}); err != nil {
		t.Fatalf("AttachProxy: %v", err)
	}

	if _, err := svc.DeleteServer(ctx, &pb.DeleteServerRequest{Id: "proxy-eu"}); err != nil {
		t.Fatalf("delete non-anchor proxy without backends: %v", err)
	}
	if _, ok := fc.m["proxy-eu"]; ok {
		t.Fatal("proxy-eu still present after a successful delete (silent no-op)")
	}
	if _, ok := fn.nets[net.ID]; !ok {
		t.Fatal("the network itself must survive deleting a non-anchor member")
	}
}

// TestDeleteServerBlockedForNonAnchorProxyWithBackends is the regression the
// review praised task 8 for fixing and this test protects going forward: the
// OLD guard (NetworkExistsForProxy alone) only ever protected the network's
// literal anchor column — a proxy added later via AttachProxy, even with
// real backends depending on it, was deletable before task 8. proxy-eu here
// is deliberately NOT the anchor (proxy-na is), so only the proxyHasBackends
// half of proxyBlocksRemoval can catch this.
func TestDeleteServerBlockedForNonAnchorProxyWithBackends(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{ServerId: "proxy-eu", NetworkId: net.ID}); err != nil {
		t.Fatalf("AttachProxy: %v", err)
	}
	fc.m["backend-eu"] = store.Server{ID: "backend-eu", AccountID: "acc-A", Type: "PAPER", NodeID: "eu-1", NetworkID: net.ID}

	if _, err := svc.DeleteServer(ctx, &pb.DeleteServerRequest{Id: "proxy-eu"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("delete non-anchor proxy with a backend on its node: want FailedPrecondition, got %v", err)
	}
	if _, ok := fc.m["proxy-eu"]; !ok {
		t.Fatal("non-anchor proxy was deleted despite having a backend on its node")
	}
}

// TestUpdateServerVersionBlockedWithBackendOnNode: symmetric to
// TestDeleteServerBlockedWithBackendOnNode via a different door — a VELOCITY
// proxy with a backend on its node must not be switchable away from VELOCITY
// out from under it either, since that would orphan the backend exactly as a
// delete would (task-7 review, proxyBlocksRemoval's proxyHasBackends half).
// SUPERSEDES the pre-task-8 version of this test (Test-Oracle-Change, see
// task-8-report.md), which blocked on mere network existence regardless of
// backends. Deleting the network (cascade-detaching the backend) unblocks
// the change.
func TestUpdateServerVersionBlockedWithBackendOnNode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID}
	ctx := ownerCtx("acc-A")

	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "proxy-a", Type: "PAPER", Version: "1.21.4"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("type change away from VELOCITY with a backend on its node: want FailedPrecondition, got %v", err)
	}
	if fc.m["proxy-a"].Type != "VELOCITY" {
		t.Fatalf("proxy type changed despite the guard: %+v", fc.m["proxy-a"])
	}

	if _, err := svc.DeleteNetwork(ctx, &pb.DeleteNetworkRequest{Id: net.ID}); err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}
	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "proxy-a", Type: "PAPER", Version: "1.21.4"}); err != nil {
		t.Fatalf("type change after network (and its backend) gone: %v", err)
	}
	if fc.m["proxy-a"].Type != "PAPER" {
		t.Fatalf("proxy type did not change after network was deleted: %+v", fc.m["proxy-a"])
	}
}

// TestUpdateServerVersionBlockedForAnchorWithEmptyNode is
// TestDeleteServerBlockedForAnchorWithEmptyNode's UpdateServerVersion
// counterpart (task 8, review fix round 1, Critical): no cascade fires on a
// type change (the row survives), but the network row would still be left
// pointing at a server that's no longer a proxy — the exact case the
// pre-task-8 guard existed to prevent, and proxyHasBackends alone does not
// cover it when the anchor's own node has no backends.
func TestUpdateServerVersionBlockedForAnchorWithEmptyNode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	ctx := ownerCtx("acc-A")

	_, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "proxy-a", Type: "PAPER", Version: "1.21.4"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("retype an empty-node anchor: want FailedPrecondition, got %v", err)
	}
	// "anchors a network", not the weaker "network" — see the identical note
	// on TestDeleteServerBlockedForAnchorWithEmptyNode above (final review #5).
	if !strings.Contains(err.Error(), "anchors a network") {
		t.Fatalf("refusal must point at the network, not backends: %v", err)
	}
	if fc.m["proxy-a"].Type != "VELOCITY" {
		t.Fatalf("anchor type changed despite the guard: %+v", fc.m["proxy-a"])
	}
}

// TestUpdateServerVersionAllowedForNonAnchorProxyWithoutBackends mirrors
// TestDeleteServerAllowedForNonAnchorProxyWithoutBackends: a real per-node
// member that is NOT the network's anchor and has no backends on its own
// node may change type freely.
func TestUpdateServerVersionAllowedForNonAnchorProxyWithoutBackends(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{ServerId: "proxy-eu", NetworkId: net.ID}); err != nil {
		t.Fatalf("AttachProxy: %v", err)
	}

	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "proxy-eu", Type: "PAPER", Version: "1.21.4"}); err != nil {
		t.Fatalf("type change on non-anchor proxy without backends: %v", err)
	}
	if fc.m["proxy-eu"].Type != "PAPER" {
		t.Fatalf("proxy type did not change: %+v", fc.m["proxy-eu"])
	}
}

// TestUpdateServerVersionBlockedForNonAnchorProxyWithBackends mirrors
// TestDeleteServerBlockedForNonAnchorProxyWithBackends: the OLD guard only
// ever protected the anchor column, so a non-anchor proxy with real backends
// behind it was retypeable before task 8 — only proxyHasBackends catches it.
func TestUpdateServerVersionBlockedForNonAnchorProxyWithBackends(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{ServerId: "proxy-eu", NetworkId: net.ID}); err != nil {
		t.Fatalf("AttachProxy: %v", err)
	}
	fc.m["backend-eu"] = store.Server{ID: "backend-eu", AccountID: "acc-A", Type: "PAPER", NodeID: "eu-1", NetworkID: net.ID}

	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "proxy-eu", Type: "PAPER", Version: "1.21.4"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("type change on non-anchor proxy with a backend on its node: want FailedPrecondition, got %v", err)
	}
	if fc.m["proxy-eu"].Type != "VELOCITY" {
		t.Fatalf("non-anchor proxy type changed despite having a backend on its node: %+v", fc.m["proxy-eu"])
	}
}

// TestUpdateServerVersionRejectsIneligibleTypeForNetworkMember covers finding
// N4 (go-fix round 3, "found but NOT fixed": final-go-fix3-report.md): N3
// closed AttachServer's front door — a server can no longer JOIN a network
// with a type the backend render refuses. It never touched this RPC, so an
// already-attached PAPER backend could still reach the identical end state
// (NetworkID != "" with a type provision.NetworkBackendEligible rejects)
// through a SECOND door: retyping in place instead of attaching. Same
// predicate as AttachServer's N3 guard, so the two can never classify a type
// differently; refusal fires here, at the owner's own action, instead of
// silently at the server's next wake (PreStart) — hours or days later under
// scale-to-zero, discovered by a player who can't join.
func TestUpdateServerVersionRejectsIneligibleTypeForNetworkMember(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID}
	ctx := ownerCtx("acc-A")

	_, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "backend-a", Type: "FABRIC", Version: "1.21.4"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("attached PAPER backend retyping to FABRIC: want FailedPrecondition, got %v", err)
	}
	if fc.m["backend-a"].Type != "PAPER" {
		t.Fatalf("backend type changed despite the guard: %+v", fc.m["backend-a"])
	}
}

// TestUpdateServerVersionAllowsEligibleTypeForNetworkMember is the
// success-side control for the N4 guard above: PURPUR is exactly the sibling
// type provision.NetworkBackendEligible allows alongside PAPER, and an
// already-attached member must still be able to switch to it.
func TestUpdateServerVersionAllowsEligibleTypeForNetworkMember(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID}
	ctx := ownerCtx("acc-A")

	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "backend-a", Type: "PURPUR", Version: "1.21.4"}); err != nil {
		t.Fatalf("attached PAPER backend retyping to PURPUR: %v", err)
	}
	if fc.m["backend-a"].Type != "PURPUR" {
		t.Fatalf("backend type did not change: %+v", fc.m["backend-a"])
	}
}

// TestUpdateServerVersionIneligibleTypeGuardDoesNotLeakToServersOutsideANetwork
// is the guard-scope control the N4 fix must not skip: a server with no
// NetworkID at all is free to become any validServerTypes type, exactly as
// before this round. Without this test a guard written as "any ineligible
// type is refused" (dropping the srv.NetworkID != "" condition) would pass
// the two tests above and still be wrong — it would break every ordinary,
// un-networked server's ability to become VANILLA/FABRIC/FORGE/NEOFORGE.
func TestUpdateServerVersionIneligibleTypeGuardDoesNotLeakToServersOutsideANetwork(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["solo"] = store.Server{ID: "solo", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", RamMB: 4096}
	ctx := ownerCtx("acc-A")

	if _, err := svc.UpdateServerVersion(ctx, &pb.UpdateServerVersionRequest{Id: "solo", Type: "FABRIC", Version: "1.21.4"}); err != nil {
		t.Fatalf("un-networked server retyping to FABRIC: %v", err)
	}
	if fc.m["solo"].Type != "FABRIC" {
		t.Fatalf("solo type did not change: %+v", fc.m["solo"])
	}
}

// TestSetServerPlanRefusesMeteredForProxyWithBackends and
// TestSetServerPlanAllowsMeteredForEmptyProxy are lifted from the task-8
// brief's Step 1 (2026-08-15 spec), adapted to this file's real test
// helpers (newNetworksTestService/ownerCtx/fc.m) instead of the brief's
// pseudocode ones (newFakeCache/newSvcForAccount, which don't exist in this
// package). A proxy with backends behind it cannot lose the flat plan: the
// backends stay reachable only through it, so hibernating the proxy strands
// them.
func TestSetServerPlanRefusesMeteredForProxyWithBackends(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat", NetworkID: "net-1"}
	fc.m["b1"] = store.Server{ID: "b1", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: "net-1"}
	ctx := ownerCtx("acc-A")

	if _, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "px", Plan: "metered"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("proxy with backends -> metered: want FailedPrecondition, got %v", err)
	}
	if fc.m["px"].Plan != "flat" {
		t.Fatalf("plan changed despite the guard: %+v", fc.m["px"])
	}
}

// TestSetServerPlanAllowsMeteredForEmptyProxy: the same proxy with NO
// backends may switch freely — the guard protects backends, not proxies.
func TestSetServerPlanAllowsMeteredForEmptyProxy(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat", NetworkID: "net-1"}
	ctx := ownerCtx("acc-A")

	if _, err := svc.SetServerPlan(ctx, &pb.SetServerPlanRequest{Id: "px", Plan: "metered"}); err != nil {
		t.Fatalf("empty proxy -> metered: %v", err)
	}
	if fc.m["px"].Plan != "metered" {
		t.Fatalf("plan did not change: %+v", fc.m["px"])
	}
}

// newAdminNetworksTestService mirrors newNetworksTestService but grants
// fa.roles[adminAcct] == "admin" (see admin_test.go, membersMirroringRoles), for
// AdminSetServerPlan's own door test below. This repo has repeatedly shipped
// a guard that closed one door of a symmetric pair (owner vs admin RPC) and
// left the other open (agent.go vs main.go; cluster-aware backups;
// cluster-aware disk usage) — the fix here lives in the SHARED core
// (setServerPlanLocked) both SetServerPlan and AdminSetServerPlan call, so it
// SHOULD close both doors at once, but only a real call through
// AdminSetServerPlan proves it rather than assuming "by analogy".
func newAdminNetworksTestService() (*Service, *fakeCache, *fakeNetworks) {
	fn := newFakeNetworks()
	fc := &fakeCache{m: map[string]store.Server{}, nets: fn.nets}
	fn.servers = fc.m
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin"}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetNetworksStore(fn)
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "eu-1", Region: "eu", State: "active"},
	})
	svc.SetNetworkPortRange(33000, 33999)
	return svc, fc, fn
}

// TestAdminSetServerPlanRefusesMeteredForProxyWithBackends is the admin-path
// door test task 8's brief demands SEPARATELY from the owner-path test above,
// not "by analogy" with it (see newAdminNetworksTestService's doc).
func TestAdminSetServerPlanRefusesMeteredForProxyWithBackends(t *testing.T) {
	svc, fc, _ := newAdminNetworksTestService()
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat", NetworkID: "net-1"}
	fc.m["b1"] = store.Server{ID: "b1", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: "net-1"}

	if _, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "px", Plan: "metered"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("admin: proxy with backends -> metered: want FailedPrecondition, got %v", err)
	}
	if fc.m["px"].Plan != "flat" {
		t.Fatalf("plan changed despite the guard: %+v", fc.m["px"])
	}
}

// TestAdminSetServerPlanAllowsMeteredForEmptyProxy: the admin-path flip side
// of TestAdminSetServerPlanRefusesMeteredForProxyWithBackends — an empty
// proxy switches freely from the admin console too.
func TestAdminSetServerPlanAllowsMeteredForEmptyProxy(t *testing.T) {
	svc, fc, _ := newAdminNetworksTestService()
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat", NetworkID: "net-1"}

	if _, err := svc.AdminSetServerPlan(adminCtx(), &pb.AdminSetServerPlanRequest{ServerId: "px", Plan: "metered"}); err != nil {
		t.Fatalf("admin: empty proxy -> metered: %v", err)
	}
	if fc.m["px"].Plan != "metered" {
		t.Fatalf("plan did not change: %+v", fc.m["px"])
	}
}

// TestAdminSetServerVersionRefusesForProxyWithBackends and
// TestAdminSetServerVersionAllowsForEmptyProxy are the admin-door tests for
// versionChangeRefusal's guard (review round 1, Important I-1): the
// brief only named AdminSetServerPlan as the fourth door needing its own
// dedicated test, but AdminSetServerVersion shares versionChangeRefusal
// with UpdateServerVersion the same way AdminSetServerPlan shares
// setServerPlanLocked with SetServerPlan — "the same shared function already
// proves it" is a stronger argument here than in the incidents this repo's
// history warns about (agent.go/main.go, cluster-aware backups, cluster-aware
// disk usage — none of those had a literal shared core function), but the
// rule "prove it, don't assume by analogy" exists precisely for cases that
// look symmetric. Modeled on TestAdminSetServerPlanRefusesMeteredForProxyWithBackends
// / TestAdminSetServerPlanAllowsMeteredForEmptyProxy.
func TestAdminSetServerVersionRefusesForProxyWithBackends(t *testing.T) {
	svc, fc, _ := newAdminNetworksTestService()
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat", NetworkID: "net-1"}
	fc.m["b1"] = store.Server{ID: "b1", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: "net-1"}

	_, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "px", Type: "PAPER", Version: "1.21.4"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("admin: retype proxy with backends: want FailedPrecondition, got %v", err)
	}
	if fc.m["px"].Type != "VELOCITY" {
		t.Fatalf("type changed despite the guard: %+v", fc.m["px"])
	}
}

func TestAdminSetServerVersionAllowsForEmptyProxy(t *testing.T) {
	svc, fc, _ := newAdminNetworksTestService()
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat", NetworkID: "net-1"}

	if _, err := svc.AdminSetServerVersion(adminCtx(), &pb.AdminSetServerVersionRequest{ServerId: "px", Type: "PAPER", Version: "1.21.4"}); err != nil {
		t.Fatalf("admin: retype empty proxy: %v", err)
	}
	if fc.m["px"].Type != "PAPER" {
		t.Fatalf("type did not change: %+v", fc.m["px"])
	}
}

// TestAttachProxyRepushesExistingBackendsOnNode closes the task-6 gap this
// file's NetworksStore doc comment names: a backend whose spec already
// carries a stale proxy id (and stale forwarding.secret) from before a
// DIFFERENT/NEW proxy took over its node must get repushed. The fixture
// places a backend on eu-1 with no proxy serving it yet — a state
// AttachServer's own guard never produces via the API today (it requires an
// existing proxy on the backend's node first) — to isolate the repush
// mechanism itself from the separate question of how such a state could
// arise in production.
func TestAttachProxyRepushesExistingBackendsOnNode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")
	fc.m["backend-eu"] = store.Server{ID: "backend-eu", AccountID: "acc-A", Type: "PAPER", NodeID: "eu-1", NetworkID: net.ID}
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")

	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{ServerId: "proxy-eu", NetworkId: net.ID}); err != nil {
		t.Fatalf("AttachProxy: %v", err)
	}
	// Oracle widened by the whole-branch review's C4 (see the sibling test
	// below for the full reason): the joining proxy is repushed too.
	sort.Strings(fc.repushed)
	if !reflect.DeepEqual(fc.repushed, []string{"backend-eu", "proxy-eu"}) {
		t.Fatalf("repushed = %v, want [backend-eu proxy-eu]", fc.repushed)
	}
}

// TestAttachProxyRepushesFirstProxyOnNode: the common case — the very first
// proxy on a node — has zero backends to repush (AttachServer already refuses
// backends until a proxy exists on their node), so the joining proxy is the
// only id in the repush set.
//
// Test-Oracle-Change (whole-branch review C4): this test used to assert the
// repush set was EMPTY here, which pinned the exact defect. A proxy joining a
// network gets servers.network_id written and config_changed_at bumped, so
// from that moment the panel reports "network configuration changed after this
// proxy last started" — about a proxy whose own spec still says it belongs to
// no network, and which therefore renders nothing. Nothing else was going to
// repush it.
func TestAttachProxyRepushesFirstProxyOnNode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")

	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{ServerId: "proxy-eu", NetworkId: net.ID}); err != nil {
		t.Fatalf("AttachProxy: %v", err)
	}
	if !reflect.DeepEqual(fc.repushed, []string{"proxy-eu"}) {
		t.Fatalf("repushed = %v, want exactly [proxy-eu]", fc.repushed)
	}
}

// TestAttachProxyRecordsAuditEvenIfRepushLookupFails (review round 1,
// Important I-2): AddProxyToNetwork already committed the attach by the time
// BackendsOnNode runs — a failure in that best-effort repush lookup must
// still return Internal to the caller (it can't promise the repush
// happened), but it must NOT cost the audit trail, since the event being
// audited (the attach) is real and already done. Before the fix,
// recordAudit ran AFTER the BackendsOnNode block, so this exact failure left
// zero audit rows for a proxy that really did get attached.
func TestAttachProxyRecordsAuditEvenIfRepushLookupFails(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")
	fc.m["proxy-eu"] = store.Server{ID: "proxy-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)
	fn.backendsOnNodeErr = errors.New("boom")
	ctx := ownerCtx("acc-A")

	_, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{ServerId: "proxy-eu", NetworkId: net.ID})
	if status.Code(err) != codes.Internal {
		t.Fatalf("AttachProxy with a failing repush lookup: want Internal, got %v", err)
	}
	if fc.m["proxy-eu"].NetworkID != net.ID {
		t.Fatalf("attach itself did not commit: %+v", fc.m["proxy-eu"])
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "network.attach_proxy" {
		t.Fatalf("audit rows = %+v, want exactly one network.attach_proxy entry", as.inserted)
	}
}

// TestNetworkRPCsRequireCaller: every network RPC must reject a request with
// no x-account-id (the gateway always forwards one; its absence means an
// unauthenticated path — same PermissionDenied convention as every other RPC
// in this package, e.g. TestServerScopedRPCRequiresCaller).
func TestNetworkRPCsRequireCaller(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}
	ctx := context.Background()

	if _, err := svc.CreateNetwork(ctx, &pb.CreateNetworkRequest{ProxyServerId: "proxy-a"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("CreateNetwork: want PermissionDenied, got %v", err)
	}
	if _, err := svc.DeleteNetwork(ctx, &pb.DeleteNetworkRequest{Id: net.ID}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("DeleteNetwork: want PermissionDenied, got %v", err)
	}
	if _, err := svc.ListNetworks(ctx, &pb.ListNetworksRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ListNetworks: want PermissionDenied, got %v", err)
	}
	if _, err := svc.AttachServer(ctx, &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("AttachServer: want PermissionDenied, got %v", err)
	}
	if _, err := svc.DetachServer(ctx, &pb.DetachServerRequest{NetworkId: net.ID, ServerId: "backend-a"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("DetachServer: want PermissionDenied, got %v", err)
	}
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "proxy-a"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("AttachProxy: want PermissionDenied, got %v", err)
	}
}

// TestAttachProxyGuards covers AttachProxy's guard order (task-6 brief,
// 2026-08-15 spec): only an owned VELOCITY server on a flat plan may join a
// network as a proxy, and only if the network has no proxy on that node yet.
func TestAttachProxyGuards(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na") // proxy-a: VELOCITY, na-1, already a member (CreateNetwork)
	fc.m["px-eu"] = store.Server{ID: "px-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	fc.m["px-metered"] = store.Server{ID: "px-metered", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-2", Plan: "metered"}
	fc.m["px-na1"] = store.Server{ID: "px-na1", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat"}
	fc.m["backend"] = store.Server{ID: "backend", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")

	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "backend"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("non-VELOCITY: want InvalidArgument, got %v", err)
	}
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "px-metered"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("metered proxy: want FailedPrecondition, got %v", err)
	}
	// na-1 already has a proxy (proxy-a, seeded by CreateNetwork) — a second
	// flat VELOCITY server on the SAME node must be refused too.
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "px-na1"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("second proxy on the same node: want FailedPrecondition, got %v", err)
	}

	got, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "px-eu"})
	if err != nil {
		t.Fatalf("flat VELOCITY on a free node: %v", err)
	}
	if len(got.ProxyServerIds) != 2 || !containsStr(got.ProxyServerIds, "proxy-a") || !containsStr(got.ProxyServerIds, "px-eu") {
		t.Fatalf("AttachProxy response ProxyServerIds = %v, want exactly [proxy-a px-eu]", got.ProxyServerIds)
	}
	if fc.m["px-eu"].NetworkID != net.ID {
		t.Fatalf("px-eu not attached: %+v", fc.m["px-eu"])
	}
}

// TestAttachProxyCrossAccountRejected: neither a foreign server nor a foreign
// network may be used — mirrors AttachServer's TestAttachServerCrossAccountNetworkRejected
// (ownServer/ownNetwork must both scope to the caller's own account, the
// network_id from the request is never trusted on its own).
func TestAttachProxyCrossAccountRejected(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["px-b"] = store.Server{ID: "px-b", AccountID: "acc-B", Type: "VELOCITY", NodeID: "na-1", Plan: "flat"}

	// acc-B's own proxy attached to acc-A's network: ownNetwork must reject it
	// even though ownServer("px-b") succeeds for acc-B.
	if _, err := svc.AttachProxy(ownerCtx("acc-B"), &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "px-b"}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign network: want NotFound, got %v", err)
	}
	// acc-B calling with acc-A's server id: ownServer must reject it first.
	if _, err := svc.AttachProxy(ownerCtx("acc-B"), &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "proxy-a"}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign server: want NotFound, got %v", err)
	}
}

// TestAttachProxyRefusesToStealFromAnotherNetwork covers the task-6 review
// fix-round Critical finding: before this fix, AttachProxy had no guard
// against a proxy that already belongs to a DIFFERENT network — the store's
// AddProxyToNetwork UPDATE had no membership predicate at all, so attaching
// px (already serving netA) onto netB silently tore it out of netA. netA's
// affected node would then report NetworkProxyForNode == "" — an orphaned
// region, no error, no audit trail on netA's side. Proves both halves: the
// attempt on netB is rejected AND netA's membership survives untouched.
func TestAttachProxyRefusesToStealFromAnotherNetwork(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	netA := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	netB := seedNetwork(t, fc, fn, "acc-A", "proxy-b", "na")
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}

	if _, err := svc.AttachProxy(ownerCtx("acc-A"), &pb.AttachProxyRequest{NetworkId: netA.ID, ServerId: "px"}); err != nil {
		t.Fatalf("attach px to netA: %v", err)
	}

	_, err := svc.AttachProxy(ownerCtx("acc-A"), &pb.AttachProxyRequest{NetworkId: netB.ID, ServerId: "px"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("attach px (already on netA) to netB: want FailedPrecondition, got %v", err)
	}

	// netA must still have px — the attempt on netB must not have stolen it.
	if fc.m["px"].NetworkID != netA.ID {
		t.Fatalf("px.NetworkID = %q after the rejected steal attempt, want %q (netA, untouched)", fc.m["px"].NetworkID, netA.ID)
	}
	list, lerr := fn.ListNetworkProxies(context.Background(), netA.ID)
	if lerr != nil {
		t.Fatalf("ListNetworkProxies netA: %v", lerr)
	}
	if !containsStr(list, "px") {
		t.Fatalf("ListNetworkProxies(netA) = %v, want it to still include px", list)
	}
}

// TestFakeNetworksAddProxyToNetworkRefusesToStealFromAnotherNetwork unit-tests
// fakeNetworks.AddProxyToNetwork directly (bypassing Service.AttachProxy's
// own fast-path guard entirely) so the store-mirroring guard itself is
// proven, not just AttachProxy's belt-and-suspenders check in front of it —
// this is the layer that stands in for the real store's race-safe query.sql
// predicate (blank network_id, or already this exact network).
func TestFakeNetworksAddProxyToNetworkRefusesToStealFromAnotherNetwork(t *testing.T) {
	_, fc, fn := newNetworksTestService()
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat", NetworkID: "net-A"}

	err := fn.AddProxyToNetwork(context.Background(), "px", "net-B")
	if !errors.Is(err, store.ErrProxyInOtherNetwork) {
		t.Fatalf("AddProxyToNetwork(px already on net-A, target net-B) = %v, want store.ErrProxyInOtherNetwork", err)
	}
	if fc.m["px"].NetworkID != "net-A" {
		t.Fatalf("px.NetworkID = %q after the rejected call, want untouched %q", fc.m["px"].NetworkID, "net-A")
	}

	// Re-affirming membership in the SAME network it's already on must still
	// succeed (idempotent — this is not "another" network).
	if err := fn.AddProxyToNetwork(context.Background(), "px", "net-A"); err != nil {
		t.Fatalf("AddProxyToNetwork(px, its own current network): %v", err)
	}
}

// TestCreateNetworkRefusesToStealProxyFromAnotherNetwork covers the "second
// door" onto the same hole (task-6 review fix-round, Critical): a proxy that
// became a member of network A through AttachProxy must not be silently
// re-anchored into a BRAND NEW network via CreateNetwork either — the legacy
// NetworkExistsForProxy guard only ever looked at the anchor column, never at
// per-node membership, so it could not catch this on its own.
func TestCreateNetworkRefusesToStealProxyFromAnotherNetwork(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	netA := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")
	fc.m["px"] = store.Server{ID: "px", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	if _, err := svc.AttachProxy(ownerCtx("acc-A"), &pb.AttachProxyRequest{NetworkId: netA.ID, ServerId: "px"}); err != nil {
		t.Fatalf("attach px to netA: %v", err)
	}

	_, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "px"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("CreateNetwork with px already on netA: want FailedPrecondition, got %v", err)
	}
	if fc.m["px"].NetworkID != netA.ID {
		t.Fatalf("px.NetworkID = %q after the rejected CreateNetwork, want untouched %q", fc.m["px"].NetworkID, netA.ID)
	}
}

// TestCreateNetworkRequiresFlatPlan covers task-6 review fix-round Important
// I5: the flat-plan invariant AttachProxy already enforced was missing on
// CreateNetwork's own door — a metered proxy could become a network's first
// member by simply being the one CreateNetwork was called with. A metered
// proxy scales to zero when idle and takes its whole region down with it.
func TestCreateNetworkRequiresFlatPlan(t *testing.T) {
	svc, fc, _ := newNetworksTestService()
	fc.m["px-metered"] = store.Server{ID: "px-metered", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "metered"}

	_, err := svc.CreateNetwork(ownerCtx("acc-A"), &pb.CreateNetworkRequest{ProxyServerId: "px-metered"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("CreateNetwork with a metered proxy: want FailedPrecondition, got %v", err)
	}
}

// TestDetachServerRejectsProxy covers task-6 review fix-round Important I4: a
// network's proxy is now a real per-node member (task-6 hole-fix), so without
// this guard it could be torn out through the BACKEND-facing DetachServer
// door — ListNetworkProxies would go empty for that node while the legacy
// proxy_server_id anchor kept pointing at a proxy no longer actually a
// member.
func TestDetachServerRejectsProxy(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-a", "na")

	_, err := svc.DetachServer(ownerCtx("acc-A"), &pb.DetachServerRequest{NetworkId: net.ID, ServerId: "proxy-a"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("DetachServer on a proxy: want FailedPrecondition, got %v", err)
	}
	if fc.m["proxy-a"].NetworkID != net.ID {
		t.Fatalf("proxy-a.NetworkID = %q after the rejected detach, want untouched %q", fc.m["proxy-a"].NetworkID, net.ID)
	}
}

func containsStr(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// TestToPBPopulatesNetworkProxyId covers the final review's Important #1:
// the panel used to group a network's regions/candidates by node_label — a
// human-readable display string with NO uniqueness guarantee (the API
// backfills a regional default when a node's own label is empty, so two
// nodes can legitimately share one) — instead of a real key. toPB now
// resolves and stamps Server.network_proxy_id itself, via the same
// NetworkProxyForNode derivation AttachServer/the agent spec pipeline
// already trust, so the panel never has to reconstruct node identity from a
// label again.
func TestToPBPopulatesNetworkProxyId(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na") // proxy-na: VELOCITY, na-1
	fc.m["backend-a"] = store.Server{ID: "backend-a", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1", NetworkID: net.ID}
	ctx := context.Background()

	// A backend resolves to the proxy actually serving its own node.
	out := svc.toPB(ctx, fc.m["backend-a"])
	if out.NetworkProxyId != "proxy-na" {
		t.Fatalf("backend NetworkProxyId = %q, want proxy-na", out.NetworkProxyId)
	}

	// The proxy itself resolves to its own id (it IS the network's member on
	// its own node) — this is what lets the panel detect "this is the region
	// I'm currently viewing" without a label comparison either.
	outProxy := svc.toPB(ctx, fc.m["proxy-na"])
	if outProxy.NetworkProxyId != "proxy-na" {
		t.Fatalf("proxy NetworkProxyId = %q, want proxy-na (itself)", outProxy.NetworkProxyId)
	}

	// A server with no network membership at all must get an honest empty
	// value, never a guessed one.
	out2 := svc.toPB(ctx, store.Server{ID: "s2", NodeID: "na-1"})
	if out2.NetworkProxyId != "" {
		t.Fatalf("non-member NetworkProxyId = %q, want empty", out2.NetworkProxyId)
	}
}

// TestListAttachableProxies covers the RPC that replaces the panel's own
// client-side "which of my proxies could join this network" computation
// (final review Important #1). The eligibility rule is exactly
// AttachProxy's own guard (shared helper, proxyEligibleForNetwork), so a
// candidate this RPC offers is a candidate AttachProxy will actually accept.
func TestListAttachableProxies(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na") // proxy-na: VELOCITY, na-1, flat
	fc.m["px-eu"] = store.Server{ID: "px-eu", Hostname: "px-eu.truetick.gg", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	fc.m["px-na2"] = store.Server{ID: "px-na2", AccountID: "acc-A", Type: "VELOCITY", NodeID: "na-1", Plan: "flat"} // same node as proxy-na — ineligible
	fc.m["px-metered"] = store.Server{ID: "px-metered", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "metered"}
	fc.m["px-networked"] = store.Server{ID: "px-networked", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat", NetworkID: "some-other-net"}
	fc.m["paper-a"] = store.Server{ID: "paper-a", AccountID: "acc-A", Type: "PAPER", NodeID: "eu-1"}
	fc.m["px-b"] = store.Server{ID: "px-b", AccountID: "acc-B", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")

	got, err := svc.ListAttachableProxies(ctx, &pb.ListAttachableProxiesRequest{NetworkId: net.ID})
	if err != nil {
		t.Fatalf("ListAttachableProxies: %v", err)
	}
	if len(got.Proxies) != 1 || got.Proxies[0].Id != "px-eu" {
		t.Fatalf("Proxies = %+v, want exactly [px-eu]", got.Proxies)
	}
	if got.Proxies[0].Hostname == "" {
		t.Fatalf("Proxies[0].Hostname is empty")
	}
}

// TestListAttachableProxiesCrossAccountRejected mirrors every other network
// RPC's ownNetwork scoping — a foreign network_id must be masked as NotFound,
// never leak whether it exists.
func TestListAttachableProxiesCrossAccountRejected(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")

	if _, err := svc.ListAttachableProxies(ownerCtx("acc-B"), &pb.ListAttachableProxiesRequest{NetworkId: net.ID}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign network: want NotFound, got %v", err)
	}
}

// TestListAttachableProxiesRequiresCaller mirrors TestNetworkRPCsRequireCaller.
func TestListAttachableProxiesRequiresCaller(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "proxy-na", "na")

	if _, err := svc.ListAttachableProxies(context.Background(), &pb.ListAttachableProxiesRequest{NetworkId: net.ID}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no caller: want PermissionDenied, got %v", err)
	}
}

// TestSetNetworkAuthModeAppliesToWholeNetwork covers task-6's core contract:
// the mode is a property of the NETWORK, so one call must move every member —
// both proxies (across different nodes/regions) AND every backend — not just
// the network row itself. A half-premium network is exactly the state
// PaperMC's must-match online-mode rule forbids (proxies.velocity.online-mode
// must equal the proxy's own online-mode, or the login dies with a clean
// backend log), so the repush must reach px-na, px-eu AND b1 in one call.
func TestSetNetworkAuthModeAppliesToWholeNetwork(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "px-na", "na") // px-na: VELOCITY, na-1
	fc.m["px-eu"] = store.Server{ID: "px-eu", AccountID: "acc-A", Type: "VELOCITY", NodeID: "eu-1", Plan: "flat"}
	ctx := ownerCtx("acc-A")
	if _, err := svc.AttachProxy(ctx, &pb.AttachProxyRequest{NetworkId: net.ID, ServerId: "px-eu"}); err != nil {
		t.Fatalf("AttachProxy px-eu: %v", err)
	}
	fc.m["b1"] = store.Server{ID: "b1", AccountID: "acc-A", Type: "PAPER", NodeID: "na-1"}
	if _, err := svc.AttachServer(ctx, &pb.AttachServerRequest{NetworkId: net.ID, ServerId: "b1", Private: true}); err != nil {
		t.Fatalf("AttachServer b1: %v", err)
	}

	// fc.repushed accumulates across the whole fixture, and the two attaches
	// above now legitimately repush their own proxies (whole-branch review
	// C4). Clear it so the assertion below stays about THIS call's fan-out —
	// the thing the test is named for — rather than about setup noise.
	fc.repushed = nil

	if _, err := svc.SetNetworkAuthMode(ctx, &pb.SetNetworkAuthModeRequest{NetworkId: net.ID, Mode: "offline"}); err != nil {
		t.Fatalf("SetNetworkAuthMode: %v", err)
	}

	if got := fn.nets[net.ID].AuthMode; got != "offline" {
		t.Fatalf("server_networks.auth_mode = %q, want offline", got)
	}
	sort.Strings(fc.repushed)
	want := []string{"b1", "px-eu", "px-na"}
	if !reflect.DeepEqual(fc.repushed, want) {
		t.Fatalf("repushed = %v, want %v (every member of the network, not just one node)", fc.repushed, want)
	}
}

// TestNetworkResponseCarriesAuthModeAndConfigChangedAt covers task 7's proto
// addition (design spec §4.2a/addendum §3.3): the panel (task 8) computes
// "unapplied changes" for a proxy by comparing config_changed_at against that
// proxy's own last_active_at, and initializes its auth-mode toggle from
// auth_mode — neither was readable on the wire before this task (auth_mode
// could only be WRITTEN via SetNetworkAuthMode, never read back; SetNetworkAuthMode
// itself never returned it either since networkToPB was the one place that
// dropped both fields). This pins networkToPB's wiring, not the store-level
// timestamp semantics (covered exhaustively in internal/store's
// *ConfigChangedAt tests) — the fake's SetNetworkAuthMode does update
// AuthMode on the row (mirroring the real store), which is enough to prove
// the RPC response actually carries the store row's value through, not a
// zero value silently dropped somewhere in networkToPB.
func TestNetworkResponseCarriesAuthModeAndConfigChangedAt(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "px-na", "na")
	stamp := time.Now().Add(-time.Hour).UTC()
	row := fn.nets[net.ID]
	row.ConfigChangedAt = stamp
	fn.nets[net.ID] = row

	resp, err := svc.SetNetworkAuthMode(ownerCtx("acc-A"), &pb.SetNetworkAuthModeRequest{NetworkId: net.ID, Mode: "offline"})
	if err != nil {
		t.Fatalf("SetNetworkAuthMode: %v", err)
	}
	if resp.AuthMode != "offline" {
		t.Fatalf("response AuthMode = %q, want %q", resp.AuthMode, "offline")
	}
	if resp.ConfigChangedAt == nil || !resp.ConfigChangedAt.AsTime().Equal(stamp) {
		t.Fatalf("response ConfigChangedAt = %v, want %v", resp.ConfigChangedAt, stamp)
	}
}

// TestSetNetworkAuthModeRejectsUnknownMode covers the brief's Step 1 second
// test: both renderers (tasks 4/5) treat any value other than exactly
// "premium"/"offline" as a data error and refuse to start, so the RPC must
// never let a third value reach the column.
func TestSetNetworkAuthModeRejectsUnknownMode(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "px-na", "na")

	if _, err := svc.SetNetworkAuthMode(ownerCtx("acc-A"), &pb.SetNetworkAuthModeRequest{NetworkId: net.ID, Mode: "cracked"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown mode: want InvalidArgument, got %v", err)
	}
	if got := fn.nets[net.ID].AuthMode; got == "cracked" {
		t.Fatalf("unknown mode was written to the store: %+v", fn.nets[net.ID])
	}
}

// TestSetNetworkAuthModeCrossAccountRejected mirrors every other network
// RPC's ownNetwork scoping (project rule: ownership check + account-scoping
// on every id-operation) — a foreign network_id must be masked as NotFound,
// and the write must not happen.
func TestSetNetworkAuthModeCrossAccountRejected(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "px-na", "na")

	if _, err := svc.SetNetworkAuthMode(ownerCtx("acc-B"), &pb.SetNetworkAuthModeRequest{NetworkId: net.ID, Mode: "offline"}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign network: want NotFound, got %v", err)
	}
	if fn.nets[net.ID].AuthMode == "offline" {
		t.Fatalf("cross-account call wrote the mode: %+v", fn.nets[net.ID])
	}
}

// TestSetNetworkAuthModeRequiresOwnerRole mirrors TestCreateNetworkRequiresOwnerRole:
// changing a network's forwarding-auth mode changes its security posture
// (offline mode trusts any claimed username), so a MEMBER role must not be
// enough — same owner-only gate CreateNetwork/DeleteNetwork already enforce.
func TestSetNetworkAuthModeRequiresOwnerRole(t *testing.T) {
	svc, fc, fn := newNetworksTestService()
	net := seedNetwork(t, fc, fn, "acc-A", "px-na", "na")
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-A": {"member-u": "member", "owner-u": "owner"}}}
	svc.members = fm

	if _, err := svc.SetNetworkAuthMode(userCtx("acc-A", "member-u"), &pb.SetNetworkAuthModeRequest{NetworkId: net.ID, Mode: "offline"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member role: want PermissionDenied, got %v", err)
	}
	if _, err := svc.SetNetworkAuthMode(userCtx("acc-A", "owner-u"), &pb.SetNetworkAuthModeRequest{NetworkId: net.ID, Mode: "offline"}); err != nil {
		t.Fatalf("owner role: unexpected error %v", err)
	}
}
