package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// ErrProxyAlreadyAnchored is returned by CreateNetwork when the insert would
// violate the server_networks_proxy_server_id_idx unique index (migration
// 0053) — a second network anchored on the same proxy_server_id. The API
// layer's NetworkExistsForProxy check-then-act is only a fast path for a
// friendly error in the common (non-racing) case; this index is the actual
// race-safe boundary for two concurrent CreateNetwork calls on the same
// proxy (task-6 re-review, TOCTOU finding — mirrors ErrFreeTierLimitExceeded
// / servers_one_free_per_account, migration 0038, same pattern).
//
// Migration 0066 (multi-region networks, spec §4.1) made proxy_server_id
// nullable but deliberately KEEPS this index (review fix-round-1, Critical:
// dropping it would open exactly the CreateNetwork race described above,
// live in internal/api/networks.go today — clustersvc/controlserver.go would
// then stamp two networks' backends with one proxy's forwarding.secret).
// Postgres unique indexes never compare NULLs against each other, so
// networks with no anchor (proxy_server_id IS NULL) coexist freely while "a
// real proxy anchors at most one network" stays enforced. The index is
// retired only in the later contract migration, alongside the column itself.
var ErrProxyAlreadyAnchored = errors.New("proxy already anchors a network")

// ErrProxyAlreadyOnNode is returned by AddProxyToNetwork when the network
// already has a proxy on that node (migration 0066's
// server_networks_proxy_per_node_idx). Same role ErrProxyAlreadyAnchored
// played for the single-proxy model: the index is the race-safe boundary,
// the app-layer check above it is only a fast path for a friendly error.
var ErrProxyAlreadyOnNode = errors.New("network already has a proxy on this node")

// ErrProxyNotUpdated is returned by AddProxyToNetwork when its UPDATE
// affected zero rows — proxyServerID doesn't exist, or exists but isn't a
// VELOCITY server (review fix-round-1, Important: a plain :exec here would
// report success on either case, the same silent-lie shape this repo has
// hit before — disk usage measured on the wrong node, a bulk update
// returning (0, nil) — see memory data-dir-root-ownership /
// cluster-aware-disk-usage-fix). Distinct from ErrProxyAlreadyOnNode, which
// means the update WOULD have applied but collided with the per-node index.
var ErrProxyNotUpdated = errors.New("proxy update affected no rows: id not found or not a VELOCITY server")

// ErrProxyInOtherNetwork is returned by AddProxyToNetwork (and CreateNetwork,
// which enrolls its proxy through the same query) when proxyServerID is a
// real VELOCITY server but already belongs to a DIFFERENT network (task-6
// review fix-round, Critical). Before this sentinel existed, the underlying
// UPDATE had no membership predicate at all: attaching a proxy already
// serving network A onto network B silently tore it out of A — no error, no
// audit trail on A's side, and A's node would report NetworkProxyForNode ==
// "" (an orphaned region) from that moment on. The query.sql predicate that
// only matches a blank network_id or one already equal to @network_id is the
// actual race-safe enforcement; this sentinel is a diagnostic classification
// on top of it —
// see classifyProxyNotUpdated. Distinct from ErrProxyNotUpdated, which means
// the id doesn't exist or isn't a VELOCITY server at all.
var ErrProxyInOtherNetwork = errors.New("proxy already belongs to a different network")

// ErrNetworkPortsExhausted is returned by AttachServerToNetwork when every
// port in [portFrom,portTo] is already allocated to some server on the same
// node (migration 0064's servers_network_port_per_node_idx is a per-node
// partial unique index — one port space per node, not per network; before
// migration 0064 this was a global index, migration 0054's
// servers_network_port_idx).
var ErrNetworkPortsExhausted = errors.New("no free network port in range")

// maxAttachPortRetries bounds AttachServerToNetwork's retry loop on a
// unique-violation race for the same port (same class as CreateNetwork's
// ErrProxyAlreadyAnchored handling, migration 0053): a losing racer's
// transaction rolls back cleanly and re-scans for a free port rather than
// surfacing the raw constraint error to the caller. A package var (not a
// const) so a test can lower it — TestAttachServerToNetworkRetriesExhaustedIsSentinel
// makes the "the retry budget itself runs out while every attempt hit a real
// unique-violation" branch deterministically reachable that way, without
// needing 3+ real concurrent racers to line up a matching violation streak.
// Production always runs with the default of 3.
var maxAttachPortRetries = 3

// Network is the domain model for a server_networks row (ADR-0050): a link
// between one always-on VELOCITY proxy and its (sleeping) backend servers.
// Single-region by design — proxy and backends share the network's region.
type Network struct {
	ID            string
	AccountID     string
	ProxyServerID string
	Region        string
	CreatedAt     time.Time
	// AuthMode is the network's Velocity forwarding-auth mode
	// ("premium"|"offline", migration 0067's DEFAULT — network-config-ownership
	// Task 6). Both renderers (tasks 4/5) treat any other non-empty value as a
	// data error and refuse to start, so the only writer of this column is
	// SetNetworkAuthMode, which is fed a value the API layer already validated.
	AuthMode string
	// ConfigChangedAt is when this network's desired Velocity config (auth
	// mode, per-node member composition, a member's port/name) last changed
	// (migration 0068, task 7). Design spec §4.2a derives "unapplied changes"
	// from this: ConfigChangedAt > a given proxy's own servers.last_active_at
	// means that proxy hasn't restarted since the desired config moved. Every
	// mutation that changes what a render would produce touches this — see
	// TouchNetworkConfigChanged's callers (SetServerNetwork, the
	// AttachServerToNetwork/AddProxyToNetwork transactions,
	// UpdateServerHostname, DeleteServer) plus SetNetworkAuthMode's own
	// in-place bump.
	ConfigChangedAt time.Time
}

// toNetwork converts a sqlc.ServerNetwork row to the domain Network model.
// ProxyServerID reads as pgtype.Text (migration 0066 dropped its NOT NULL
// constraint, expand phase) — .String is "" for a NULL row, same zero value
// the domain model already used for "no anchor", so no caller-visible change.
func toNetwork(r sqlc.ServerNetwork) Network {
	return Network{
		ID:              r.ID,
		AccountID:       r.AccountID,
		ProxyServerID:   r.ProxyServerID.String,
		Region:          r.Region,
		CreatedAt:       r.CreatedAt.Time,
		AuthMode:        r.AuthMode,
		ConfigChangedAt: r.ConfigChangedAt.Time,
	}
}

// CreateNetwork inserts a new server_networks row AND enrolls proxyServerID
// as the network's first per-node member (AddProxyToNetwork's UPDATE),
// atomically in one transaction (2026-08-15 spec correction: task 6 shipped
// AttachProxy as a standalone RPC but left CreateNetwork writing only the
// legacy anchor column — an owner who created a network in the panel got one
// back with ZERO proxy members, and the very next call on that same proxy's
// node, AttachServer, would refuse with "no proxy on this node yet" moments
// after they created the network on exactly that proxy). Doing this as two
// separate store calls from the API layer would let a crash between them
// leave that same half-built state; the transaction here is what rules that
// out.
//
// The isUniqueViolationOn branch on the insert is still live (migration 0066
// keeps server_networks_proxy_server_id_idx — see ErrProxyAlreadyAnchored's
// comment); proxyServerID is wrapped as pgtype.Text only because the column
// itself is nullable now, not because that guard is going away. The second
// isUniqueViolationOn branch, on the membership UPDATE, mirrors
// AddProxyToNetwork's own handling (server_networks_proxy_per_node_idx) —
// unreachable in practice for a BRAND NEW network (nothing else could already
// hold this node's slot), kept only so this method never surfaces a raw
// *pgconn.PgError to a caller instead of the typed sentinel every other
// membership path already returns.
func (s *Store) CreateNetwork(ctx context.Context, id, accountID, proxyServerID, region string) (Network, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Network{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	r, err := q.CreateNetwork(ctx, sqlc.CreateNetworkParams{
		ID:            id,
		AccountID:     accountID,
		ProxyServerID: pgtype.Text{String: proxyServerID, Valid: proxyServerID != ""},
		Region:        region,
	})
	if err != nil {
		if isUniqueViolationOn(err, "server_networks_proxy_server_id_idx") {
			return Network{}, ErrProxyAlreadyAnchored
		}
		return Network{}, err
	}

	n, err := q.AddProxyToNetwork(ctx, sqlc.AddProxyToNetworkParams{ID: proxyServerID, NetworkID: id})
	if err != nil {
		if isUniqueViolationOn(err, "server_networks_proxy_per_node_idx") {
			return Network{}, ErrProxyAlreadyOnNode
		}
		return Network{}, err
	}
	if n == 0 {
		// The "second door" onto the same hole AddProxyToNetwork itself closed
		// (task-6 review fix-round, Critical): a proxy already serving another
		// network, passed as proxyServerID to a BRAND NEW CreateNetwork call,
		// used to get silently torn out of its real network here too — this
		// insert would go on to commit a network with a proxy stolen from
		// somewhere else. classifyProxyNotUpdated (tx-scoped q, so it sees this
		// same uncommitted transaction's view) distinguishes that case
		// (ErrProxyInOtherNetwork) from "id unknown / not VELOCITY"
		// (ErrProxyNotUpdated). Either way the deferred tx.Rollback undoes the
		// insert above — no half-built network with a stolen proxy survives.
		return Network{}, classifyProxyNotUpdated(ctx, q, proxyServerID, id)
	}

	if err := tx.Commit(ctx); err != nil {
		return Network{}, err
	}
	return toNetwork(r), nil
}

// DeleteNetwork deletes the network identified by (id, accountID) — the
// account_id predicate is the ownership check, baked into the query so a
// cross-account delete affects 0 rows instead of another account's network.
// Returns the number of rows deleted.
func (s *Store) DeleteNetwork(ctx context.Context, id, accountID string) (int64, error) {
	return s.q.DeleteNetwork(ctx, sqlc.DeleteNetworkParams{ID: id, AccountID: accountID})
}

// ListNetworksByAccount returns every network owned by the given account,
// oldest first.
func (s *Store) ListNetworksByAccount(ctx context.Context, accountID string) ([]Network, error) {
	rows, err := s.q.ListNetworksByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]Network, len(rows))
	for i, r := range rows {
		out[i] = toNetwork(r)
	}
	return out, nil
}

// SetServerNetwork attaches (networkID != "") or detaches (networkID == "")
// a server to/from a network, and sets whether the backend refuses direct
// public joins on its own hostname (public_join_disabled — spec §5). Kept on
// the server row, not the network, so detach is a single write.
//
// Runs inside a transaction (task 7, migration 0068) so it can also bump
// config_changed_at on every server_networks row whose rendered composition
// this call actually changes: the server's OLD network (read before the
// write — a detach, the production shape via api.DetachServer AND the
// fleet-drain/admin-migrate node-move paths, which both funnel through this
// same method via detachNetworkMember, cmd/controlplane/networkdetach.go)
// loses a member, and/or the NEW network (networkID itself, non-empty — the
// direct-attach shape this method also supports, exercised by store tests
// even though production attach goes through AttachServerToNetwork below)
// gains one. Touching both, not just one, keeps this method correct
// independent of which direction a future caller uses it for.
//
// An unknown serverID is a no-op (nil), not an error — mirrors DeleteServer's
// contract (store.go) and the pre-task-7 bare :exec UPDATE this method used
// to be, which matched zero rows and reported success. Task-7 fix-round-1
// review: the GetServer preread added here to learn the server's OLD network
// silently swapped that to pgx.ErrNoRows, and detachNetworkMember
// (cmd/controlplane/networkdetach.go, shared by fleet.Manager.Drain and
// servermove.Mover.Move) reads its server list well before calling this —
// an owner deleting their own server in that window turned a harmless race
// into a hard error that cordons the draining node via stallDrain.
func (s *Store) SetServerNetwork(ctx context.Context, serverID, networkID string, publicJoinDisabled bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	before, err := q.GetServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // unknown id — nothing to move, nothing to touch; mirrors DeleteServer's old :execrows "0 rows" contract
		}
		return err
	}

	if err := q.SetServerNetwork(ctx, sqlc.SetServerNetworkParams{
		ID:                 serverID,
		NetworkID:          networkID,
		PublicJoinDisabled: publicJoinDisabled,
	}); err != nil {
		return err
	}

	if before.NetworkID != "" {
		if err := q.TouchNetworkConfigChanged(ctx, before.NetworkID); err != nil {
			return err
		}
	}
	if networkID != "" && networkID != before.NetworkID {
		if err := q.TouchNetworkConfigChanged(ctx, networkID); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// DetachAllFromNetwork clears network_id/public_join_disabled on every server
// currently attached to networkID (task-5 review mandate a: a network delete
// must never leave a server pointing at a server_networks row that no longer
// exists — there is no DB-level FK/cascade from servers.network_id to
// server_networks.id, so this cleanup has to happen at the application layer).
// Exposed standalone, not only as a step inside DeleteNetworkCascade, so a
// future admin/ops tool can also run it directly. Returns the ids of every
// server detached (task-6 fix wave I1: registry.Cache.DetachAllFromNetwork
// needs the exact set of affected ids to repush each one's spec to its
// owning agent — a bare row count can't drive that).
func (s *Store) DetachAllFromNetwork(ctx context.Context, networkID string) ([]string, error) {
	return s.q.DetachAllFromNetwork(ctx, networkID)
}

// DeleteNetworkCascade deletes the network identified by (id, accountID) and
// detaches every server still attached to it, atomically in one transaction
// (task-5 review mandate b). Order matters: the ownership-scoped DELETE runs
// FIRST, and DetachAllFromNetwork only runs if that delete actually removed a
// row. Reversing the order (detach unconditionally, then attempt the
// ownership-scoped delete) would let a caller who does NOT own networkID
// still trigger the detach side-effect on a real owner's network — the
// transaction gives atomicity for free, so ordering only has to protect
// against that cross-tenant leak, not against a partial-write crash.
// Returns the number of server_networks rows deleted (0 = not found or not
// owned by accountID; nothing is detached in that case) AND the ids of every
// server detached (task-6 fix wave I1: registry.Cache.DeleteNetworkCascade
// repushes each one's spec so DB-less agents learn about the cascade detach
// without waiting for a reconnect).
func (s *Store) DeleteNetworkCascade(ctx context.Context, id, accountID string) (int64, []string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	n, err := q.DeleteNetwork(ctx, sqlc.DeleteNetworkParams{ID: id, AccountID: accountID})
	if err != nil {
		return 0, nil, err
	}
	if n == 0 {
		return 0, nil, nil // rolled back by the deferred Rollback; nothing to undo
	}
	detached, err := q.DetachAllFromNetwork(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	return n, detached, nil
}

// NetworkExistsForProxy reports whether a network is currently anchored on
// proxyServerID (DeleteServer guard, task-5 review mandate c): a VELOCITY
// proxy backing a live network must not be deletable out from under it,
// which would orphan every attached backend the same way an un-cascaded
// DeleteNetwork would. Not touched by task 4 beyond the pgtype.Text plumbing
// migration 0066 forces (nullable proxy_server_id) — this still answers about
// the legacy anchor column, unrelated to the new per-node membership this
// task adds.
func (s *Store) NetworkExistsForProxy(ctx context.Context, proxyServerID string) (bool, error) {
	return s.q.NetworkExistsForProxy(ctx, pgtype.Text{String: proxyServerID, Valid: proxyServerID != ""})
}

// ProxyServerIDForNetwork resolves networkID's anchor proxy server id
// (server-networks phase 1c, single-proxy-per-network model). SUPERSEDED by
// NetworkProxyForNode (multi-region networks, Task 5): with one proxy per
// node, a network no longer has one anchor proxy, so this method can no
// longer answer "a backend's proxy" correctly and has zero callers left in
// application code (WatchServers' spec-push and the control node's
// resolveID enrichment both moved to NetworkProxyForNode(networkID,
// nodeID)). Left in the store only because the contract-phase migration
// that drops the legacy proxy_server_id anchor column hasn't shipped yet —
// do not add new callers. Returns an error (pgx.ErrNoRows) when networkID
// doesn't exist.
func (s *Store) ProxyServerIDForNetwork(ctx context.Context, networkID string) (string, error) {
	r, err := s.q.ProxyServerIDForNetwork(ctx, networkID)
	return r.String, err
}

// AddProxyToNetwork makes proxyServerID a member of networkID (spec §4.1: a
// proxy joins a network the same way a backend does, via servers.network_id
// — server_networks no longer anchors on one proxy). No port is allocated:
// players reach a proxy on its own public hostname, so nothing dials it
// through an internal edge port the way AttachServerToNetwork's backends are.
//
// The underlying query's WHERE clause (query.sql, task-6 review fix-round,
// Critical) only ever matches a proxy with NO current network_id, or one
// that already equals networkID — never a proxy claimed by a DIFFERENT
// network. That predicate is the actual race-safe enforcement against
// stealing a proxy out of another network; a zero-rows result here just
// means "which of the two reasons was it", classified by
// classifyProxyNotUpdated below into ErrProxyNotUpdated (unknown id, or a
// non-VELOCITY server) or ErrProxyInOtherNetwork (a real VELOCITY server,
// already a member of some OTHER network).
// Runs inside a transaction (task 7, migration 0068): a successful write
// bumps networkID's config_changed_at in the SAME transaction — a new proxy
// joining a node is a render-affecting change for that node's future
// composition (an existing empty node just gained a proxy that can now carry
// backends), and this method's one production caller (api.AttachProxy) is
// exactly the "subsequent proxy" case, not CreateNetwork's first-proxy
// enrollment (that one goes through q.AddProxyToNetwork directly inside its
// own transaction, and needs no extra touch — the network row it just
// inserted already carries config_changed_at = now() from the column's own
// DEFAULT).
func (s *Store) AddProxyToNetwork(ctx context.Context, proxyServerID, networkID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	n, err := q.AddProxyToNetwork(ctx, sqlc.AddProxyToNetworkParams{ID: proxyServerID, NetworkID: networkID})
	if err != nil {
		if isUniqueViolationOn(err, "server_networks_proxy_per_node_idx") {
			return ErrProxyAlreadyOnNode
		}
		return err
	}
	if n == 0 {
		return classifyProxyNotUpdated(ctx, q, proxyServerID, networkID)
	}

	if err := q.TouchNetworkConfigChanged(ctx, networkID); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// classifyProxyNotUpdated distinguishes AddProxyToNetwork's two zero-rows
// causes (task-6 review fix-round, Critical) via a follow-up read: the id
// doesn't exist or isn't a VELOCITY server at all (ErrProxyNotUpdated,
// unchanged from before this fix), vs. it IS a real VELOCITY server but
// already belongs to a DIFFERENT network (the new ErrProxyInOtherNetwork).
// This read runs AFTER the UPDATE already failed — it is diagnostic only,
// not the enforcement boundary (the query's WHERE clause already is that,
// atomically); a concurrent change between the UPDATE and this read can at
// worst pick the less specific of the two error messages, never let a write
// through that shouldn't have happened. q is passed in (not s.q) so
// CreateNetwork's transactional caller can classify against its own
// in-flight transaction's view instead of a separate connection.
func classifyProxyNotUpdated(ctx context.Context, q *sqlc.Queries, proxyServerID, networkID string) error {
	srv, err := q.GetServer(ctx, proxyServerID)
	if err != nil {
		return ErrProxyNotUpdated // unknown id (pgx.ErrNoRows) or a lookup error either way — the caller already treats this as "nothing to do"
	}
	if srv.Type != "VELOCITY" {
		return ErrProxyNotUpdated
	}
	if srv.NetworkID != "" && srv.NetworkID != networkID {
		return ErrProxyInOtherNetwork
	}
	return ErrProxyNotUpdated
}

// NetworkProxyForNode returns the id of networkID's proxy on nodeID, or ""
// when the network has no proxy there. "" is not an error: it is exactly the
// case AttachServer turns into "create a proxy in this region first" (spec
// §4.2). This is THE derivation of "a backend's proxy" in the multi-region
// model — a backend's proxy is no longer a stored column, it is looked up by
// (networkID, the backend's own node_id) through this method.
func (s *Store) NetworkProxyForNode(ctx context.Context, networkID, nodeID string) (string, error) {
	ids, err := s.q.NetworkProxyForNode(ctx, sqlc.NetworkProxyForNodeParams{NetworkID: networkID, NodeID: nodeID})
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// ListNetworkProxies returns the ids of every proxy in networkID, ordered by
// id, for the panel's region-by-region view (spec §4.3).
func (s *Store) ListNetworkProxies(ctx context.Context, networkID string) ([]string, error) {
	return s.q.ListNetworkProxies(ctx, networkID)
}

// BackendsOnNode returns the ids of every non-proxy member of networkID
// living on nodeID — exactly the servers that would be stranded if that
// node's proxy went away (task 8). Two callers: proxyHasBackends
// (internal/api) gates delete/type-change/plan-change on a VELOCITY proxy,
// and AttachProxy repushes each of these ids' specs through registry.Cache
// after a node's proxy membership changes, closing the gap NetworksStore's
// doc comment named (a backend's spec otherwise keeps the OLD proxy's
// forwarding.secret until something repushes it).
func (s *Store) BackendsOnNode(ctx context.Context, networkID, nodeID string) ([]string, error) {
	return s.q.BackendsOnNode(ctx, sqlc.BackendsOnNodeParams{NetworkID: networkID, NodeID: nodeID})
}

// ListNetworkServers returns the ids of EVERY member of networkID — proxies
// AND backends, across every node — unlike ListNetworkProxies (VELOCITY
// only) and BackendsOnNode (one node only) above. The one caller,
// SetNetworkAuthMode's post-write repush (internal/api), needs the whole
// membership: the mode is a property of the network, so a write must reach
// every server whose spec carries it.
func (s *Store) ListNetworkServers(ctx context.Context, networkID string) ([]string, error) {
	return s.q.ListNetworkServers(ctx, networkID)
}

// SetNetworkAuthMode writes networkID's Velocity forwarding-auth mode
// (network-config-ownership Task 6). mode must already be validated by the
// caller (internal/api's SetNetworkAuthMode RPC rejects anything but
// "premium"/"offline" with InvalidArgument) — this is the only writer of the
// column anywhere in the codebase, so nothing else needs to guard it
// independently.
func (s *Store) SetNetworkAuthMode(ctx context.Context, id, mode string) error {
	return s.q.SetNetworkAuthMode(ctx, sqlc.SetNetworkAuthModeParams{ID: id, AuthMode: mode})
}

// NetworkAuthMode reads networkID's current auth_mode straight from the DB
// (network-config-ownership Task 6 addendum §3.1) — the ONLY source
// specForWatch (internal/clustersvc/controlserver.go) is allowed to trust on
// every spec push: an in-memory copy on store.Server would go stale/blank
// across a control-plane restart (GetServer/ListServers never populate it —
// see store.Server.NetworkAuthMode's doc comment), silently breaking both
// renderers the moment the process restarts. Callers must never turn a
// lookup error into a guessed "premium" — see specForWatch, which leaves the
// spec field empty on any error here; "" is exactly the state both renderers
// already treat as a safe no-op (design spec §3.3b/§4.1).
func (s *Store) NetworkAuthMode(ctx context.Context, id string) (string, error) {
	return s.q.NetworkAuthMode(ctx, id)
}

// AttachServerToNetwork attaches serverID to networkID, allocating it the
// lowest free node-local Velocity edge port in [portFrom,portTo] (ADR-0050
// port-routing; migration 0064's servers_network_port_per_node_idx is the
// DB-level allocation boundary, scoped to (node_id, network_port) — task-11:
// the same port number on two different nodes is not a collision). Runs in a
// transaction: read the currently-used ports ON serverID's OWN node, pick the
// min free one, write network_id/public_join_disabled/network_port together,
// commit. If a concurrent attach wins the race for the same port on the same
// node, the commit-time (or write-time) unique-violation on
// servers_network_port_per_node_idx is retried — up to maxAttachPortRetries
// times — with a fresh scan each time (same class as CreateNetwork/
// ErrProxyAlreadyAnchored, migration 0053). Returns ErrNetworkPortsExhausted
// if no free port exists in the range; the attempt is then a no-op (the
// transaction rolls back, nothing is written).
func (s *Store) AttachServerToNetwork(ctx context.Context, serverID, networkID string, private bool, portFrom, portTo int) (int, error) {
	var lastErr error
	for attempt := 0; attempt < maxAttachPortRetries; attempt++ {
		port, err := s.attachServerToNetworkOnce(ctx, serverID, networkID, private, portFrom, portTo)
		if err == nil {
			return port, nil
		}
		if isUniqueViolationOn(err, "servers_network_port_per_node_idx") {
			lastErr = err
			continue // another concurrent attach took the port we picked; rescan and retry
		}
		return 0, err
	}
	// Every retry was consumed by a real unique-violation race, not a
	// definitive "range is full" rescan (attachServerToNetworkOnce already
	// returns ErrNetworkPortsExhausted directly for that case — see above).
	// The caller must still see the honest sentinel here, never the raw
	// *pgconn.PgError constraint text (task-3 review mandate on T2's
	// original bare `return 0, lastErr`).
	return 0, fmt.Errorf("%w: exhausted %d retries racing for a network port: %v", ErrNetworkPortsExhausted, maxAttachPortRetries, lastErr)
}

// attachServerToNetworkOnce is one attempt of AttachServerToNetwork's
// transaction: resolve serverID's node, scan used ports ON THAT NODE, pick
// the min free one in range, write it. Split out so the retry loop above can
// re-run the whole scan-then-write sequence from scratch on a losing race,
// rather than retrying only the write with a stale port.
func (s *Store) attachServerToNetworkOnce(ctx context.Context, serverID, networkID string, private bool, portFrom, portTo int) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	srv, err := q.GetServer(ctx, serverID)
	if err != nil {
		return 0, err
	}

	used, err := q.UsedNetworkPortsOnNode(ctx, srv.NodeID)
	if err != nil {
		return 0, err
	}
	usedSet := make(map[int]bool, len(used))
	for _, p := range used {
		usedSet[int(p)] = true
	}
	port := 0
	for p := portFrom; p <= portTo; p++ {
		if !usedSet[p] {
			port = p
			break
		}
	}
	if port == 0 {
		return 0, ErrNetworkPortsExhausted
	}

	if err := q.SetServerNetworkPort(ctx, sqlc.SetServerNetworkPortParams{
		ID:                 serverID,
		NetworkID:          networkID,
		PublicJoinDisabled: private,
		NetworkPort:        int32(port),
	}); err != nil {
		return 0, err
	}
	// task 7, migration 0068: a new backend joining the network changes its
	// proxy's future [servers] composition — bump in the same transaction as
	// the attach itself.
	if err := q.TouchNetworkConfigChanged(ctx, networkID); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return port, nil
}
