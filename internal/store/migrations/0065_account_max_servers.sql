-- +goose Up
-- Per-account server cap: 0 = fall back to dataPlane.maxServersPerAccount.
-- A network spanning two regions eats 4 of the global 5 slots, and raising the
-- global default would weaken ADR-0020 for every account at once.
ALTER TABLE accounts ADD COLUMN max_servers integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE accounts DROP COLUMN max_servers;
