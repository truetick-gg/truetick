-- +goose Up
-- Push outbox. Producers (lifecycle transition hook, meter low-balance hook)
-- insert rows; the Discord bot polls undelivered, DMs them, marks delivered.
CREATE TABLE notifications (
    id           BIGSERIAL PRIMARY KEY,
    account_id   TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    kind         TEXT NOT NULL,            -- server_woke | server_slept | low_balance
    server_id    TEXT,                     -- null for account-level events
    payload      JSONB NOT NULL DEFAULT '{}',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at TIMESTAMPTZ,
    dedup_key    TEXT                      -- e.g. low_balance:<account>:<utc-date>
);
-- Fast scan for the poller.
CREATE INDEX notifications_pending ON notifications (id) WHERE delivered_at IS NULL;
-- Idempotency for dedup'd producers (low_balance). NULLs are distinct, so
-- non-dedup'd rows never collide.
CREATE UNIQUE INDEX notifications_dedup ON notifications (dedup_key) WHERE dedup_key IS NOT NULL;

-- +goose Down
DROP TABLE notifications;
