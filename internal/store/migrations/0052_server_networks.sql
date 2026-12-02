-- +goose Up
-- server_networks: a network is a LINK between existing servers (ADR-0050) —
-- one always-on VELOCITY proxy + sleeping backends. Single-region by design.
CREATE TABLE server_networks (
    id              text PRIMARY KEY,
    account_id      text NOT NULL REFERENCES accounts(id),
    proxy_server_id text NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    region          text NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE servers ADD COLUMN network_id text NOT NULL DEFAULT '';
-- public_join_disabled: private backend — both resolvers answer not-found on the
-- public hostname (spec §5). Kept on servers, not the network, so detach is one write.
ALTER TABLE servers ADD COLUMN public_join_disabled boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE servers DROP COLUMN public_join_disabled;
ALTER TABLE servers DROP COLUMN network_id;
DROP TABLE server_networks;
