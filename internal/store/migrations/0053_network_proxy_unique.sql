-- +goose Up
-- One network per proxy, enforced at the DB level (task-6 re-review,
-- "Important" finding): CreateNetwork's app-layer guard
-- (NetworkExistsForProxy, checked then the row is inserted) is a
-- check-then-act sequence with no transaction and no DB constraint backing
-- it — two concurrent CreateNetwork calls for the same proxy_server_id can
-- both pass the check before either insert lands, producing two networks
-- anchored on one proxy (ambiguous for the phase-1b resolver: which network
-- does a join through this proxy belong to?). This unique index is the
-- actual race-safe boundary; the app-layer check stays as a fast-path for a
-- friendly error in the common, non-racing case (mirrors
-- servers_one_free_per_account, migration 0038, same pattern).
CREATE UNIQUE INDEX server_networks_proxy_server_id_idx ON server_networks(proxy_server_id);

-- +goose Down
DROP INDEX server_networks_proxy_server_id_idx;
