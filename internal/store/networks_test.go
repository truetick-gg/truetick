package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mchost/internal/store/sqlc"
)

// seedAccountAndProxy is seedAccountAndServer's (discordguild_test.go)
// network-flavored twin: the returned server is VELOCITY-typed, on the
// default node "na-1", so it can serve as CreateNetwork's proxy_server_id
// argument under the atomic-membership contract added 2026-08-15 (task-6 spec
// correction) — CreateNetwork now enrolls its proxy as a real per-node member
// in the same transaction as the insert, and the real store's
// AddProxyToNetwork only matches servers with type='VELOCITY'. A generic
// seedAccountAndServer server (type PAPER, that helper's convention — see
// mkBackend's own comment) would make that step a silent-lie no-op turned
// loud error (ErrProxyNotUpdated) instead. Kept separate from
// seedAccountAndServer itself (not touched here) since that helper is also
// shared by discordguild_test.go, which has no reason to care about server
// type.
func seedAccountAndProxy(t *testing.T, s *Store) (accountID, serverID string) {
	t.Helper()
	ctx := context.Background()
	accountID = seedAccount(t, s)
	srv, err := s.CreateServer(ctx, Server{
		ID:        "proxy-" + randID(),
		Hostname:  "proxy-" + randID() + ".host",
		Container: "mc_proxy",
		AccountID: accountID,
		Type:      "VELOCITY",
	})
	if err != nil {
		t.Fatalf("seed proxy server: %v", err)
	}
	return accountID, srv.ID
}

// TestNetworkCreateListAttachDetachDelete covers the full store-layer
// lifecycle from the task-5 brief: create -> list -> attach (SetServerNetwork)
// -> detach -> delete. Reads the attached/detached server back THROUGH
// GetServer (not just the row returned by the write) so a regression in
// toServer's manual field mapping (the "green tests mocking the bug" class of
// bug this repo has hit before) would fail this test even if the raw SQL
// query itself is correct.
func TestNetworkCreateListAttachDetachDelete(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)

	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	if net.AccountID != acc || net.ProxyServerID != proxyID || net.Region != "na" {
		t.Fatalf("CreateNetwork returned unexpected row: %+v", net)
	}

	list, err := s.ListNetworksByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount: %v", err)
	}
	if !containsNetworkID(list, net.ID) {
		t.Fatalf("created network %s not found in list %+v", net.ID, list)
	}

	// A fresh server must not be networked.
	backend, err := s.CreateServer(ctx, Server{
		ID: "backend-" + randID(), Hostname: "backend-" + randID() + ".host",
		Container: "mc_backend", AccountID: acc,
	})
	if err != nil {
		t.Fatalf("create backend server: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteServer(ctx, backend.ID) })
	if backend.NetworkID != "" || backend.PublicJoinDisabled {
		t.Fatalf("fresh server must not be networked: %+v", backend)
	}

	// Attach: SetServerNetwork binds the backend to the network and marks its
	// own hostname private.
	if err := s.SetServerNetwork(ctx, backend.ID, net.ID, true); err != nil {
		t.Fatalf("SetServerNetwork attach: %v", err)
	}
	got, err := s.GetServer(ctx, backend.ID)
	if err != nil {
		t.Fatalf("GetServer after attach: %v", err)
	}
	if got.NetworkID != net.ID {
		t.Fatalf("NetworkID after attach = %q, want %q", got.NetworkID, net.ID)
	}
	if !got.PublicJoinDisabled {
		t.Fatal("PublicJoinDisabled after attach = false, want true")
	}

	// Detach: empty networkID clears the link (per the brief's contract).
	if err := s.SetServerNetwork(ctx, backend.ID, "", false); err != nil {
		t.Fatalf("SetServerNetwork detach: %v", err)
	}
	got, err = s.GetServer(ctx, backend.ID)
	if err != nil {
		t.Fatalf("GetServer after detach: %v", err)
	}
	if got.NetworkID != "" {
		t.Fatalf("NetworkID after detach = %q, want \"\"", got.NetworkID)
	}
	if got.PublicJoinDisabled {
		t.Fatal("PublicJoinDisabled after detach = true, want false")
	}

	// Delete the network.
	n, err := s.DeleteNetwork(ctx, net.ID, acc)
	if err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}
	if n != 1 {
		t.Fatalf("DeleteNetwork rows = %d, want 1", n)
	}
	list, err = s.ListNetworksByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount after delete: %v", err)
	}
	if containsNetworkID(list, net.ID) {
		t.Fatalf("deleted network %s still listed: %+v", net.ID, list)
	}
}

// TestCreateNetworkEnrollsCreatingProxyAsMember covers the task-6 hole-fix
// (2026-08-15 spec correction): CreateNetwork must make the creating proxy a
// member of its own network ATOMICALLY with the insert. Before this fix,
// CreateNetwork wrote only the legacy proxy_server_id anchor column — an
// owner who created a network in the panel got one back with ZERO proxy
// members, and the very next call they'd make on that same proxy's node
// (AttachServer, or a future AttachProxy for a second region) would refuse
// with "no proxy on this node yet", moments after they created the network on
// exactly that proxy.
func TestCreateNetworkEnrollsCreatingProxyAsMember(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s) // VELOCITY, default node na-1

	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	got, err := s.NetworkProxyForNode(ctx, net.ID, "na-1")
	if err != nil {
		t.Fatalf("NetworkProxyForNode: %v", err)
	}
	if got != proxyID {
		t.Fatalf("NetworkProxyForNode(na-1) right after CreateNetwork = %q, want %q (the creating proxy)", got, proxyID)
	}

	list, err := s.ListNetworkProxies(ctx, net.ID)
	if err != nil {
		t.Fatalf("ListNetworkProxies: %v", err)
	}
	if len(list) != 1 || list[0] != proxyID {
		t.Fatalf("ListNetworkProxies right after CreateNetwork = %v, want exactly [%q]", list, proxyID)
	}
}

// TestDeleteNetworkOtherAccountIsNoop covers the ownership check baked into
// DeleteNetwork's query (account_id predicate): a delete attempt scoped to an
// account that does not own the network must affect 0 rows and leave the
// network intact, mirroring RevokeApiKey's IDOR-safe pattern.
func TestDeleteNetworkOtherAccountIsNoop(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner, proxyID := seedAccountAndProxy(t, s)
	other := seedAccount(t, s)

	net, err := s.CreateNetwork(ctx, "net-"+randID(), owner, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteNetwork(ctx, net.ID, owner) })

	n, err := s.DeleteNetwork(ctx, net.ID, other)
	if err != nil {
		t.Fatalf("DeleteNetwork by non-owner account: %v", err)
	}
	if n != 0 {
		t.Fatalf("DeleteNetwork by non-owner account rows = %d, want 0", n)
	}

	list, err := s.ListNetworksByAccount(ctx, owner)
	if err != nil {
		t.Fatalf("ListNetworksByAccount: %v", err)
	}
	if !containsNetworkID(list, net.ID) {
		t.Fatal("network must survive a delete attempt from a non-owner account")
	}
}

func containsNetworkID(list []Network, id string) bool {
	for _, n := range list {
		if n.ID == id {
			return true
		}
	}
	return false
}

func containsID(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// TestDetachAllFromNetwork covers the standalone bulk-detach primitive
// (task-5 review mandate a): every server currently pointing at networkID is
// cleared (network_id="", public_join_disabled=false) in one statement, and a
// server attached to a DIFFERENT network is left untouched.
func TestDetachAllFromNetwork(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)

	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	// A second network needs its OWN proxy now (migration 0053: one network
	// per proxy_server_id, unique-indexed) — reusing proxyID here would hit
	// ErrProxyAlreadyAnchored instead of exercising the "different network"
	// case this test is actually after. Type: VELOCITY (task-6, 2026-08-15):
	// CreateNetwork's now-atomic membership add requires it, same reason
	// seedAccountAndProxy exists above.
	otherProxyID := "proxy-" + randID()
	otherProxy, err := s.CreateServer(ctx, Server{ID: otherProxyID, Hostname: otherProxyID + ".host", Container: "mc_" + otherProxyID, AccountID: acc, Type: "VELOCITY"})
	if err != nil {
		t.Fatalf("create other proxy server: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteServer(ctx, otherProxy.ID) })
	other, err := s.CreateNetwork(ctx, "net-"+randID(), acc, otherProxy.ID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork other: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteNetwork(ctx, other.ID, acc) })

	mk := func() Server {
		id := "backend-" + randID()
		srv, err := s.CreateServer(ctx, Server{ID: id, Hostname: id + ".host", Container: "mc_" + id, AccountID: acc})
		if err != nil {
			t.Fatalf("create backend server: %v", err)
		}
		t.Cleanup(func() { _, _ = s.DeleteServer(ctx, srv.ID) })
		return srv
	}
	a, b, elsewhere := mk(), mk(), mk()
	if err := s.SetServerNetwork(ctx, a.ID, net.ID, true); err != nil {
		t.Fatalf("attach a: %v", err)
	}
	if err := s.SetServerNetwork(ctx, b.ID, net.ID, true); err != nil {
		t.Fatalf("attach b: %v", err)
	}
	if err := s.SetServerNetwork(ctx, elsewhere.ID, other.ID, true); err != nil {
		t.Fatalf("attach elsewhere: %v", err)
	}

	ids, err := s.DetachAllFromNetwork(ctx, net.ID)
	if err != nil {
		t.Fatalf("DetachAllFromNetwork: %v", err)
	}
	// 3, not 2 (task-6, 2026-08-15): net's own creating proxy (proxyID) is
	// ALSO a member of net.ID now — CreateNetwork enrolls it atomically — and
	// DetachAllFromNetwork's WHERE clause has no type filter, so it sweeps
	// every server pointing at this network_id, proxy included.
	if len(ids) != 3 {
		t.Fatalf("DetachAllFromNetwork ids = %v, want 3 entries (proxy anchor + 2 backends)", ids)
	}
	if !containsID(ids, proxyID) || !containsID(ids, a.ID) || !containsID(ids, b.ID) {
		t.Fatalf("DetachAllFromNetwork ids = %v, want %q, %q and %q", ids, proxyID, a.ID, b.ID)
	}
	for _, id := range []string{a.ID, b.ID} {
		got, err := s.GetServer(ctx, id)
		if err != nil {
			t.Fatalf("GetServer %s: %v", id, err)
		}
		if got.NetworkID != "" || got.PublicJoinDisabled {
			t.Fatalf("server %s not detached: %+v", id, got)
		}
	}
	// The server on the OTHER network must be untouched.
	gotElsewhere, err := s.GetServer(ctx, elsewhere.ID)
	if err != nil {
		t.Fatalf("GetServer elsewhere: %v", err)
	}
	if gotElsewhere.NetworkID != other.ID || !gotElsewhere.PublicJoinDisabled {
		t.Fatalf("server on a different network was touched: %+v", gotElsewhere)
	}
}

// TestDeleteNetworkCascadeDetachesMembers covers the mandate-b atomic delete:
// every server attached to the network is detached AND the network row is
// gone, in a single call — the orphan class the task-5 review flagged (a
// server left pointing at a network_id that no longer exists).
func TestDeleteNetworkCascadeDetachesMembers(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)

	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	backendID := "backend-" + randID()
	backend, err := s.CreateServer(ctx, Server{ID: backendID, Hostname: backendID + ".host", Container: "mc_" + backendID, AccountID: acc})
	if err != nil {
		t.Fatalf("create backend: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteServer(ctx, backend.ID) })
	if err := s.SetServerNetwork(ctx, backend.ID, net.ID, true); err != nil {
		t.Fatalf("attach: %v", err)
	}

	n, ids, err := s.DeleteNetworkCascade(ctx, net.ID, acc)
	if err != nil {
		t.Fatalf("DeleteNetworkCascade: %v", err)
	}
	if n != 1 {
		t.Fatalf("DeleteNetworkCascade rows = %d, want 1", n)
	}
	if !containsID(ids, backend.ID) {
		t.Fatalf("DeleteNetworkCascade ids = %v, want %q", ids, backend.ID)
	}
	list, err := s.ListNetworksByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount: %v", err)
	}
	if containsNetworkID(list, net.ID) {
		t.Fatalf("network %s still listed after cascade delete", net.ID)
	}
	got, err := s.GetServer(ctx, backend.ID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.NetworkID != "" || got.PublicJoinDisabled {
		t.Fatalf("backend not detached by cascade delete: %+v", got)
	}
}

// TestDeleteNetworkCascadeOtherAccountDoesNotDetach is the security half of
// mandate b: a delete attempt from an account that does NOT own the network
// must be a no-op end to end — crucially, it must NOT detach the real owner's
// members as a side effect (a naive "detach unconditionally, then try the
// ownership-scoped delete" implementation would leak exactly that).
func TestDeleteNetworkCascadeOtherAccountDoesNotDetach(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner, proxyID := seedAccountAndProxy(t, s)
	stranger := seedAccount(t, s)

	net, err := s.CreateNetwork(ctx, "net-"+randID(), owner, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, owner) })
	backendID := "backend-" + randID()
	backend, err := s.CreateServer(ctx, Server{ID: backendID, Hostname: backendID + ".host", Container: "mc_" + backendID, AccountID: owner})
	if err != nil {
		t.Fatalf("create backend: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteServer(ctx, backend.ID) })
	if err := s.SetServerNetwork(ctx, backend.ID, net.ID, true); err != nil {
		t.Fatalf("attach: %v", err)
	}

	n, ids, err := s.DeleteNetworkCascade(ctx, net.ID, stranger)
	if err != nil {
		t.Fatalf("DeleteNetworkCascade by stranger: %v", err)
	}
	if n != 0 {
		t.Fatalf("DeleteNetworkCascade by stranger rows = %d, want 0", n)
	}
	if len(ids) != 0 {
		t.Fatalf("DeleteNetworkCascade by stranger ids = %v, want none", ids)
	}
	list, err := s.ListNetworksByAccount(ctx, owner)
	if err != nil {
		t.Fatalf("ListNetworksByAccount: %v", err)
	}
	if !containsNetworkID(list, net.ID) {
		t.Fatal("network must survive a delete attempt from a non-owner account")
	}
	got, err := s.GetServer(ctx, backend.ID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.NetworkID != net.ID || !got.PublicJoinDisabled {
		t.Fatalf("stranger's failed delete must not detach the real owner's backend: %+v", got)
	}
}

// TestCreateNetworkSecondOnSameProxyIsRejected covers the TOCTOU fix
// (task-6 fix-wave-2 review finding "Important"): CreateNetwork's
// check-then-act (NetworkExistsForProxy then insert) is not itself
// race-safe — two concurrent CreateNetwork calls for the same proxy could
// both pass the check before either insert lands. This test exercises the
// actual DB-level boundary directly (bypassing the API-layer fast-path
// check entirely, the same way two racing goroutines would both reach the
// insert): a second CreateNetwork on a proxy that already anchors a network
// must fail with ErrProxyAlreadyAnchored, backed by the
// server_networks_proxy_server_id_idx unique index (migration 0053), not
// silently succeed and produce two networks on one proxy.
//
// Migration 0066 (multi-region networks) makes proxy_server_id nullable but
// deliberately keeps this index (task-4 review fix-round-1, Critical) — the
// live RPC race this test guards against does not go away just because the
// model is growing a second, per-node membership path
// (TestSecondProxyOnSameNodeIsSentinel above guards that separate boundary).
func TestCreateNetworkSecondOnSameProxyIsRejected(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)

	first, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("first CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteNetwork(ctx, first.ID, acc) })

	_, err = s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if !errors.Is(err, ErrProxyAlreadyAnchored) {
		t.Fatalf("second CreateNetwork on same proxy: want ErrProxyAlreadyAnchored, got %v", err)
	}

	// The first network must be completely unaffected by the rejected insert.
	list, err := s.ListNetworksByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount: %v", err)
	}
	if len(list) != 1 || list[0].ID != first.ID {
		t.Fatalf("ListNetworksByAccount after rejected second create = %+v, want only %q", list, first.ID)
	}
}

// TestNetworkExistsForProxy backs the DeleteServer guard (task-5 review
// mandate c).
func TestNetworkExistsForProxy(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)

	has, err := s.NetworkExistsForProxy(ctx, proxyID)
	if err != nil {
		t.Fatalf("NetworkExistsForProxy (none yet): %v", err)
	}
	if has {
		t.Fatal("NetworkExistsForProxy = true before any network exists")
	}

	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteNetwork(ctx, net.ID, acc) })

	has, err = s.NetworkExistsForProxy(ctx, proxyID)
	if err != nil {
		t.Fatalf("NetworkExistsForProxy: %v", err)
	}
	if !has {
		t.Fatal("NetworkExistsForProxy = false with a live network on this proxy")
	}
}

// TestProxyServerIDForNetwork backs the WatchServers spec-push path
// (server-networks phase 1c): given a network id, resolve its anchor proxy
// server id — the DB-less agent's only way to learn it.
func TestProxyServerIDForNetwork(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)

	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteNetwork(ctx, net.ID, acc) })

	got, err := s.ProxyServerIDForNetwork(ctx, net.ID)
	if err != nil {
		t.Fatalf("ProxyServerIDForNetwork: %v", err)
	}
	if got != proxyID {
		t.Fatalf("ProxyServerIDForNetwork = %q, want %q", got, proxyID)
	}
}

// TestProxyServerIDForNetworkUnknownIsError proves an unknown network id
// surfaces an error (pgx.ErrNoRows via :one), never a silent zero value —
// callers rely on the error to decide "skip enrichment" vs "trust this".
func TestProxyServerIDForNetworkUnknownIsError(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	if _, err := s.ProxyServerIDForNetwork(ctx, "net-does-not-exist"); err == nil {
		t.Fatal("expected an error for an unknown network id, got nil")
	}
}

// mkBackend creates a fresh, unattached backend server owned by acc.
func mkBackend(t *testing.T, s *Store, acc string) Server {
	t.Helper()
	ctx := context.Background()
	id := "backend-" + randID()
	srv, err := s.CreateServer(ctx, Server{ID: id, Hostname: id + ".host", Container: "mc_" + id, AccountID: acc})
	if err != nil {
		t.Fatalf("create backend server: %v", err)
	}
	t.Cleanup(func() { _, _ = s.DeleteServer(ctx, srv.ID) })
	return srv
}

// mkBackendOnNode is mkBackend with an explicit node_id, for tests that need
// to control which node a backend lives on (task-11: network_port allocation
// is node-local).
func mkBackendOnNode(t *testing.T, s *Store, acc, nodeID string) Server {
	t.Helper()
	ctx := context.Background()
	id := "backend-" + randID()
	srv, err := s.CreateServer(ctx, Server{ID: id, Hostname: id + ".host", Container: "mc_" + id, AccountID: acc, NodeID: nodeID})
	if err != nil {
		t.Fatalf("create backend server on node %s: %v", nodeID, err)
	}
	t.Cleanup(func() { _, _ = s.DeleteServer(ctx, srv.ID) })
	return srv
}

// TestNetworkPortIsUniquePerNodeNotGlobally covers the task-11 fix (brief
// 2026-08-15-multi-region-networks/task-11): network_port is node-local by
// design (ADR-0050 port-routing — the proxy dials 172.17.0.1:<port> on its
// OWN node), so the same port number on two DIFFERENT nodes is not a
// collision. Before migration 0064, servers_network_port_idx enforced global
// uniqueness, so a second backend on a different node could never get the
// fleet's lowest free port even though the two ports never actually collide
// on the wire — wasteful as the fleet grows past one node per region.
func TestNetworkPortIsUniquePerNodeNotGlobally(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	// na-1 is seeded by migration 0022; eu-1 needs the servers_node_id_fkey
	// target inserted here (same pattern as TestSetServerNodeAndListByNode,
	// drain_test.go). freshStore/testStore does NOT truncate nodes, so this
	// row survives past this test unless removed explicitly — and
	// freetier_test.go's TestCountFreeServersByRegion/TestPerNodeCountAndRamSum
	// insert 'eu-1' with a raw (non-upsert) INSERT and would collide on
	// nodes_pkey against a leftover row from here (caught by running the full
	// package suite, not just this test in isolation — same pattern as
	// freetier_test.go's own t.Cleanup deleting 'eu-1').
	if err := s.UpsertNode(ctx, Node{
		ID: "eu-1", Region: "eu", Label: "eu-1", Kind: "local",
		Endpoint: "127.0.0.1:9092", PublicHost: "eu1.example.com", State: "active",
	}); err != nil {
		t.Fatalf("UpsertNode eu-1: %v", err)
	}
	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = s.pool.Exec(cctx, "DELETE FROM servers WHERE node_id = 'eu-1'")
		_, _ = s.pool.Exec(cctx, "DELETE FROM nodes WHERE id = 'eu-1'")
	})

	bNA := mkBackendOnNode(t, s, acc, "na-1")
	bEU := mkBackendOnNode(t, s, acc, "eu-1")

	pNA, err := s.AttachServerToNetwork(ctx, bNA.ID, net.ID, true, 32000, 32001)
	if err != nil {
		t.Fatalf("attach na: %v", err)
	}
	pEU, err := s.AttachServerToNetwork(ctx, bEU.ID, net.ID, true, 32000, 32001)
	if err != nil {
		t.Fatalf("attach eu: %v", err)
	}
	if pNA != pEU {
		t.Fatalf("ports on different nodes = %d/%d; want the same lowest free port", pNA, pEU)
	}
	if pNA != 32000 {
		t.Fatalf("port = %d, want lowest free port 32000 in range", pNA)
	}
}

// TestAttachServerToNetworkAllocatesLowestFreePort covers the core
// allocation contract (task-2 brief): the first attach in an empty range
// gets the lowest port in [from,to], and a second attach gets the next
// lowest free port, not a random/duplicate one.
func TestAttachServerToNetworkAllocatesLowestFreePort(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	a := mkBackend(t, s, acc)
	b := mkBackend(t, s, acc)

	portA, err := s.AttachServerToNetwork(ctx, a.ID, net.ID, true, 31000, 31010)
	if err != nil {
		t.Fatalf("AttachServerToNetwork a: %v", err)
	}
	if portA != 31000 {
		t.Fatalf("first attach port = %d, want 31000 (lowest free in range)", portA)
	}
	gotA, err := s.GetServer(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetServer a: %v", err)
	}
	if gotA.NetworkID != net.ID || !gotA.PublicJoinDisabled || gotA.NetworkPort != 31000 {
		t.Fatalf("server a after attach = %+v, want NetworkID=%q PublicJoinDisabled=true NetworkPort=31000", gotA, net.ID)
	}

	portB, err := s.AttachServerToNetwork(ctx, b.ID, net.ID, true, 31000, 31010)
	if err != nil {
		t.Fatalf("AttachServerToNetwork b: %v", err)
	}
	if portB != 31001 {
		t.Fatalf("second attach port = %d, want 31001 (next free)", portB)
	}
	if portB == portA {
		t.Fatalf("two attaches got the same port %d", portA)
	}
}

// TestAttachServerToNetworkDetachReleasesPort covers the detach contract:
// SetServerNetwork's empty-networkID branch zeroes network_port, and a
// subsequent attach reuses the freed port (the min-free scan sees it as free
// again rather than skipping past it).
func TestAttachServerToNetworkDetachReleasesPort(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	a := mkBackend(t, s, acc)
	port, err := s.AttachServerToNetwork(ctx, a.ID, net.ID, true, 31100, 31100)
	if err != nil {
		t.Fatalf("AttachServerToNetwork: %v", err)
	}
	if port != 31100 {
		t.Fatalf("port = %d, want 31100", port)
	}

	if err := s.SetServerNetwork(ctx, a.ID, "", false); err != nil {
		t.Fatalf("SetServerNetwork detach: %v", err)
	}
	got, err := s.GetServer(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetServer after detach: %v", err)
	}
	if got.NetworkPort != 0 {
		t.Fatalf("NetworkPort after detach = %d, want 0", got.NetworkPort)
	}

	// Re-attach (a different server, same sole port in range) must reuse the
	// now-free port rather than reporting the range exhausted.
	b := mkBackend(t, s, acc)
	port2, err := s.AttachServerToNetwork(ctx, b.ID, net.ID, true, 31100, 31100)
	if err != nil {
		t.Fatalf("AttachServerToNetwork after detach: %v", err)
	}
	if port2 != 31100 {
		t.Fatalf("reused port = %d, want 31100", port2)
	}
}

// TestDetachAllFromNetworkReleasesPorts covers the same "the release must
// actually happen" contract for the bulk-detach primitive, mirroring the
// SetServerNetwork case above.
func TestDetachAllFromNetworkReleasesPorts(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	a := mkBackend(t, s, acc)
	if _, err := s.AttachServerToNetwork(ctx, a.ID, net.ID, true, 31200, 31200); err != nil {
		t.Fatalf("AttachServerToNetwork: %v", err)
	}

	if _, err := s.DetachAllFromNetwork(ctx, net.ID); err != nil {
		t.Fatalf("DetachAllFromNetwork: %v", err)
	}
	got, err := s.GetServer(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.NetworkPort != 0 {
		t.Fatalf("NetworkPort after DetachAllFromNetwork = %d, want 0", got.NetworkPort)
	}
}

// TestAttachServerToNetworkRangeExhausted covers the exhaustion error: once
// every port in [from,to] is taken, the next attach must fail with a clear
// ErrNetworkPortsExhausted rather than silently allocating 0 / an
// out-of-range port / hanging.
func TestAttachServerToNetworkRangeExhausted(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	a := mkBackend(t, s, acc)
	b := mkBackend(t, s, acc)
	c := mkBackend(t, s, acc)

	if _, err := s.AttachServerToNetwork(ctx, a.ID, net.ID, true, 31300, 31301); err != nil {
		t.Fatalf("attach a: %v", err)
	}
	if _, err := s.AttachServerToNetwork(ctx, b.ID, net.ID, true, 31300, 31301); err != nil {
		t.Fatalf("attach b: %v", err)
	}
	_, err = s.AttachServerToNetwork(ctx, c.ID, net.ID, true, 31300, 31301)
	if !errors.Is(err, ErrNetworkPortsExhausted) {
		t.Fatalf("attach c (range full) = %v, want ErrNetworkPortsExhausted", err)
	}
	// The failed attempt must not have partially written anything.
	gotC, err := s.GetServer(ctx, c.ID)
	if err != nil {
		t.Fatalf("GetServer c: %v", err)
	}
	if gotC.NetworkID != "" || gotC.NetworkPort != 0 {
		t.Fatalf("server c after exhausted attach = %+v, want untouched", gotC)
	}
}

// TestAttachServerToNetworkConcurrentRaceOnOnePort exercises the
// retry-on-unique-violation path directly (task-2 brief: "конкурентная
// гонка на один порт → unique-violation → retry внутри метода", same class
// as isUniqueViolationOn in CreateNetwork/0053): two goroutines race
// AttachServerToNetwork for two different servers against a range with
// exactly ONE port. Both start their scan from the same empty "used"
// snapshot, so both pick that one port; Postgres's unique index blocks the
// loser's write until the winner commits, then rejects it with a
// unique-violation on servers_network_port_per_node_idx (migration 0064;
// both racers are on the same default node, so the per-node index still
// collides here exactly like the old global one did). Without the retry, that
// raw error would surface to the caller; with it, the loser rescans (now
// sees the port taken) and correctly reports ErrNetworkPortsExhausted
// instead of a raw constraint error — regardless of which goroutine
// happens to win, exactly one attach succeeds with the port and the other
// gets ErrNetworkPortsExhausted, never anything else.
func TestAttachServerToNetworkConcurrentRaceOnOnePort(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	const from, to = 31500, 31500 // exactly one slot
	a := mkBackend(t, s, acc)
	b := mkBackend(t, s, acc)

	const n = 2
	backends := [n]Server{a, b}
	ports := [n]int{}
	errs := [n]error{}

	ready := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-ready // start both racers as close together as possible
			ports[i], errs[i] = s.AttachServerToNetwork(ctx, backends[i].ID, net.ID, true, from, to)
		}(i)
	}
	close(ready)
	wg.Wait()

	successes, exhausted := 0, 0
	for i := 0; i < n; i++ {
		switch {
		case errs[i] == nil:
			successes++
			if ports[i] != from {
				t.Fatalf("racer %d: port = %d, want %d", i, ports[i], from)
			}
		case errors.Is(errs[i], ErrNetworkPortsExhausted):
			exhausted++
		default:
			t.Fatalf("racer %d: got %v, want nil or ErrNetworkPortsExhausted (a raw unique-violation here means the retry didn't happen)", i, errs[i])
		}
	}
	if successes != 1 || exhausted != 1 {
		t.Fatalf("successes=%d exhausted=%d (errs=%v ports=%v), want exactly one of each", successes, exhausted, errs, ports)
	}
}

// TestAttachServerToNetworkRetriesExhaustedIsSentinel covers the task-3
// review mandate on AttachServerToNetwork's retry loop: when the retry
// budget itself runs out after a REAL write-time unique-violation (as
// opposed to TestAttachServerToNetworkConcurrentRaceOnOnePort, where the
// loser's very next rescan already sees the range definitively full and
// returns ErrNetworkPortsExhausted well within budget), the method must
// still surface ErrNetworkPortsExhausted — never the raw *pgconn.PgError
// constraint-violation error the old code returned as its bare lastErr.
//
// fix-wave-1 rewrite (1b-task-3 review, finding F2): the original version of
// this test raced n=12 unsynchronized goroutines against a single port and
// hoped enough of them landed a genuine write-time collision — empirically
// ~40% of manual runs caught the pre-fix bug (documented in the task-3
// report), i.e. a coin flip, not a regression guard. This version
// manufactures the exact race window the review brief asked for
// ("предзанять порт между SELECT used и UPDATE") deterministically, using
// real Postgres transaction semantics instead of goroutine-count odds:
//
//  1. This test opens its own transaction directly against the store
//     (bypassing AttachServerToNetwork entirely — same package, so s.pool/
//     s.q are reachable), reads the port as free, and writes it to backendA
//     — but does not commit. Postgres now holds an uncommitted
//     servers_network_port_per_node_idx entry for that port (migration 0064;
//     backendA and backendB both default to node na-1, so this is still a
//     same-node collision).
//  2. The real AttachServerToNetwork(backendB, ...) runs concurrently with
//     maxAttachPortRetries temporarily lowered to 1 (already a var for
//     exactly this reason). Its SELECT (read-committed) cannot see step 1's
//     uncommitted write, so it also sees the port as free — it picks the
//     same port and issues its own UPDATE. Postgres's standard behavior for
//     two writers racing the same unique-index entry is to block the second
//     writer on the first, uncommitted one, rather than letting it proceed.
//  3. Only after giving that call a generous window to reach and block on
//     its write does this test commit step 1's transaction. Postgres then
//     immediately fails the blocked writer with a genuine 23505 on
//     servers_network_port_per_node_idx — a real write-time collision, not a
//     rescan-sees-it-full resolution — with its one and only retry attempt
//     already spent, exactly the branch this mandate is about.
//
// The only non-determinism left is whether the sleep below is enough
// wall-clock time for step 2's single SELECT-then-UPDATE round trip to reach
// Postgres and block before this test commits — a one-sided, generously
// bounded wait for one fast local query, not a symmetric multi-goroutine
// race. Verified per the fix-wave-1 report: reverting the store.go fix
// (restoring the bare `return 0, lastErr` tail) makes this version fail
// 5/5 runs; the prior n=12 version only failed ~4/10.
// seedNetwork creates a network owned by acc, labeled for readability in test
// failure messages. CreateNetwork still takes a proxy_server_id argument
// (task 4 does not touch CreateNetwork's signature — the anchor column stays
// readable for the currently-deployed control-plane during the expand-only
// rollout; task 5+ retires it), and — since task 6's 2026-08-15 spec
// correction — that argument now ALSO becomes a real per-node member,
// atomically, so the anchor must be a genuine VELOCITY server, not a
// throwaway PAPER one (a non-VELOCITY anchor would make CreateNetwork itself
// fail with store.ErrProxyNotUpdated). It lives on its own dedicated node
// ("seedanchor-"+label, via seedServerOn/ensureNode below) specifically so it
// never collides with a test's OWN explicitly-placed proxy on na-1/eu-1 (the
// per-node unique index is scoped to (network_id, node_id) — see migration
// 0066 — so two DIFFERENT nodes on the SAME network never collide). The
// multi-region tests below still exercise proxy membership primarily through
// their own explicit AddProxyToNetwork calls; this anchor is an unavoidable
// extra member of every network seedNetwork creates now, not the subject
// under test — TestListNetworkProxies accounts for it in its count.
func seedNetwork(t *testing.T, s *Store, acc, label string) string {
	t.Helper()
	ctx := context.Background()
	anchor := seedServerOn(t, s, acc, "anchor-"+label, "VELOCITY", "seedanchor-"+label)
	net, err := s.CreateNetwork(ctx, "net-"+label+"-"+randID(), acc, anchor.ID, "na")
	if err != nil {
		t.Fatalf("seedNetwork %s: %v", label, err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })
	return net.ID
}

// ensureNode upserts nodeID so a server can be seeded on it, and cleans it
// (and anything left on it) up afterward. testStore/freshStore never
// truncate the nodes table (task-4 brief trap #1), so a leftover row from a
// previous run would collide on nodes_pkey with another test's raw insert —
// same pattern TestNetworkPortIsUniquePerNodeNotGlobally already uses for
// "eu-1" above.
func ensureNode(t *testing.T, s *Store, nodeID string) {
	t.Helper()
	if nodeID == "na-1" {
		return // pre-seeded by migration 0022; never delete it
	}
	ctx := context.Background()
	if err := s.UpsertNode(ctx, Node{
		ID: nodeID, Region: nodeID, Label: nodeID, Kind: "local",
		Endpoint: "127.0.0.1:9092", PublicHost: nodeID + ".example.com", State: "active",
	}); err != nil {
		t.Fatalf("ensureNode %s: %v", nodeID, err)
	}
	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = s.pool.Exec(cctx, "DELETE FROM servers WHERE node_id = $1", nodeID)
		_, _ = s.pool.Exec(cctx, "DELETE FROM nodes WHERE id = $1", nodeID)
	})
}

// seedServerOn creates a server of type typ on nodeID, owned by acc, with a
// randomized id derived from label (task-4 brief calls for fixed ids like
// "px-na", but testStore/freshStore never truncate servers between runs —
// see TestNetworkPortIsUniquePerNodeNotGlobally's comment on the same trap —
// so a literal id would collide on servers_pkey on a second -count=1 run).
func seedServerOn(t *testing.T, s *Store, acc, label, typ, nodeID string) Server {
	t.Helper()
	ctx := context.Background()
	ensureNode(t, s, nodeID)
	id := label + "-" + randID()
	srv, err := s.CreateServer(ctx, Server{
		ID: id, Hostname: id + ".host", Container: "mc_" + id,
		AccountID: acc, Type: typ, NodeID: nodeID,
	})
	if err != nil {
		t.Fatalf("seedServerOn %s: %v", label, err)
	}
	t.Cleanup(func() { _, _ = s.DeleteServer(ctx, srv.ID) })
	return srv
}

// TestNetworkProxyForNodeResolvesPerNode covers migration 0066's core
// multi-region derivation (task-4 brief, spec §4.1): a network holds one
// proxy PER NODE, and a backend's proxy is derived from its node — not from
// a single anchor column.
func TestNetworkProxyForNodeResolvesPerNode(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "net-mr")

	pxNA := seedServerOn(t, s, acc, "px-na", "VELOCITY", "na-1")
	pxEU := seedServerOn(t, s, acc, "px-eu", "VELOCITY", "eu-1")
	if err := s.AddProxyToNetwork(ctx, pxNA.ID, netID); err != nil {
		t.Fatalf("AddProxyToNetwork na: %v", err)
	}
	if err := s.AddProxyToNetwork(ctx, pxEU.ID, netID); err != nil {
		t.Fatalf("AddProxyToNetwork eu: %v", err)
	}

	got, err := s.NetworkProxyForNode(ctx, netID, "eu-1")
	if err != nil || got != pxEU.ID {
		t.Fatalf("NetworkProxyForNode(eu-1) = %q, %v; want %q", got, err, pxEU.ID)
	}
	// A node with no proxy of this network is not an error — it is the
	// signal AttachServer turns into a friendly refusal.
	got, err = s.NetworkProxyForNode(ctx, netID, "na-2")
	if err != nil || got != "" {
		t.Fatalf("NetworkProxyForNode(na-2) = %q, %v; want \"\", nil", got, err)
	}
}

// TestSecondProxyOnSameNodeIsSentinel proves the DB, not the app layer, is
// the race-safe boundary for "one proxy per node per network" — same role
// migration 0053 played for the old single-anchor model.
func TestSecondProxyOnSameNodeIsSentinel(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "net-mr2")
	px1 := seedServerOn(t, s, acc, "px-1", "VELOCITY", "na-1")
	px2 := seedServerOn(t, s, acc, "px-2", "VELOCITY", "na-1")

	if err := s.AddProxyToNetwork(ctx, px1.ID, netID); err != nil {
		t.Fatalf("first proxy: %v", err)
	}
	if err := s.AddProxyToNetwork(ctx, px2.ID, netID); !errors.Is(err, ErrProxyAlreadyOnNode) {
		t.Fatalf("second proxy on the same node: got %v, want ErrProxyAlreadyOnNode", err)
	}
}

// TestAddProxyToNetworkRefusesToStealFromAnotherNetwork covers the task-6
// review fix-round Critical finding: before the query.sql predicate
// requiring a blank network_id (or one already equal to @network_id)
// existed, AddProxyToNetwork's UPDATE matched ANY VELOCITY row by id
// regardless of its current network_id, so attaching a proxy already serving
// network A onto network B silently tore it out of A — no error, no audit
// trail on A's side, and A's
// node would report NetworkProxyForNode == "" (an orphaned region) from that
// moment on. Proves both halves: the steal attempt is rejected with the new
// ErrProxyInOtherNetwork sentinel, AND network A's membership survives
// completely untouched.
func TestAddProxyToNetworkRefusesToStealFromAnotherNetwork(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netA := seedNetwork(t, s, acc, "net-steal-a")
	netB := seedNetwork(t, s, acc, "net-steal-b")
	px := seedServerOn(t, s, acc, "px-steal", "VELOCITY", "eu-1")

	if err := s.AddProxyToNetwork(ctx, px.ID, netA); err != nil {
		t.Fatalf("attach px to netA: %v", err)
	}

	err := s.AddProxyToNetwork(ctx, px.ID, netB)
	if !errors.Is(err, ErrProxyInOtherNetwork) {
		t.Fatalf("AddProxyToNetwork(px already on netA, target netB) = %v, want ErrProxyInOtherNetwork", err)
	}

	// netA must still have px — the attempt on netB must not have stolen it.
	got, err := s.NetworkProxyForNode(ctx, netA, "eu-1")
	if err != nil || got != px.ID {
		t.Fatalf("NetworkProxyForNode(netA, eu-1) after the rejected steal = %q, %v; want %q, nil", got, err, px.ID)
	}
	gotB, err := s.NetworkProxyForNode(ctx, netB, "eu-1")
	if err != nil || gotB != "" {
		t.Fatalf("NetworkProxyForNode(netB, eu-1) after the rejected steal = %q, %v; want \"\", nil (netB must stay empty)", gotB, err)
	}

	// Re-affirming membership in the SAME network it's already on must still
	// succeed (idempotent — this is not "another" network).
	if err := s.AddProxyToNetwork(ctx, px.ID, netA); err != nil {
		t.Fatalf("AddProxyToNetwork(px, its own current network netA): %v", err)
	}
}

// TestCreateNetworkRefusesToStealProxyFromAnotherNetwork covers the "second
// door" onto the same hole (task-6 review fix-round, Critical): a proxy that
// is already a per-node member of network A (via a prior AddProxyToNetwork,
// standing in for AttachProxy) must not be silently re-anchored into a BRAND
// NEW network via CreateNetwork either. CreateNetwork's own transaction
// enrolls its proxy through the same guarded AddProxyToNetwork query, so this
// must fail with ErrProxyInOtherNetwork, roll back cleanly (no half-built
// network row survives), and leave network A's membership untouched.
func TestCreateNetworkRefusesToStealProxyFromAnotherNetwork(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netA := seedNetwork(t, s, acc, "net-steal2-a")
	px := seedServerOn(t, s, acc, "px-steal2", "VELOCITY", "eu-1")
	if err := s.AddProxyToNetwork(ctx, px.ID, netA); err != nil {
		t.Fatalf("attach px to netA: %v", err)
	}

	before, err := s.ListNetworksByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount before: %v", err)
	}

	_, err = s.CreateNetwork(ctx, "net-"+randID(), acc, px.ID, "eu")
	if !errors.Is(err, ErrProxyInOtherNetwork) {
		t.Fatalf("CreateNetwork with px already on netA = %v, want ErrProxyInOtherNetwork", err)
	}

	// No half-built network survived the rolled-back transaction.
	after, err := s.ListNetworksByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount after: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("ListNetworksByAccount after the rejected CreateNetwork = %d networks, want %d (no half-built row)", len(after), len(before))
	}

	// netA must still have px.
	got, err := s.NetworkProxyForNode(ctx, netA, "eu-1")
	if err != nil || got != px.ID {
		t.Fatalf("NetworkProxyForNode(netA, eu-1) after the rejected CreateNetwork = %q, %v; want %q, nil", got, err, px.ID)
	}
}

// TestAddProxyToNetworkUnknownIDIsError covers review fix-round-1 (Important):
// AddProxyToNetwork's UPDATE matches zero rows for an id that doesn't exist
// at all, and a plain :exec would have reported that as success — the same
// silent-lie shape this repo has hit before (a bulk update returning
// (0, nil), disk usage measured on the wrong node). Must return
// ErrProxyNotUpdated, not nil.
func TestAddProxyToNetworkUnknownIDIsError(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "net-unk")

	err := s.AddProxyToNetwork(ctx, "does-not-exist-"+randID(), netID)
	if !errors.Is(err, ErrProxyNotUpdated) {
		t.Fatalf("AddProxyToNetwork with an unknown id: got %v, want ErrProxyNotUpdated", err)
	}
}

// TestAddProxyToNetworkNonVelocityIsError covers the other zero-rows case
// review fix-round-1 flagged: a real, existing server that just isn't a
// VELOCITY proxy. The query's WHERE clause matches nothing for it either, so
// this must also surface ErrProxyNotUpdated — and the server itself must be
// left completely untouched (no accidental network_id).
func TestAddProxyToNetworkNonVelocityIsError(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "net-nonvel")
	backend := mkBackend(t, s, acc) // defaults to type PAPER, not VELOCITY

	err := s.AddProxyToNetwork(ctx, backend.ID, netID)
	if !errors.Is(err, ErrProxyNotUpdated) {
		t.Fatalf("AddProxyToNetwork on a non-VELOCITY server: got %v, want ErrProxyNotUpdated", err)
	}

	got, err := s.GetServer(ctx, backend.ID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.NetworkID != "" {
		t.Fatalf("non-VELOCITY server has NetworkID = %q after a rejected AddProxyToNetwork, want untouched (\"\")", got.NetworkID)
	}
}

// TestListNetworkProxies covers the panel's region-by-region membership
// list: every VELOCITY member of a network, ordered by id, and nothing else
// (a backend attached via SetServerNetwork must not show up here).
func TestListNetworkProxies(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "net-lnp")

	px1 := seedServerOn(t, s, acc, "px-a", "VELOCITY", "na-1")
	px2 := seedServerOn(t, s, acc, "px-b", "VELOCITY", "eu-1")
	if err := s.AddProxyToNetwork(ctx, px1.ID, netID); err != nil {
		t.Fatalf("AddProxyToNetwork px1: %v", err)
	}
	if err := s.AddProxyToNetwork(ctx, px2.ID, netID); err != nil {
		t.Fatalf("AddProxyToNetwork px2: %v", err)
	}

	backend := mkBackend(t, s, acc)
	if err := s.SetServerNetwork(ctx, backend.ID, netID, true); err != nil {
		t.Fatalf("SetServerNetwork backend: %v", err)
	}

	got, err := s.ListNetworkProxies(ctx, netID)
	if err != nil {
		t.Fatalf("ListNetworkProxies: %v", err)
	}
	// 3, not 2 (task-6, 2026-08-15): seedNetwork's own anchor is now a real
	// VELOCITY member of netID too (CreateNetwork enrolls it atomically), on
	// its own dedicated node — see seedNetwork's doc comment.
	if len(got) != 3 || !containsID(got, px1.ID) || !containsID(got, px2.ID) {
		t.Fatalf("ListNetworkProxies = %v, want 3 entries including %q and %q", got, px1.ID, px2.ID)
	}
	if containsID(got, backend.ID) {
		t.Fatalf("ListNetworkProxies = %v, must not include non-VELOCITY backend %q", got, backend.ID)
	}
}

// TestBackendsOnNode covers the task-8 query backing proxyHasBackends and
// AttachProxy's post-write repush (internal/api): only non-VELOCITY members
// of the exact (networkID, nodeID) pair come back — not the VELOCITY proxy
// itself on that same node, not a backend of the SAME network on a
// DIFFERENT node, and not a backend of a DIFFERENT network on the SAME node.
func TestBackendsOnNode(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "bon")

	proxy := seedServerOn(t, s, acc, "px-na", "VELOCITY", "na-1")
	if err := s.AddProxyToNetwork(ctx, proxy.ID, netID); err != nil {
		t.Fatalf("AddProxyToNetwork: %v", err)
	}
	backendNA := mkBackendOnNode(t, s, acc, "na-1")
	if err := s.SetServerNetwork(ctx, backendNA.ID, netID, true); err != nil {
		t.Fatalf("SetServerNetwork backendNA: %v", err)
	}

	// Same network, a DIFFERENT node — must not show up under na-1.
	ensureNode(t, s, "bon-eu-1")
	backendEU := mkBackendOnNode(t, s, acc, "bon-eu-1")
	if err := s.SetServerNetwork(ctx, backendEU.ID, netID, true); err != nil {
		t.Fatalf("SetServerNetwork backendEU: %v", err)
	}

	// A DIFFERENT network, the SAME node — must not show up either.
	otherNet := seedNetwork(t, s, acc, "bon-other")
	otherBackend := mkBackendOnNode(t, s, acc, "na-1")
	if err := s.SetServerNetwork(ctx, otherBackend.ID, otherNet, true); err != nil {
		t.Fatalf("SetServerNetwork otherBackend: %v", err)
	}

	got, err := s.BackendsOnNode(ctx, netID, "na-1")
	if err != nil {
		t.Fatalf("BackendsOnNode: %v", err)
	}
	if len(got) != 1 || got[0] != backendNA.ID {
		t.Fatalf("BackendsOnNode(netID, na-1) = %v, want [%q] (proxy excluded by type, backendEU excluded by node, otherBackend excluded by network)", got, backendNA.ID)
	}
}

// TestBackendsOnNodeEmptyForFreshNetwork: a brand new network's anchor node
// has no backends yet — an honest empty slice, not an error (rule 6: no data
// is a real answer, not a failure).
func TestBackendsOnNodeEmptyForFreshNetwork(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "bon-empty")

	got, err := s.BackendsOnNode(ctx, netID, "na-1")
	if err != nil {
		t.Fatalf("BackendsOnNode: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("BackendsOnNode = %v, want empty", got)
	}
}

func TestAttachServerToNetworkRetriesExhaustedIsSentinel(t *testing.T) {
	origRetries := maxAttachPortRetries
	maxAttachPortRetries = 1
	t.Cleanup(func() { maxAttachPortRetries = origRetries })

	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	const from, to = 31600, 31600    // exactly one slot
	backendA := mkBackend(t, s, acc) // pre-occupies the port, held open uncommitted
	backendB := mkBackend(t, s, acc) // the real AttachServerToNetwork call under test

	txA, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer txA.Rollback(ctx) // no-op after a successful Commit below

	qA := s.q.WithTx(txA)
	used, err := qA.UsedNetworkPorts(ctx)
	if err != nil {
		t.Fatalf("txA UsedNetworkPorts: %v", err)
	}
	for _, p := range used {
		if int(p) == from {
			t.Fatalf("port %d already used before the test even starts — picked a bad port constant", from)
		}
	}
	if err := qA.SetServerNetworkPort(ctx, sqlc.SetServerNetworkPortParams{
		ID:                 backendA.ID,
		NetworkID:          net.ID,
		PublicJoinDisabled: true,
		NetworkPort:        int32(from),
	}); err != nil {
		t.Fatalf("txA SetServerNetworkPort: %v", err)
	}
	// txA now holds an UNCOMMITTED servers_network_port_per_node_idx entry for
	// `from` — the "port taken between SELECT and UPDATE" window the review
	// mandate describes, built from a real held-open transaction rather than
	// a production-code test hook.

	var bPort int
	var bErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		bPort, bErr = s.AttachServerToNetwork(ctx, backendB.ID, net.ID, true, from, to)
	}()

	// Generous window for the concurrent call's SELECT (sees `from` as free
	// — txA hasn't committed) and UPDATE (blocks on txA's uncommitted entry)
	// to both land before txA resolves the race by committing.
	time.Sleep(300 * time.Millisecond)

	if err := txA.Commit(ctx); err != nil {
		t.Fatalf("commit txA: %v", err)
	}
	<-done

	if !errors.Is(bErr, ErrNetworkPortsExhausted) {
		t.Fatalf("AttachServerToNetwork (loser) = port %d, err %v (%T); want ErrNetworkPortsExhausted from the exhausted-retries branch, not a raw unique-violation leak", bPort, bErr, bErr)
	}
}

// TestNetworkAuthModeDefaultsToPremium covers migration 0067's DEFAULT
// (network-config-ownership Task 6 addendum §2): a freshly created network
// must read back "premium" without any explicit write — the safe default
// (an unprompted player is rejected) that never silently rewrites an
// existing row, since the migration only ever runs once per column.
func TestNetworkAuthModeDefaultsToPremium(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	if net.AuthMode != "premium" {
		t.Fatalf("CreateNetwork response AuthMode = %q, want premium", net.AuthMode)
	}
	got, err := s.NetworkAuthMode(ctx, net.ID)
	if err != nil {
		t.Fatalf("NetworkAuthMode: %v", err)
	}
	if got != "premium" {
		t.Fatalf("NetworkAuthMode = %q, want premium", got)
	}
}

// TestSetNetworkAuthModeWritesAndReads covers the write path
// (network-config-ownership Task 6): SetNetworkAuthMode's write is visible
// both through NetworkAuthMode's dedicated read (what specForWatch uses on
// every spec push, addendum §3.1) and through ListNetworksByAccount's row
// (what the API's networkToPB-adjacent paths would see), proving the two
// read paths can never disagree because they read the same column.
func TestSetNetworkAuthModeWritesAndReads(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	if err := s.SetNetworkAuthMode(ctx, net.ID, "offline"); err != nil {
		t.Fatalf("SetNetworkAuthMode: %v", err)
	}

	got, err := s.NetworkAuthMode(ctx, net.ID)
	if err != nil {
		t.Fatalf("NetworkAuthMode: %v", err)
	}
	if got != "offline" {
		t.Fatalf("NetworkAuthMode = %q, want offline", got)
	}

	list, err := s.ListNetworksByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount: %v", err)
	}
	found := false
	for _, n := range list {
		if n.ID == net.ID {
			found = true
			if n.AuthMode != "offline" {
				t.Fatalf("ListNetworksByAccount row AuthMode = %q, want offline", n.AuthMode)
			}
		}
	}
	if !found {
		t.Fatalf("network %s not found in ListNetworksByAccount", net.ID)
	}
}

// TestListNetworkServers covers the union query backing SetNetworkAuthMode's
// whole-network repush (network-config-ownership Task 6): every member —
// proxies AND backends, across every node — must come back, unlike
// ListNetworkProxies (VELOCITY only) and BackendsOnNode (one node only).
func TestListNetworkServers(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "lns")

	pxEU := seedServerOn(t, s, acc, "px-eu", "VELOCITY", "lns-eu-1")
	if err := s.AddProxyToNetwork(ctx, pxEU.ID, netID); err != nil {
		t.Fatalf("AddProxyToNetwork px-eu: %v", err)
	}
	backendNA := mkBackend(t, s, acc)
	if err := s.SetServerNetwork(ctx, backendNA.ID, netID, true); err != nil {
		t.Fatalf("SetServerNetwork backendNA: %v", err)
	}
	backendEU := mkBackendOnNode(t, s, acc, "lns-eu-1")
	if err := s.SetServerNetwork(ctx, backendEU.ID, netID, true); err != nil {
		t.Fatalf("SetServerNetwork backendEU: %v", err)
	}

	// A different network's member must never show up.
	otherNet := seedNetwork(t, s, acc, "lns-other")
	otherBackend := mkBackend(t, s, acc)
	if err := s.SetServerNetwork(ctx, otherBackend.ID, otherNet, true); err != nil {
		t.Fatalf("SetServerNetwork otherBackend: %v", err)
	}

	got, err := s.ListNetworkServers(ctx, netID)
	if err != nil {
		t.Fatalf("ListNetworkServers: %v", err)
	}
	// seedNetwork's own anchor proxy is a real member too (task-6, 2026-08-15
	// spec correction) — 4 total: anchor + px-eu + backendNA + backendEU.
	if len(got) != 4 || !containsID(got, pxEU.ID) || !containsID(got, backendNA.ID) || !containsID(got, backendEU.ID) {
		t.Fatalf("ListNetworkServers = %v, want 4 entries including %q, %q, %q", got, pxEU.ID, backendNA.ID, backendEU.ID)
	}
	if containsID(got, otherBackend.ID) {
		t.Fatalf("ListNetworkServers = %v, must not include a different network's member %q", got, otherBackend.ID)
	}
}

// TestNetworkAuthModeCheckConstraint covers migration 0067's CHECK constraint
// (network-config-ownership Task 6 fix-1): the auth_mode column accepts only
// 'premium' and 'offline' — any attempt to write a third value must fail at
// the database level. This guards against silent misconfiguration: a network
// with an unknown auth_mode is not a single-row error; the renderer reads it
// once and rejects the entire network configuration, blocking EVERY member
// from booting. The constraint catches the bad write immediately instead.
func TestNetworkAuthModeCheckConstraint(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	// Attempt to directly update auth_mode to an invalid value ("cracked")
	// that is not in the allowed set ('premium', 'offline'). The CHECK
	// constraint must reject this at the database level.
	_, err = s.pool.Exec(ctx, "UPDATE server_networks SET auth_mode = $1 WHERE id = $2", "cracked", net.ID)
	if err == nil {
		t.Fatal("UPDATE with invalid auth_mode = 'cracked' must fail with CHECK constraint violation, got nil")
	}

	// Verify the constraint error is a check violation (contains "check" in error)
	if !strings.Contains(strings.ToLower(err.Error()), "check") && !strings.Contains(err.Error(), "23514") {
		// 23514 is PostgreSQL's check_violation SQLSTATE code
		t.Fatalf("UPDATE with invalid auth_mode = 'cracked' failed, but error does not appear to be a CHECK constraint violation: %v", err)
	}

	// Verify the row still has the valid default "premium" and was not partially modified
	got, err := s.NetworkAuthMode(ctx, net.ID)
	if err != nil {
		t.Fatalf("NetworkAuthMode: %v", err)
	}
	if got != "premium" {
		t.Fatalf("after failed UPDATE, NetworkAuthMode = %q, want premium (unchanged)", got)
	}
}
