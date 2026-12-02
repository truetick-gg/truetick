-- +goose Up
-- Custom domains (spec 2026-09-08-custom-domains-design.md). The source of
-- truth for "which outside name belongs to which server", separate from
-- servers.hostname_aliases: that column means one thing since ADR-0046 (legacy
-- addresses of the same server, rewritten by ReconcileDNS), and it is a bare
-- TEXT[] with no uniqueness - two servers claiming one name there would race
-- for the byHost key. Only rows in state 'verified' are projected into the
-- alias channel that reaches the nodes.
--
-- account_id is denormalized so account-scoped reads need no join to servers,
-- the same reasoning as server_members in 0074.
CREATE TABLE server_domains (
    domain          TEXT PRIMARY KEY,
    server_id       TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    account_id      TEXT NOT NULL,
    state           TEXT NOT NULL CHECK (state IN ('pending','verified','failed')),
    last_checked_at TIMESTAMPTZ,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    verified_at     TIMESTAMPTZ
);
CREATE INDEX server_domains_server_id_idx ON server_domains (server_id);

-- +goose Down
DROP TABLE server_domains;
