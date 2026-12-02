-- +goose Up
-- Multi-region networks (spec 2026-08-15): a network is no longer anchored on
-- ONE proxy. Every proxy joins its network the same way a backend does
-- (servers.network_id), and a backend's proxy is derived from its node.
-- Expand phase only: proxy_server_id/region stay readable so the currently
-- deployed control-plane keeps working during the rollout; the contract
-- migration that drops them ships in a later release.
--
-- server_networks_proxy_server_id_idx (migration 0053) is NOT dropped here
-- (review fix-round-1, Critical): it is the only race-safe boundary
-- CreateNetwork's live RPC has against two concurrent calls anchoring two
-- networks on the same proxy (internal/api/networks.go — NetworkExistsForProxy
-- is a check-then-act, not a guard on its own; clustersvc/controlserver.go
-- would then stamp both networks' backends with the same proxy's
-- forwarding.secret). Making the column nullable does not weaken this
-- index: Postgres unique indexes never compare NULLs against each other, so
-- networks with no anchor (proxy_server_id IS NULL) coexist freely while "a
-- real proxy anchors at most one network" stays enforced. The index is
-- retired only in the later contract migration, alongside the column itself.
ALTER TABLE server_networks ALTER COLUMN proxy_server_id DROP NOT NULL;

-- Backfill: the anchor proxy of every existing network becomes a member of it.
UPDATE servers s
   SET network_id = n.id
  FROM server_networks n
 WHERE n.proxy_server_id = s.id
   AND s.network_id = '';

-- One proxy per node per network. This is a SEPARATE race-safe boundary from
-- migration 0053's index above (that one still guards "a proxy anchors at
-- most one network"; this one guards the new per-node membership path,
-- AddProxyToNetwork): two concurrent AddProxyToNetwork calls for the same
-- node can both pass an app-layer check, and the phase-1b resolver has no
-- answer for "which proxy on this node serves this backend" if both land.
CREATE UNIQUE INDEX server_networks_proxy_per_node_idx
    ON servers (network_id, node_id)
 WHERE network_id <> '' AND type = 'VELOCITY';

-- +goose Down
-- server_networks_proxy_server_id_idx is not recreated here: it was never
-- dropped by Up above.
DROP INDEX server_networks_proxy_per_node_idx;
UPDATE servers s SET network_id = ''
  FROM server_networks n
 WHERE n.proxy_server_id = s.id AND s.network_id = n.id;
ALTER TABLE server_networks ALTER COLUMN proxy_server_id SET NOT NULL;
