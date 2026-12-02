-- +goose Up
-- Free-tier monthly awake-time grant (spec 2026-06-18, decision 8): a stored
-- counter keyed by UTC month — deliberately NOT wallet credit. New month =
-- new row = counter resets implicitly.
CREATE TABLE free_awake_usage (
    account_id    TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    month_key     TEXT NOT NULL, -- 'YYYY-MM' in UTC
    awake_seconds BIGINT NOT NULL DEFAULT 0,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, month_key)
);

-- Per-node free-pool size, mirrored into the nodes registry so the CONTROL
-- node can gate free-create per region (the authoritative value lives in each
-- box's dataPlane.freePoolCores config; v1 sync = operator SQL on enable,
-- documented in deploy.md — Task 12). Consumed by Task 3 (create gate) and
-- Task 9 (region free_available flag).
ALTER TABLE nodes ADD COLUMN free_pool_cores DOUBLE PRECISION NOT NULL DEFAULT 0;

-- Hard anti-abuse boundary: at most ONE free-plan server per account. The
-- CreateServer app-level count is a fast-path/UX check; this index is the
-- actual enforcement under concurrency.
CREATE UNIQUE INDEX servers_one_free_per_account ON servers (account_id) WHERE plan = 'free';

-- +goose Down
DROP INDEX servers_one_free_per_account;
ALTER TABLE nodes DROP COLUMN free_pool_cores;
DROP TABLE free_awake_usage;
