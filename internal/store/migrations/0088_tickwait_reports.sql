-- +goose Up
-- TickWait reports (ADR-0105): CPU-wait measurements uploaded by the open-source
-- plugin from any host, each public at its own link. Only aggregates are stored —
-- no server address, players or uploader IP. fleet_node_id is set by the API when
-- the upload came from one of our nodes' addresses, never by the uploader;
-- fleet_region is that node's region. Customers' servers share those addresses,
-- so the label says where an upload came from, not who measured it: the
-- "measured on TrueTick" list on /tickwait shows only rows an operator set
-- featured_at on (docs/ops/deploy.md §tickwait). Expand-only: a new table.
CREATE TABLE tickwait_reports (
    id                TEXT PRIMARY KEY,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    delete_token_hash TEXT NOT NULL,
    plugin_version    TEXT NOT NULL,
    host_label        TEXT NOT NULL DEFAULT '',
    plan_label        TEXT NOT NULL DEFAULT '',
    server_software   TEXT NOT NULL DEFAULT '',
    mc_version        TEXT NOT NULL DEFAULT '',
    cpu_model         TEXT NOT NULL DEFAULT '',
    fleet_node_id     TEXT,
    fleet_region      TEXT NOT NULL DEFAULT '',
    window_start      TIMESTAMPTZ NOT NULL,
    window_end        TIMESTAMPTZ NOT NULL,
    minutes           INTEGER NOT NULL,
    payload           JSONB NOT NULL,
    featured_at       TIMESTAMPTZ
);
CREATE INDEX tickwait_reports_featured_idx ON tickwait_reports (featured_at DESC)
    WHERE featured_at IS NOT NULL;

-- +goose Down
DROP TABLE tickwait_reports;
