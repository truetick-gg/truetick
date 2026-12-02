-- +goose Up
-- external_backend_port: the PUBLIC edge port an EXTERNAL Velocity/BungeeCord
-- proxy (on another host) dials to reach this backend deterministically,
-- bypassing hostname routing (2026-07-21 external-backend design). 0 = none.
-- Partial unique index = allocation race guard (same class as 0054).
ALTER TABLE servers ADD COLUMN external_backend_port integer NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX servers_external_backend_port_idx ON servers(external_backend_port) WHERE external_backend_port > 0;

-- +goose Down
DROP INDEX servers_external_backend_port_idx;
ALTER TABLE servers DROP COLUMN external_backend_port;
