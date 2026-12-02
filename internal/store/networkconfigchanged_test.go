package store

import (
	"context"
	"testing"
	"time"
)

// getNetwork re-fetches a network by id via ListNetworksByAccount — there is
// no standalone GetNetworkByID (server_networks rows are only ever read
// scoped to an account, mirroring the API layer's ownNetwork), so a test that
// needs a fresh row after a mutation goes through the same list-and-find any
// production caller would.
func getNetwork(t *testing.T, s *Store, acc, id string) Network {
	t.Helper()
	list, err := s.ListNetworksByAccount(context.Background(), acc)
	if err != nil {
		t.Fatalf("ListNetworksByAccount: %v", err)
	}
	for _, n := range list {
		if n.ID == id {
			return n
		}
	}
	t.Fatalf("network %s not found in account %s's list", id, acc)
	return Network{}
}

// These tests cover task 7 (network-config-ownership, migration 0068): every
// mutation that changes what a network's proxy/backend renderers (task 4/5)
// would produce must bump server_networks.config_changed_at, in the same
// transaction as the mutation itself — design spec §4.2a derives "unapplied
// changes" for a proxy from comparing this column against that proxy's own
// last successful start (servers.last_active_at). A missed path here is the
// exact silent lie the arc exists to remove: the panel would report "in
// sync" for a proxy whose live, already-rendered config no longer matches
// what the owner asked for.
//
// One test per path found during the audit (task-7 report lists all of
// them): SetNetworkAuthMode (auth mode change), AttachServerToNetwork
// (backend attach), SetServerNetwork's detach branch (backend detach — the
// production shape behind api.DetachServer AND, via
// cmd/controlplane/networkdetach.go's shared detachNetworkMember, the
// fleet-drain/admin-migrate node-move paths), AddProxyToNetwork (a
// SUBSEQUENT proxy joining a node — CreateNetwork's own first-proxy
// enrollment needs no separate touch, see its test below),
// UpdateServerHostname (a network member's hostname rewrite — ReconcileDNS,
// region-less addressing), and DeleteServer (a network member's row
// disappearing without ever going through DetachServer first).

func TestSetNetworkAuthModeBumpsConfigChangedAt(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	before := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	time.Sleep(20 * time.Millisecond)

	if err := s.SetNetworkAuthMode(ctx, net.ID, "offline"); err != nil {
		t.Fatalf("SetNetworkAuthMode: %v", err)
	}

	after := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	if !after.After(before) {
		t.Fatalf("config_changed_at after SetNetworkAuthMode = %v, want later than %v", after, before)
	}
}

func TestAttachServerToNetworkBumpsConfigChangedAt(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	before := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	time.Sleep(20 * time.Millisecond)

	b := mkBackend(t, s, acc)
	if _, err := s.AttachServerToNetwork(ctx, b.ID, net.ID, true, 33000, 33010); err != nil {
		t.Fatalf("AttachServerToNetwork: %v", err)
	}

	after := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	if !after.After(before) {
		t.Fatalf("config_changed_at after AttachServerToNetwork = %v, want later than %v", after, before)
	}
}

func TestSetServerNetworkDetachBumpsConfigChangedAt(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	b := mkBackend(t, s, acc)
	if _, err := s.AttachServerToNetwork(ctx, b.ID, net.ID, true, 33100, 33110); err != nil {
		t.Fatalf("AttachServerToNetwork: %v", err)
	}

	before := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	time.Sleep(20 * time.Millisecond)

	// Detach: the production shape (api.DetachServer, and — via
	// cmd/controlplane/networkdetach.go's shared detachNetworkMember —
	// fleet.Manager.Drain and servermove.Mover.Move) all call exactly this
	// with networkID="".
	if err := s.SetServerNetwork(ctx, b.ID, "", false); err != nil {
		t.Fatalf("SetServerNetwork detach: %v", err)
	}

	after := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	if !after.After(before) {
		t.Fatalf("config_changed_at after detach = %v, want later than %v", after, before)
	}
}

// TestCreateNetworkNeedsNoExplicitTouch proves the OTHER half of the
// AddProxyToNetwork story: CreateNetwork enrolls its own proxy as the
// network's first per-node member atomically with the INSERT (via
// q.AddProxyToNetwork inside CreateNetwork's own transaction, not through the
// standalone Store.AddProxyToNetwork method task 7 changed) — the row's
// config_changed_at DEFAULT (migration 0068) already lands at that same
// instant, so no separate bump is needed or added for this path. This test
// only pins down that config_changed_at is actually populated (non-zero) at
// creation, not synthetically forced equal to created_at.
func TestCreateNetworkNeedsNoExplicitTouch(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)

	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	if net.ConfigChangedAt.IsZero() {
		t.Fatal("ConfigChangedAt is zero on a freshly created network, want DEFAULT now()")
	}
}

func TestAddProxyToNetworkBumpsConfigChangedAt(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	netID := seedNetwork(t, s, acc, "cfgbump")

	before := getNetwork(t, s, acc, netID).ConfigChangedAt
	time.Sleep(20 * time.Millisecond)

	// A SUBSEQUENT proxy on a different node — not seedNetwork's own anchor —
	// exercising the standalone Store.AddProxyToNetwork method (api.AttachProxy's
	// production path), not CreateNetwork's internal first-proxy enrollment.
	px2 := seedServerOn(t, s, acc, "px2", "VELOCITY", "eu-1")
	if err := s.AddProxyToNetwork(ctx, px2.ID, netID); err != nil {
		t.Fatalf("AddProxyToNetwork: %v", err)
	}

	after := getNetwork(t, s, acc, netID).ConfigChangedAt
	if !after.After(before) {
		t.Fatalf("config_changed_at after AddProxyToNetwork = %v, want later than %v", after, before)
	}
}

func TestUpdateServerHostnameBumpsConfigChangedAtForNetworkMember(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	b := mkBackend(t, s, acc)
	if _, err := s.AttachServerToNetwork(ctx, b.ID, net.ID, true, 33200, 33210); err != nil {
		t.Fatalf("AttachServerToNetwork: %v", err)
	}

	before := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	time.Sleep(20 * time.Millisecond)

	// networkMemberName (clustersvc/controlserver.go) keys a network member's
	// velocity.toml [servers] entry off the HOSTNAME's first label, not the
	// immutable server id — so rewriting the hostname changes what the proxy
	// would render next, even though NetworkID itself never moves.
	newHost := "renamed-" + randID() + ".host"
	if _, err := s.UpdateServerHostname(ctx, b.ID, newHost, nil); err != nil {
		t.Fatalf("UpdateServerHostname: %v", err)
	}

	after := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	if !after.After(before) {
		t.Fatalf("config_changed_at after UpdateServerHostname = %v, want later than %v", after, before)
	}
}

// TestUpdateServerHostnameOfUnattachedServerDoesNotError is a defensive
// regression check on the NetworkID=="" branch: UpdateServerHostname must
// stay a normal, error-free rename for the common case (most servers are not
// network members) — it must not, say, try to TouchNetworkConfigChanged("")
// against a nonexistent server_networks row.
func TestUpdateServerHostnameOfUnattachedServerDoesNotError(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	b := mkBackend(t, s, acc)

	if _, err := s.UpdateServerHostname(ctx, b.ID, "unattached-"+randID()+".host", nil); err != nil {
		t.Fatalf("UpdateServerHostname on an unattached server: %v", err)
	}
}

func TestDeleteServerBumpsConfigChangedAtForNetworkMember(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	b := mkBackend(t, s, acc)
	if _, err := s.AttachServerToNetwork(ctx, b.ID, net.ID, true, 33300, 33310); err != nil {
		t.Fatalf("AttachServerToNetwork: %v", err)
	}

	before := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	time.Sleep(20 * time.Millisecond)

	// No RPC/store path detaches a server from its network before deleting
	// it — DeleteServer must bump config_changed_at on its own, or a live
	// proxy's already-rendered [servers] block keeps listing a member that no
	// longer exists with nothing telling the panel it's stale.
	if _, err := s.DeleteServer(ctx, b.ID); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}

	after := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	if !after.After(before) {
		t.Fatalf("config_changed_at after DeleteServer = %v, want later than %v", after, before)
	}
}

// TestDeleteServerUnknownIDIsNoop pins down DeleteServer's pre-task-7
// contract for an id that does not exist: (0, nil), not an error — task 7
// changed the implementation to read the row first (to learn its NetworkID
// before the row is gone), and a missing row must keep behaving as a no-op,
// not start surfacing pgx.ErrNoRows to callers that never checked for one
// before.
func TestDeleteServerUnknownIDIsNoop(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	n, err := s.DeleteServer(ctx, "does-not-exist-"+randID())
	if err != nil {
		t.Fatalf("DeleteServer on an unknown id: %v", err)
	}
	if n != 0 {
		t.Fatalf("DeleteServer on an unknown id returned rows=%d, want 0", n)
	}
}

// TestSetServerNetworkUnknownIDIsNoop pins down SetServerNetwork's pre-task-7
// contract for a serverID that does not exist: nil, not an error — the old
// bare :exec UPDATE matched zero rows and silently reported success (same
// shape DeleteServerUnknownIDIsNoop pins for DeleteServer, above). Task 7's
// transactional rewrite added a GetServer preread (to learn the server's OLD
// network before the write) that surfaced pgx.ErrNoRows on this path instead
// — a real regression caught in task-7 fix-round-1 review: detachNetworkMember
// (cmd/controlplane/networkdetach.go, shared by fleet.Manager.Drain and
// servermove.Mover.Move) reads its server list well before calling this, so
// an owner deleting their own server in that window turned a harmless race
// into a hard error that cordons the draining node via stallDrain.
// api.DetachServer checks existence first and was never at risk, but nothing
// pinned the no-op contract itself in either direction. Also confirms the
// no-op moves nothing: a real network's config_changed_at must stay exactly
// where it was (there is nothing to touch when the write never happened).
func TestSetServerNetworkUnknownIDIsNoop(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc, proxyID := seedAccountAndProxy(t, s)
	net, err := s.CreateNetwork(ctx, "net-"+randID(), acc, proxyID, "na")
	if err != nil {
		t.Fatalf("CreateNetwork: %v", err)
	}
	t.Cleanup(func() { _, _, _ = s.DeleteNetworkCascade(ctx, net.ID, acc) })

	before := getNetwork(t, s, acc, net.ID).ConfigChangedAt

	if err := s.SetServerNetwork(ctx, "does-not-exist-"+randID(), net.ID, false); err != nil {
		t.Fatalf("SetServerNetwork on an unknown server id: %v", err)
	}

	after := getNetwork(t, s, acc, net.ID).ConfigChangedAt
	if !after.Equal(before) {
		t.Fatalf("config_changed_at moved on a no-op SetServerNetwork: before=%v after=%v", before, after)
	}
}
