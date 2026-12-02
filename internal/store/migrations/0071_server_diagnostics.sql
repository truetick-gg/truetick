-- +goose Up
-- One row = one diagnosis of one server at one moment.
CREATE TABLE server_diagnostics (
    -- No FK on servers, mirroring server_tick_minutes (0062): a diagnosis must
    -- survive a delete race and never block deletion. The customer most likely
    -- to delete right after a lagging night is exactly the one a CASCADE would
    -- erase the evidence for — and here the row IS the evidence.
    id          text        PRIMARY KEY,
    server_id   text        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    -- Where it was physically measured. A diagnosis that cannot name its node
    -- is the 2026-07-26 disk bug waiting to happen again.
    node_id     text        NOT NULL,
    -- The core AS IT WAS at snapshot time: a measurement on one version is a
    -- guess on the next, and this row will be read after upgrades.
    core_type   text        NOT NULL,
    mc_version  text        NOT NULL,
    kind        text        NOT NULL,  -- 'auto' | 'manual'
    depth       text        NOT NULL,  -- 'counters' | 'profile'

    -- Every measurement below is NULL when it was NOT taken. NULL is not 0:
    -- "we did not measure throttling" and "we measured it and it was zero" are
    -- opposite claims, and only the second one clears the platform of blame.
    -- Same reasoning as 0062's mspt_p95.
    throttled_pct    double precision,
    gc_wall_pct      double precision,
    heap_used_bytes  bigint,
    heap_max_bytes   bigint,
    ticking_entities integer,
    loaded_chunks    integer,

    -- Why a block is absent, in the collector's own words. Shown to the owner
    -- verbatim, so an empty block still says something true.
    platform_absent text NOT NULL DEFAULT '',
    content_absent  text NOT NULL DEFAULT '',

    -- Detail read whole, never queried by field: per-type entity counts, mob
    -- caps per category, distances.
    platform_detail jsonb,
    content_detail  jsonb
);

CREATE INDEX server_diagnostics_server_created
    ON server_diagnostics (server_id, created_at DESC);

-- +goose Down
DROP TABLE server_diagnostics;
