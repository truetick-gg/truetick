-- +goose Up
CREATE TABLE nodes (
    id          TEXT PRIMARY KEY,
    region      TEXT NOT NULL,
    label       TEXT NOT NULL DEFAULT '',
    kind        TEXT NOT NULL DEFAULT 'local',   -- 'local' | 'remote'
    endpoint    TEXT NOT NULL DEFAULT '',         -- gRPC host:port; '' for local
    public_host TEXT NOT NULL DEFAULT '',         -- DNS suffix, e.g. 'na.truetick.gg'
    public_ip   TEXT NOT NULL DEFAULT '',
    state       TEXT NOT NULL DEFAULT 'active',   -- 'active' | 'draining' | 'down'
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Seed the single existing node (the NA box). public_host/public_ip are filled
-- from config at deploy time via an idempotent upsert (Task 8); the seed keeps
-- the FK satisfiable for the backfill below.
INSERT INTO nodes (id, region, label, kind) VALUES ('na-1', 'na', 'NA (OVH BHS)', 'local');

ALTER TABLE servers ADD COLUMN node_id TEXT REFERENCES nodes(id);
UPDATE servers SET node_id = 'na-1' WHERE node_id IS NULL;
ALTER TABLE servers ALTER COLUMN node_id SET NOT NULL;

-- +goose Down
ALTER TABLE servers DROP COLUMN node_id;
DROP TABLE nodes;
