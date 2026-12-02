-- +goose Up
-- Free-tier public funnel (spec 2026-07-08, §8): honest-scarcity waitlist for
-- when a region's free pool is full (errFreePoolFull). One row per account
-- (UNIQUE account_id) — idempotent join, FIFO position within region ordered
-- by created_at. notified_at/claimed_at stay nullable and the row is kept
-- (not deleted) on claim, for analytics; Leave is the only hard delete.
CREATE TABLE free_waitlist (
    id          bigserial PRIMARY KEY,
    account_id  text NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE CASCADE,
    region      text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    notified_at timestamptz,
    claimed_at  timestamptz
);
CREATE INDEX free_waitlist_region_created_idx ON free_waitlist (region, created_at);

-- +goose Down
DROP TABLE free_waitlist;
