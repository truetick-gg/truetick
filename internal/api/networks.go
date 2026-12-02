package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// NetworksStore is the subset of *store.Store the network RPCs need
// (ADR-0050). Satisfied by *store.Store.
//
// Network-row CRUD only — mutations that change a SERVER's row (attach,
// detach, cascade-delete's detach side-effect) go through the Cache
// interface instead (SetServerNetwork/DeleteNetworkCascade there), not this
// one, so they repush the affected server's spec to its owning agent
// (task-6 fix wave I1). A network row itself is never part of a ServerSpec,
// so CreateNetwork/ListNetworksByAccount/NetworkExistsForProxy have no agent
// to notify and can stay store-direct.
type NetworksStore interface {
	CreateNetwork(ctx context.Context, id, accountID, proxyServerID, region string) (store.Network, error)
	ListNetworksByAccount(ctx context.Context, accountID string) ([]store.Network, error)
	// NetworkExistsForProxy backs TWO guards: the CreateNetwork
	// one-network-per-proxy check (task-6 fix wave I2 — a second network may
	// not be anchored on a proxy that already anchors one, ambiguous for the
	// 1b resolver), and HALF of proxyBlocksRemoval's composite delete/
	// type-change guard (task 8, review fix round 1, Critical). That second
	// use is load-bearing in a way proxyHasBackends alone cannot cover:
	// server_networks.proxy_server_id (migration 0052) is `ON DELETE CASCADE`
	// and NEVER updated after CreateNetwork — it is the network's permanent
	// anchor. Deleting that one server row, even when its OWN node currently
	// has zero backends (the common multi-region shape: the anchor's node is
	// often empty while every real backend lives behind a DIFFERENT proxy,
	// added later via AttachProxy, in a different region), cascades the
	// entire server_networks row away. Every other proxy/backend still
	// pointing at that now-nonexistent network_id is orphaned silently —
	// ownNetwork returns NotFound for that id forever, DeleteNetwork/
	// AttachProxy/AttachServer on it are dead, and routing keeps working
	// (specs live on servers, not server_networks) so nothing surfaces the
	// breakage. proxyHasBackends alone (task 8's first cut) missed exactly
	// this case — reproduced on a live schema (goose to 0066, `DELETE FROM
	// servers WHERE id='<anchor>'`) during review.
	NetworkExistsForProxy(ctx context.Context, proxyServerID string) (bool, error)
	// AddProxyToNetwork/NetworkProxyForNode/ListNetworkProxies back AttachProxy
	// and the panel's per-node proxy listing (multi-region networks, task-6,
	// 2026-08-15 spec). These stay on NetworksStore, not Cache, unlike
	// AttachServer/DetachServer's server-row mutations above — AddProxyToNetwork
	// mutates a server row (servers.network_id) too, but AttachProxy itself
	// repushes the affected specs via s.cache.RepushServerSpecs afterward (task
	// 8), the same effect Cache's own write-through wrappers give the other
	// mutators, without moving the write itself onto Cache.
	AddProxyToNetwork(ctx context.Context, proxyServerID, networkID string) error
	NetworkProxyForNode(ctx context.Context, networkID, nodeID string) (string, error)
	ListNetworkProxies(ctx context.Context, networkID string) ([]string, error)
	// BackendsOnNode lists the non-proxy members of (networkID, nodeID) — see
	// proxyHasBackends (service.go) and AttachProxy's post-write repush below.
	BackendsOnNode(ctx context.Context, networkID, nodeID string) ([]string, error)
	// SetNetworkAuthMode/ListNetworkServers back SetNetworkAuthMode below
	// (network-config-ownership Task 6): the mode is a property of the whole
	// network, so the write and its repush both need EVERY member (proxies
	// and backends, on every node) — narrower than ListNetworkProxies
	// (VELOCITY only) or BackendsOnNode (one node only).
	SetNetworkAuthMode(ctx context.Context, id, mode string) error
	ListNetworkServers(ctx context.Context, networkID string) ([]string, error)
}

// SetNetworksStore wires the server-networks store port (ADR-0050; called
// from main.go after construction, mirroring SetApiKeys/SetAuditStore).
func (s *Service) SetNetworksStore(n NetworksStore) { s.networks = n }

// newNetworkID returns a random opaque id for a server_networks row. Unlike
// server ids (client-supplied — they can become part of a hostname), a
// network has no user-facing name of its own (design spec §4), so there is no
// reason to trust a client-chosen value.
func newNetworkID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "net-" + hex.EncodeToString(b)
}

// networkToPB converts a store.Network to its wire form, including the
// per-node proxy membership list (proxy_server_ids) via ListNetworkProxies —
// the ONE shared helper every network RPC response goes through
// (CreateNetwork/ListNetworks/AttachProxy), so the response shape can never
// drift between handlers the way a copy-pasted literal would.
func (s *Service) networkToPB(ctx context.Context, n store.Network) (*pb.Network, error) {
	proxies, err := s.networks.ListNetworkProxies(ctx, n.ID)
	if err != nil {
		log.Printf("networkToPB: ListNetworkProxies %q: %v", n.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.Network{
		Id:              n.ID,
		AccountId:       n.AccountID,
		ProxyServerId:   n.ProxyServerID,
		Region:          n.Region,
		CreatedAt:       timestamppb.New(n.CreatedAt),
		ProxyServerIds:  proxies,
		AuthMode:        n.AuthMode,
		ConfigChangedAt: timestamppb.New(n.ConfigChangedAt),
	}, nil
}

// describeProxyNodes turns a list of proxy server ids (from
// ListNetworkProxies) into a human-readable "hostname (node)" list for
// AttachServer's refusal message when the caller's node has no proxy of its
// own — naming where the network's proxies actually live turns a dead-end
// FailedPrecondition into something the owner can act on (add a proxy to
// their node, or move the backend) instead of a trip to support (task-7,
// 2026-08-16 spec). An empty list is reported honestly as "none yet" (rule
// 6) rather than an empty string or omitted claim.
func (s *Service) describeProxyNodes(ctx context.Context, proxyIDs []string) string {
	if len(proxyIDs) == 0 {
		return "none yet"
	}
	parts := make([]string, 0, len(proxyIDs))
	for _, id := range proxyIDs {
		srv, ok := s.cache.GetServer(ctx, id)
		if !ok {
			// Row vanished between ListNetworkProxies's read and this one —
			// name what we still have (the id) rather than dropping it
			// silently from the list.
			parts = append(parts, id)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", srv.Hostname, srv.NodeID))
	}
	return strings.Join(parts, ", ")
}

// proxyHasBackends reports whether srv is a network proxy with at least one
// backend on its node. Two guards call it DIRECTLY — the owner and admin
// plan-change paths (setServerPlanLocked is the shared core for both; a
// plan change never deletes the server row, so proxyHasBackends alone is the
// right, complete condition there — see proxyBlocksRemoval's doc for why
// delete/type-change need one more check on top of this). Two more —
// DeleteServer and versionChangeRefusal's type-change guard — call it
// INDIRECTLY through proxyBlocksRemoval below. Non-VELOCITY servers and
// proxies not on any network trivially report false — nothing to strand.
// Callers must nil-check s.networks themselves first (mirrors every other
// s.networks call site in this package): a nil networks store means the
// feature isn't wired at all, which is "no guard", not "no backends".
func (s *Service) proxyHasBackends(ctx context.Context, srv store.Server) (bool, error) {
	if srv.Type != "VELOCITY" || srv.NetworkID == "" {
		return false, nil
	}
	ids, err := s.networks.BackendsOnNode(ctx, srv.NetworkID, srv.NodeID)
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// proxyBlocksRemoval reports whether srv (a VELOCITY server) may not be
// deleted or retyped away from VELOCITY, and why. It is the composite of two
// INDEPENDENT reasons, either one sufficient on its own (task 8, review fix
// round 1, Critical — proxyHasBackends alone was not, see below):
//
//  1. proxyHasBackends: backends on srv's OWN node depend on it to reach the
//     network at all. This is the half task 8 added that the OLD guard
//     (NetworkExistsForProxy alone) never covered — a proxy joined via
//     AttachProxy (not the network's original anchor) with real backends
//     behind it was deletable before this task, silently orphaning them.
//  2. srv anchors a network at all (NetworkExistsForProxy): deleting the
//     literal row server_networks.proxy_server_id points at cascades the
//     WHOLE network row away (`ON DELETE CASCADE`, migration 0052) even when
//     srv's own node currently has zero backends — the common multi-region
//     shape, where the anchor's node is empty and every real backend lives
//     behind a DIFFERENT, later-attached proxy in another region. This is
//     the OLD guard's job, and proxyHasBackends does not subsume it: "does
//     THIS proxy's node strand a backend" and "does deleting THIS row take
//     the network row down with it" are different questions, and task 8's
//     first cut answered only the first, dropping the second (reproduced on
//     a live schema during review: goose to 0066, `DELETE FROM servers
//     WHERE id='<anchor>'` cascades server_networks away; every other member
//     of that network is left with a network_id pointing at nothing,
//     permanently — ownNetwork 404s forever, DeleteNetwork/AttachProxy/
//     AttachServer on that id are dead, and routing keeps working silently
//     since specs live on servers, not server_networks).
//
// The two reasons get distinct refusal text (reason) because the fix differs:
// detach the backends, or delete the network first.
func (s *Service) proxyBlocksRemoval(ctx context.Context, srv store.Server) (blocked bool, reason string, err error) {
	hasBackends, err := s.proxyHasBackends(ctx, srv)
	if err != nil {
		return false, "", err
	}
	if hasBackends {
		return true, "this proxy has backends on its node; detach them (or delete the network) first in Configure → Network", nil
	}
	isAnchor, err := s.networks.NetworkExistsForProxy(ctx, srv.ID)
	if err != nil {
		return false, "", err
	}
	if isAnchor {
		return true, "this proxy anchors a network; delete the network first in Configure → Network", nil
	}
	return false, "", nil
}

// ownNetwork returns the network with id owned by accountID, or NotFound if
// it doesn't exist or belongs to a different account (no cross-tenant
// existence leak — mirrors ownServer). There is no unscoped by-id store
// lookup: server_networks rows are only ever read scoped to an account (see
// store.ListNetworksByAccount), so this keeps that same scoping at the API
// layer instead of adding a new unscoped store primitive for a handful of
// rows per account.
func (s *Service) ownNetwork(ctx context.Context, accountID, id string) (store.Network, error) {
	nets, err := s.networks.ListNetworksByAccount(ctx, accountID)
	if err != nil {
		log.Printf("ownNetwork: list %q: %v", accountID, err)
		return store.Network{}, status.Error(codes.Internal, "internal error")
	}
	for _, n := range nets {
		if n.ID == id {
			return n, nil
		}
	}
	return store.Network{}, status.Errorf(codes.NotFound, "network %q not found", id)
}

// CreateNetwork creates a server network anchored on an existing VELOCITY
// proxy server (ADR-0050). Ownership: the caller must OWN the proxy server
// (owner role, not just member) — a network gates which backends are
// reachable through it, so member-level access is not enough (mirrors
// DeleteServer's explicit owner-role gate on top of ownServer's member-level
// check). The account and region are both derived from the proxy — there is
// no separate account_id request field to keep in sync with it.
//
// The creating proxy also becomes the network's first per-node member,
// ATOMICALLY with the insert (store.CreateNetwork, 2026-08-15 spec
// correction): without this, an owner who creates a network in the panel
// would get one back with zero proxy members, and the very next call they'd
// make — AttachProxy or AttachServer on that same proxy's node — would refuse
// with "no proxy on this node yet", moments after they created the network on
// exactly that proxy. AttachProxy below is for every proxy after the first.
func (s *Service) CreateNetwork(ctx context.Context, r *pb.CreateNetworkRequest) (*pb.Network, error) {
	proxy, err := s.ownServer(ctx, r.ProxyServerId)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, proxy.AccountID, "owner"); err != nil {
		return nil, err
	}
	if proxy.Type != "VELOCITY" {
		return nil, status.Error(codes.InvalidArgument, "proxy_server_id must be a VELOCITY server")
	}
	// Flat plan only (task-6 review fix-round, Important I5 — spec §4.1a now
	// requires this on BOTH doors a proxy can join through, not just
	// AttachProxy): a metered proxy scales to zero when idle, and a sleeping
	// proxy takes its whole region down with it. Same wording as AttachProxy's
	// guard below, on purpose — one invariant, enforced identically wherever a
	// proxy can become a member.
	if proxy.Plan != "flat" {
		return nil, status.Error(codes.FailedPrecondition, "a network proxy must be on the flat plan: a sleeping proxy makes its region unreachable")
	}
	// One network per proxy (task-6 fix wave I2): a second network anchored
	// on the same proxy would be ambiguous for the 1b resolver (which network
	// does a join through this proxy belong to?). This is a check-then-act
	// fast path ONLY — it gives the common, non-racing case a friendly error
	// without a DB round-trip failure. It is NOT the enforcement boundary: two
	// concurrent CreateNetwork calls for the same proxy can both pass this
	// check before either insert lands. The
	// server_networks_proxy_server_id_idx unique index (migration 0053) is
	// the actual race-safe boundary; a losing insert maps
	// store.ErrProxyAlreadyAnchored to this same AlreadyExists below
	// (task-6 re-review, TOCTOU finding).
	exists, err := s.networks.NetworkExistsForProxy(ctx, proxy.ID)
	if err != nil {
		log.Printf("CreateNetwork: NetworkExistsForProxy %q: %v", proxy.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if exists {
		return nil, status.Error(codes.AlreadyExists, "proxy already anchors a network")
	}
	id := newNetworkID()
	region := s.regionForNode(proxy.NodeID)
	// Audit BEFORE the mutation (server_audit.server_id has an FK to servers;
	// the proxy row is guaranteed to still exist at this point — task-5 review
	// lesson).
	s.recordAudit(ctx, proxy.ID, "network.create", id)
	net, err := s.networks.CreateNetwork(ctx, id, proxy.AccountID, proxy.ID, region)
	if err != nil {
		if errors.Is(err, store.ErrProxyAlreadyAnchored) {
			// Lost the race the fast-path check above couldn't catch: another
			// concurrent CreateNetwork for the same proxy committed first.
			return nil, status.Error(codes.AlreadyExists, "proxy already anchors a network")
		}
		if errors.Is(err, store.ErrProxyInOtherNetwork) {
			// The "second door" onto the AttachProxy hole (task-6 review
			// fix-round, Critical): this proxy is already a real per-node
			// member of a DIFFERENT network (joined via a prior AttachProxy).
			// Before store.CreateNetwork's membership predicate closed this,
			// the legacy-anchor guard above (NetworkExistsForProxy) had no way
			// to catch it — it only ever looked at the anchor column, never at
			// per-node membership — so this NEW network would have silently
			// stolen the proxy out of the old one.
			return nil, status.Errorf(codes.FailedPrecondition, "server %q already belongs to a different network; detach it first", proxy.ID)
		}
		log.Printf("CreateNetwork: proxy %q: %v", proxy.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return s.networkToPB(ctx, net)
}

// DeleteNetwork deletes a network the caller owns. Every server still
// attached to it is detached in the same transaction (DeleteNetworkCascade) —
// task-5 review mandate: no server may be left with a network_id pointing at
// a row that no longer exists.
func (s *Service) DeleteNetwork(ctx context.Context, r *pb.DeleteNetworkRequest) (*pb.DeleteNetworkResponse, error) {
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, caller, "owner"); err != nil {
		return nil, err
	}
	net, err := s.ownNetwork(ctx, caller, r.Id)
	if err != nil {
		return nil, err
	}
	// Audit BEFORE the mutation, attributed to the proxy (the network id
	// itself is never a valid server_audit.server_id — server_audit has an FK
	// to servers, and a network row is not a server).
	s.recordAudit(ctx, net.ProxyServerID, "network.delete", net.ID)
	// Cache, not s.networks (task-6 fix wave I1): registry.Cache.DeleteNetworkCascade
	// repushes every detached server's spec so DB-less agents (eu-1, na-2)
	// learn about the detach without waiting for a reconnect.
	if _, err := s.cache.DeleteNetworkCascade(ctx, net.ID, caller); err != nil {
		log.Printf("DeleteNetwork: %q: %v", net.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.DeleteNetworkResponse{}, nil
}

// ListNetworks returns every network owned by the caller's account.
// Member-level: a read-only listing scoped to the caller's own account needs
// no more than membership.
func (s *Service) ListNetworks(ctx context.Context, _ *pb.ListNetworksRequest) (*pb.ListNetworksResponse, error) {
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, caller, "member"); err != nil {
		return nil, err
	}
	nets, err := s.networks.ListNetworksByAccount(ctx, caller)
	if err != nil {
		log.Printf("ListNetworks: %q: %v", caller, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListNetworksResponse{}
	for _, n := range nets {
		pn, err := s.networkToPB(ctx, n)
		if err != nil {
			return nil, err
		}
		out.Networks = append(out.Networks, pn)
	}
	return out, nil
}

// AttachServer binds an existing server to a network as a backend. private
// records intent for the server's own public hostname to stop resolving
// (spec §5) — the private flag lives on the SERVER row so detach is a single
// write, independent per backend. Enforced (1b): both resolvers answer
// not-found on the public hostname; the backend stays reachable only through
// its network port on its node's edge.
//
// Guards (design spec §2/§7, task-6 brief; node guard rewritten task-7):
//   - the caller must be at least a member of the server's account (ownServer)
//     AND the network must belong to that same account (ownNetwork) — a
//     member could otherwise attach their own server to a stranger's network;
//   - a VELOCITY server (a proxy) cannot be attached as a backend to ANY
//     network, not just its own (task-6 fix wave M2) — public_join_disabled
//     on a proxy is meaningless, and letting one proxy anchor as a backend on
//     another's network is nonsensical for the 1b resolver;
//   - a network's own proxy cannot be attached to itself, checked
//     independently of the VELOCITY guard above (task-7 review fix wave):
//     that guard alone relied on net.ProxyServerID always being a VELOCITY
//     server, which held at CreateNetwork time but is no longer guaranteed
//     to hold forever now that UpdateServerVersion's own network guard is
//     the only thing stopping a post-create type change out from under a
//     live network — this is the cheap belt-and-suspenders check in case
//     that guard is ever bypassed or a row predates it;
//   - the network must have a per-node proxy on the server's OWN node
//     (task-7, 2026-08-16 spec): this replaces two separate older checks —
//     a region-equality check against net.Region, and a same-node check
//     against the single legacy anchor proxy (net.ProxyServerID). Both are
//     now fully subsumed by NetworkProxyForNode(net.ID, srv.NodeID): region
//     is not an independent axis (Velocity's edge-port forwarding is
//     node-local — task-3 brief — and a node deterministically implies its
//     own region), and a network can now hold MORE THAN ONE per-node proxy
//     across DIFFERENT regions (task-6's AttachProxy), so net.Region (fixed
//     once, at CreateNetwork time, from whichever proxy anchored the
//     network) can no longer stand in for "is this backend's node actually
//     routable" — it would wrongly refuse a backend on a node that a LATER,
//     different-region proxy legitimately joined. When no proxy exists on
//     the server's node, the refusal names every node where this network's
//     proxies DO live (describeProxyNodes) — a bare FailedPrecondition sends
//     the owner to support instead of to the fix.
//
// The allocated node-local Velocity edge port (network_port) is assigned
// atomically with the attach via Cache.AttachServerToNetwork, not the plain
// SetServerNetwork DetachServer still uses — see store.AttachServerToNetwork
// for the allocation contract.
func (s *Service) AttachServer(ctx context.Context, r *pb.AttachServerRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.ServerId)
	if err != nil {
		return nil, err
	}
	// Network membership is an ACCOUNT-wide effect reached through a
	// per-server door, so ownServer alone is not enough (ADR-0077 final
	// review, I5). Refuses "limited" and nobody else — owner and member keep
	// today's behaviour, same idiom as CreateNetwork above. A caller who
	// cannot even see this network — ListNetworks is "member"-gated, so a
	// limited member never gets it in a listing — must not be able to write
	// into it blind.
	if err := s.requireMemberOf(ctx, srv.AccountID, "member"); err != nil {
		return nil, err
	}
	net, err := s.ownNetwork(ctx, srv.AccountID, r.NetworkId)
	if err != nil {
		return nil, err
	}
	if srv.Type == "VELOCITY" {
		return nil, status.Error(codes.FailedPrecondition, "a proxy cannot be attached as a backend")
	}
	// N3 (spec §3.3a, "Поправка спеки 2026-08-17"): reject a type the backend
	// render cannot wire for modern forwarding HERE, at attach time, not just
	// at the render (provision/networkconfig.go). Before this gate the RPC
	// answered success for any non-VELOCITY type, the config-changed marker
	// moved, and the panel drew the server as a member — while the actual
	// refusal only ever fired at the server's NEXT wake (PreStart), which
	// under scale-to-zero can be hours or days later, discovered by a player
	// who can't join rather than by the owner who made the choice. Same
	// predicate the render uses (provision.NetworkBackendEligible), so the two
	// layers can never classify a type differently.
	if !provision.NetworkBackendEligible(srv.Type) {
		return nil, status.Errorf(codes.FailedPrecondition,
			"server type %q does not support modern forwarding for a network backend; only PAPER and PURPUR can be attached", srv.Type)
	}
	if srv.ID == net.ProxyServerID {
		return nil, status.Error(codes.FailedPrecondition, "a network's proxy cannot be its own backend")
	}
	proxyID, err := s.networks.NetworkProxyForNode(ctx, net.ID, srv.NodeID)
	if err != nil {
		log.Printf("AttachServer: NetworkProxyForNode %q/%q: %v", net.ID, srv.NodeID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if proxyID == "" {
		// Name the nodes that DO have a proxy: "FailedPrecondition" alone
		// sends the owner to support instead of to the fix.
		where, err := s.networks.ListNetworkProxies(ctx, net.ID)
		if err != nil {
			log.Printf("AttachServer: ListNetworkProxies %q: %v", net.ID, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		return nil, status.Errorf(codes.FailedPrecondition,
			"this network has no proxy on this server's node; add a proxy there first (current proxies: %s)",
			s.describeProxyNodes(ctx, where))
	}
	s.recordAudit(ctx, srv.ID, "network.attach", net.ID)
	// Cache, not s.networks (task-6 fix wave I1): registry.Cache.AttachServerToNetwork
	// repushes the server's spec so a DB-less agent (eu-1, na-2) learns about
	// the attach (incl. its allocated port) without waiting for a reconnect.
	if _, err := s.cache.AttachServerToNetwork(ctx, srv.ID, net.ID, r.Private, s.networkPortFrom, s.networkPortTo); err != nil {
		if errors.Is(err, store.ErrNetworkPortsExhausted) {
			return nil, status.Error(codes.ResourceExhausted, "no free network port available on this node; detach an existing network member or contact support")
		}
		log.Printf("AttachServer: %q -> %q: %v", srv.ID, net.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// AttachServerToNetwork (unlike SetServerNetwork) returns only the
	// allocated port, not the full row — re-read it for the response
	// (mirrors AddServerPort's callers, extraports.go).
	updated, ok := s.cache.GetServer(ctx, srv.ID)
	if !ok {
		log.Printf("AttachServer: %q vanished immediately after a successful attach", srv.ID)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// Nothing is written to the row's own online-mode here, deliberately: the
	// network owns the SETTING while the server is a member, not the owner's
	// record of what they chose. toPB reports the effective value (false) to
	// every caller, so nothing claims something the server does not do, and
	// DetachServer's render can hand the owner back exactly the value they had
	// before they joined. See networkProjectsOnlineMode below.
	return s.toPB(ctx, updated), nil
}

// networkProjectsOnlineMode reports whether srv's online-mode is currently the
// NETWORK's setting rather than the owner's own (design §5): while the server is
// a member of a type the backend render really writes a forwarding block for,
// server.properties online-mode is false in BOTH auth modes, because that is the
// condition for the proxy to do the authenticating.
//
// Scoped by provision.NetworkBackendEligible, NOT by membership alone — the very
// same predicate the renderer and BuildEnv use, so this layer cannot classify a
// type differently from the layer that writes the file. For a type the render
// REFUSES (VANILLA, FABRIC, …) the owner's own value is what the container gets,
// and claiming false for it would describe a backend that trusts whoever shows
// up with no forwarding section to stop them (design §3.3a).
//
// Named apart from provision.networkOwnsOnlineMode on purpose (fix wave 2, M9).
// The two predicates carried the SAME name and are deliberately different, which
// is the worst of both: identical names read as "one rule, two copies" and hide
// the one condition that separates them.
//
//   - this one gates a PROJECTION ON READ. It must hold for a member whose
//     network auth mode has not been sourced yet, because the row's own
//     online-mode is not what that server runs with either way, and an answer
//     that flickered back to the owner's stored value while the mode was
//     unresolved would be a lie for the duration.
//   - provision's also requires NetworkAuthMode != "", because it gates a
//     WRITE: with no mode the render leaves the managed block exactly as it is,
//     so forcing online-mode alongside it would desync the two halves.
//
// The shared half — membership plus provision.NetworkBackendEligible — is
// imported from provision precisely so THAT part cannot drift.
func networkProjectsOnlineMode(srv store.Server) bool {
	return srv.NetworkID != "" && provision.NetworkBackendEligible(srv.Type)
}

// effectiveProperties is what every API response reports for srv: the stored
// map, with online-mode replaced by the value the server actually runs with
// while the network owns that setting.
//
// This is a projection, never a write (go-fix, live QA finding 3). The first
// shipped version did the opposite — AttachServer WROTE false into the stored
// map so that the row could not lie — and the price was the owner's own choice,
// destroyed at attach time and therefore unrestorable at detach time: a server
// that joined a network with online-mode=true came back out of it
// authenticating nobody, because "restore the owner's value" restored the value
// we had put there ourselves.
//
// Both requirements hold at once this way. Nothing displayed diverges from what
// runs (the panel, the public API, the CLI and the MCP server all read this
// projection), and the stored row keeps the pre-attach choice that
// provision.ownerOnlineMode writes back into server.properties on detach.
//
// Returns the stored map itself when there is nothing to project — callers must
// treat the result as read-only either way.
func effectiveProperties(srv store.Server) map[string]string {
	if !networkProjectsOnlineMode(srv) {
		return srv.Properties
	}
	if srv.Properties["online-mode"] == "false" && len(srv.Properties) > 0 {
		return srv.Properties
	}
	out := make(map[string]string, len(srv.Properties)+1)
	for k, v := range srv.Properties {
		out[k] = v
	}
	out["online-mode"] = "false"
	return out
}

// keepStoredOnlineMode is the write half of the same rule: a property the
// network owns is not the caller's to set, so whatever they sent for it (a
// value or a "" clear) is dropped from the patch, and the stored value stays —
// a patch leaves every key it does not name as the row holds it.
//
// Ignoring the one key rather than refusing the call: a refusal would break
// every unrelated edit from a read-modify-write caller (GET the server, change
// one key, POST the whole map back — which is what the panel's settings form
// did until 2026-09), and simply accepting the value would persist the
// projected false as if the owner had chosen it, quietly destroying the value
// the detach has to give back. An owner who never stored an online-mode keeps
// storing none.
//
// Dropped rather than overwritten with the stored value (2026-09-23 review of
// B08, I1): the write is key-level and takes no lock, so writing back the
// value srv was read with would put a stale copy over whatever the row holds
// by then.
func keepStoredOnlineMode(srv store.Server, props map[string]string) map[string]string {
	if !networkProjectsOnlineMode(srv) {
		return props
	}
	if _, sent := props["online-mode"]; !sent {
		return props
	}
	out := make(map[string]string, len(props))
	for k, v := range props {
		if k != "online-mode" {
			out[k] = v
		}
	}
	return out
}

// proxyEligibleForNetwork reports (as a ready-to-return gRPC error, nil =
// eligible) whether srv may become net's proxy on its own node (spec §4.2).
// The exact same rule backs BOTH doors a proxy can join through (final
// review #1, 2026-08-16): AttachProxy itself below, and ListAttachableProxies,
// which now computes the panel's "Add region" candidate list server-side
// instead of the client-side node_label grouping the review found unsafe —
// node_label is a human-readable display string with NO uniqueness
// guarantee (the API backfills a regional default when a node's own label
// is empty, so two nodes CAN legitimately share one), unlike node_id. A
// candidate this function accepts is, by construction, a candidate
// AttachProxy will accept — the list and the guard cannot drift apart.
//
// Checks, in order:
//   - VELOCITY only (only a proxy speaks Velocity's modern
//     player-info-forwarding handshake);
//   - flat plan only — a metered proxy scales to zero when idle, and a
//     sleeping proxy takes its whole region down with it, unlike a metered
//     BACKEND (AttachServer has no such guard);
//   - not already a member of a DIFFERENT network (review fix-round,
//     Critical: before this guard, AttachProxy would silently steal a proxy
//     already serving another network — the store's AddProxyToNetwork
//     UPDATE had no membership predicate at all, so the TARGET network's own
//     per-node index never noticed the SOURCE network losing its proxy; the
//     source network's affected node would then report
//     NetworkProxyForNode == "" with no error and no audit trail on that
//     side). Already a member of exactly THIS network is fine — nothing
//     left to check, AddProxyToNetwork's own write is a harmless no-op;
//   - otherwise, net must not already have a proxy on srv's own node
//     (server_networks_proxy_per_node_idx, migration 0066). AttachProxy used
//     to rely on that unique index alone for this one, with no fast-path
//     pre-check (a losing racer got store.ErrProxyAlreadyOnNode mapped to
//     the exact same message this returns); reading it here too gives
//     AttachProxy a friendlier pre-check for free and lets
//     ListAttachableProxies filter candidates without writing anything.
//
// This is a fast path ONLY for AttachProxy — same relationship
// CreateNetwork's NetworkExistsForProxy has to its own insert. The actual
// race-safe boundary stays the query.sql predicate + unique index
// AddProxyToNetwork's UPDATE carries, surfaced as store.ErrProxyAlreadyOnNode /
// store.ErrProxyInOtherNetwork for a racing caller this check missed —
// AttachProxy still maps both, unchanged, below.
func (s *Service) proxyEligibleForNetwork(ctx context.Context, srv store.Server, net store.Network) error {
	if srv.Type != "VELOCITY" {
		return status.Error(codes.InvalidArgument, "server_id must be a VELOCITY server")
	}
	if srv.Plan != "flat" {
		return status.Error(codes.FailedPrecondition, "a network proxy must be on the flat plan: a sleeping proxy makes its region unreachable")
	}
	if srv.NetworkID != "" && srv.NetworkID != net.ID {
		return status.Errorf(codes.FailedPrecondition, "server %q already belongs to a different network; detach it first", srv.ID)
	}
	if srv.NetworkID == net.ID {
		return nil // already a per-node member of exactly this network — idempotent
	}
	existing, err := s.networks.NetworkProxyForNode(ctx, net.ID, srv.NodeID)
	if err != nil {
		log.Printf("proxyEligibleForNetwork: NetworkProxyForNode %q/%q: %v", net.ID, srv.NodeID, err)
		return status.Error(codes.Internal, "internal error")
	}
	if existing != "" {
		return status.Error(codes.FailedPrecondition, "this network already has a proxy on this node")
	}
	return nil
}

// AttachProxy adds an owned VELOCITY server to a network as the proxy of its
// node (spec §4.2, multi-region networks task-6). Ownership (ownServer/
// ownNetwork — same pair AttachServer above uses; a network_id from the
// request is never trusted without checking it against the caller's own
// account) is checked first, then eligibility — see proxyEligibleForNetwork's
// doc for the full guard rule both this RPC and ListAttachableProxies share.
//
// After a successful write, the audit event is recorded FIRST — it is about
// the attach itself, which already committed, not about what happens next —
// and only THEN does every existing backend on this same (net.ID,
// srv.NodeID) — BackendsOnNode — get its spec repushed via
// s.cache.RepushServerSpecs (task 8, closing the gap this file's
// NetworksStore doc names; ordering fixed in review round 1, Important I-2:
// a BackendsOnNode read failure after a successful attach used to return
// Internal to the caller with NO audit record at all, even though the proxy
// really is attached now) — plus srv ITSELF. AddProxyToNetwork mutates a
// server row (srv's own network_id) but is not routed through Cache the way
// AttachServer/DetachServer are, so nothing else repushes it.
//
// This paragraph used to argue the opposite — "there is nothing stale to
// correct for srv itself, only for the backends" — and the code on the line
// below now repushes srv precisely because that was wrong (whole-branch review
// C4, doc corrected in go-fix round 2 per rule 11: execution falsified the
// doc, so the doc gets fixed, not just the comment at the call site). The
// claim held for the question it was written about, the forwarding.secret
// nothing pointed at yet. It stopped holding once a spec started carrying the
// network's auth mode and, for a proxy, its whole member composition: before
// this call srv's spec has neither, config_changed_at has already moved, and
// the panel would start telling the owner to restart a proxy whose spec still
// says it belongs to no network.
//
// In the common case (first proxy ever on this node) BackendsOnNode is empty
// and srv is the only id in the repush.
//
// The repush deliberately does NOT go through Cache.repushNetworkProxies,
// which that function's own doc declares required of every mutation moving
// server_networks.config_changed_at (AddProxyToNetwork does, via
// TouchNetworkConfigChanged). See the exception recorded in that doc for why
// this one is exempt and what it would cost to fold it in.
func (s *Service) AttachProxy(ctx context.Context, r *pb.AttachProxyRequest) (*pb.Network, error) {
	srv, err := s.ownServer(ctx, r.ServerId)
	if err != nil {
		return nil, err
	}
	// See AttachServer: account-wide effect, per-server door. Joining a proxy
	// rewrites the forwarding spec of every backend on its node, which is the
	// furthest thing there is from "manages their own server".
	if err := s.requireMemberOf(ctx, srv.AccountID, "member"); err != nil {
		return nil, err
	}
	net, err := s.ownNetwork(ctx, srv.AccountID, r.NetworkId)
	if err != nil {
		return nil, err
	}
	if err := s.proxyEligibleForNetwork(ctx, srv, net); err != nil {
		return nil, err
	}
	if err := s.networks.AddProxyToNetwork(ctx, srv.ID, net.ID); err != nil {
		if errors.Is(err, store.ErrProxyAlreadyOnNode) {
			return nil, status.Error(codes.FailedPrecondition, "this network already has a proxy on this node")
		}
		if errors.Is(err, store.ErrProxyInOtherNetwork) {
			// Lost the race the fast-path check above couldn't catch: the
			// proxy joined a different network between ownServer's read and
			// this write.
			return nil, status.Errorf(codes.FailedPrecondition, "server %q already belongs to a different network; detach it first", srv.ID)
		}
		log.Printf("AttachProxy: %q -> %q: %v", srv.ID, net.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// Audit the attach itself BEFORE the best-effort repush lookup below
	// (review round 1, Important I-2): the attach already committed at this
	// point, so a failure in the repush step must not cost the audit trail.
	s.recordAudit(ctx, srv.ID, "network.attach_proxy", net.ID)
	// Repush every existing backend on this node (task 8): their spec may
	// still carry a stale proxy id/forwarding.secret from before srv joined —
	// see the doc comment above. Empty in the common case (first proxy on
	// this node — AttachServer refuses backends until a proxy exists here).
	backendIDs, err := s.networks.BackendsOnNode(ctx, net.ID, srv.NodeID)
	if err != nil {
		log.Printf("AttachProxy: BackendsOnNode %q/%q: %v", net.ID, srv.NodeID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// srv itself, not just the backends (whole-branch review C4): the doc
	// above used to argue there was "nothing stale to correct for srv" — true
	// of the forwarding.secret question it was written about, false now that a
	// spec carries the network's auth mode and, for a proxy, its whole member
	// composition. Before this call srv had no network_id at all, so its spec
	// carries neither; AddProxyToNetwork writes the column but nothing repushes
	// the row, and config_changed_at has already moved, so the panel starts
	// telling the owner to restart a proxy whose spec still says it is in no
	// network. In the common case (first proxy on this node) backendIDs is
	// empty and srv is the only id here.
	s.cache.RepushServerSpecs(ctx, append(backendIDs, srv.ID))
	return s.networkToPB(ctx, net)
}

// validNetworkAuthModes are the only values a network's Velocity
// forwarding-auth mode may hold (design spec §3.1). Both renderers (tasks 4
// and 5) treat any OTHER non-empty value as a data error and refuse to
// start a server, so this RPC — the column's only writer — must never let a
// third value through; "" is the legitimate "not sourced yet" state, not a
// mode a caller may request directly.
var validNetworkAuthModes = map[string]bool{"premium": true, "offline": true}

// SetNetworkAuthMode sets a network's Velocity forwarding-auth mode — a
// property of the NETWORK, not of any one server (design spec §3.1): a
// half-premium network is exactly the state PaperMC's must-match
// online-mode rule forbids (a proxy and its backend disagreeing kills the
// login with a clean backend log on the backend's side), so one call must
// move every member together — every proxy AND every backend, across every
// node, not just one region's. Owner-role gated, same as CreateNetwork/
// DeleteNetwork: this changes the network's security posture (offline mode
// trusts any claimed username), not a mere read.
//
// The repush (Cache.RepushServerSpecs) only re-emits a "put" event from
// whatever is currently in the cache/store — it is NOT the only way a
// member's spec ever learns the mode. specForWatch (internal/clustersvc)
// re-reads server_networks.auth_mode straight from the DB on every push,
// including after a control-plane restart with no repush involved at all
// (addendum §3.1) — the repush here exists purely to avoid waiting for the
// next unrelated spec change or agent reconnect.
func (s *Service) SetNetworkAuthMode(ctx context.Context, r *pb.SetNetworkAuthModeRequest) (*pb.Network, error) {
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, caller, "owner"); err != nil {
		return nil, err
	}
	net, err := s.ownNetwork(ctx, caller, r.NetworkId)
	if err != nil {
		return nil, err
	}
	if !validNetworkAuthModes[r.Mode] {
		return nil, status.Errorf(codes.InvalidArgument, "mode must be %q or %q", "premium", "offline")
	}
	if err := s.networks.SetNetworkAuthMode(ctx, net.ID, r.Mode); err != nil {
		log.Printf("SetNetworkAuthMode: %q: %v", net.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// Audit AFTER the write commits, BEFORE the best-effort repush-listing
	// below (mirrors AttachProxy's ordering): the mode change already
	// happened at this point, so a ListNetworkServers failure must not cost
	// the audit trail.
	s.recordAudit(ctx, net.ProxyServerID, "network.set_auth_mode", r.Mode)
	ids, err := s.networks.ListNetworkServers(ctx, net.ID)
	if err != nil {
		log.Printf("SetNetworkAuthMode: ListNetworkServers %q: %v", net.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.cache.RepushServerSpecs(ctx, ids)
	// Re-read AFTER the write (task 7, review fix): net above is the row from
	// BEFORE s.networks.SetNetworkAuthMode ran — networkToPB(ctx, net) would
	// have echoed back the OLD auth_mode/config_changed_at on the very call
	// that just changed them, caught by
	// TestNetworkResponseCarriesAuthModeAndConfigChangedAt (both fields are
	// new to the wire this task; nothing exercised this response's AuthMode
	// before, since it didn't exist).
	updated, err := s.ownNetwork(ctx, caller, net.ID)
	if err != nil {
		log.Printf("SetNetworkAuthMode: re-read %q: %v", net.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return s.networkToPB(ctx, updated)
}

// DetachServer unbinds a server from a network, clearing both network_id and
// public_join_disabled (restoring its public hostname). No lookup against the
// networks store is needed beyond the server's own row: srv.NetworkID is
// already scoped to the caller's account via ownServer.
//
// VELOCITY servers are rejected (review fix-round, Important I4): a
// network's proxy is now a real per-node member (task-6 hole-fix —
// CreateNetwork/AttachProxy both set servers.network_id on it, the same
// column a backend's attach uses), so before this guard a proxy could be
// torn out through this BACKEND-facing door: ListNetworkProxies would go
// empty for that node while the legacy proxy_server_id anchor kept pointing
// at a proxy that's no longer actually a member. Symmetric to AttachServer's
// own "a proxy cannot be attached as a backend" guard above. A dedicated
// DetachProxy RPC is a separate, later task — not added here.
func (s *Service) DetachServer(ctx context.Context, r *pb.DetachServerRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.ServerId)
	if err != nil {
		return nil, err
	}
	// See AttachServer: account-wide effect, per-server door. Pulling a
	// backend out of a network breaks player routing for everyone else on it.
	if err := s.requireMemberOf(ctx, srv.AccountID, "member"); err != nil {
		return nil, err
	}
	if srv.Type == "VELOCITY" {
		return nil, status.Error(codes.FailedPrecondition, "a network proxy cannot be detached through DetachServer")
	}
	if srv.NetworkID == "" || srv.NetworkID != r.NetworkId {
		return nil, status.Errorf(codes.NotFound, "server %q is not attached to network %q", r.ServerId, r.NetworkId)
	}
	s.recordAudit(ctx, srv.ID, "network.detach", r.NetworkId)
	// Cache, not s.networks (task-6 fix wave I1) — see AttachServer's comment.
	updated, err := s.cache.SetServerNetwork(ctx, srv.ID, "", false)
	if err != nil {
		log.Printf("DetachServer: %q: %v", srv.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return s.toPB(ctx, updated), nil
}

// ListAttachableProxies returns the caller's own VELOCITY servers eligible
// to become a NEW per-node member of net (final review #1, 2026-08-16): the
// exact rule proxyEligibleForNetwork enforces, so a server this RPC lists is
// a server AttachProxy will accept. Replaces the panel's own client-side
// candidate computation, which grouped by node_label — a display string, not
// a key (see proxyEligibleForNetwork's doc) — and could offer a candidate on
// a node the network already has a proxy on, or hide a legitimately free
// one. Member-level (like ListNetworks): a read-only listing scoped to the
// caller's own account needs no more than membership. Ineligible servers are
// silently omitted, not individually explained — the panel derives its own
// honest empty-list reasons (no flat proxy at all / all in networks / every
// node already covered) from the account's own server list, which needs no
// topology; a genuine store failure (codes.Internal) still fails the whole
// call rather than being swallowed as "no candidates".
func (s *Service) ListAttachableProxies(ctx context.Context, r *pb.ListAttachableProxiesRequest) (*pb.ListAttachableProxiesResponse, error) {
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, caller, "member"); err != nil {
		return nil, err
	}
	net, err := s.ownNetwork(ctx, caller, r.NetworkId)
	if err != nil {
		return nil, err
	}
	rows, err := s.cache.ListServersByAccount(ctx, caller)
	if err != nil {
		log.Printf("ListAttachableProxies: account %q: %v", caller, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListAttachableProxiesResponse{}
	for _, srv := range rows {
		// srv.NetworkID != "" excludes membership of ANY network, including
		// net ITSELF — stricter than proxyEligibleForNetwork's own rule,
		// which deliberately treats "already a per-node member of net" as
		// eligible (idempotent re-attach, AttachProxy's use case). A server
		// already attached is not a NEW candidate; listing it here would
		// offer the owner "add" on a region that already exists.
		if srv.Type != "VELOCITY" || srv.NetworkID != "" {
			continue
		}
		if err := s.proxyEligibleForNetwork(ctx, srv, net); err != nil {
			if status.Code(err) == codes.Internal {
				return nil, err
			}
			continue
		}
		out.Proxies = append(out.Proxies, &pb.AttachableProxy{
			Id:        srv.ID,
			Hostname:  srv.Hostname,
			NodeLabel: s.nodeLabelFor(srv.NodeID),
		})
	}
	return out, nil
}
