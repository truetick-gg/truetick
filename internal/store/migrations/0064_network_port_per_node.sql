-- +goose Up
-- network_port has always been node-local in meaning (ADR-0050 port-routing:
-- the proxy dials 172.17.0.1:<port> on its OWN node) while the index enforced
-- global uniqueness. Harmless with one node per region, wasteful as the fleet
-- grows, and the code comment beside it described an invariant the schema did
-- not have.
DROP INDEX servers_network_port_idx;
CREATE UNIQUE INDEX servers_network_port_per_node_idx
    ON servers (node_id, network_port) WHERE network_port > 0;

-- +goose Down
-- Will fail if, by the time of rollback, two servers on different nodes have
-- come to share a port — that's the honest outcome: refusing to silently pick
-- a winner and clear the other's port out from under it.
DROP INDEX servers_network_port_per_node_idx;
CREATE UNIQUE INDEX servers_network_port_idx ON servers (network_port) WHERE network_port > 0;
