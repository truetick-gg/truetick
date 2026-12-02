-- +goose Up
-- Region-less hostnames (dual-address): the primary hostname moves to the apex
-- (<id>.truetick.gg); the previous <slug>.<node>.truetick.gg form is kept here as
-- an alias so players' saved addresses keep resolving. Backfill of existing rows
-- and DNS-record creation are done domain-aware in Go (ReconcileDNS), not here —
-- a migration must not depend on config or reach an external API.
ALTER TABLE servers ADD COLUMN hostname_aliases TEXT[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE servers DROP COLUMN hostname_aliases;
