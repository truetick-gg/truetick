-- +goose Up
-- network_port: the node-local edge port Velocity dials to reach this backend
-- (ADR-0050 port-routing; hostname routing refuted by live spike S2). 0 = none.
-- Partial unique index = allocation race guard (same class as 0053).
ALTER TABLE servers ADD COLUMN network_port integer NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX servers_network_port_idx ON servers(network_port) WHERE network_port > 0;

-- +goose Down
DROP INDEX servers_network_port_idx;
ALTER TABLE servers DROP COLUMN network_port;
