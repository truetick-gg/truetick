-- +goose Up
-- Account-level audit: who changed the account's membership, and when.
-- server_audit is keyed by server; a removed member or a changed role belongs
-- to no server, so none of it was recorded — a co-owner could remove another
-- and nobody could tell afterwards who did it (cedarsmp, 2026-09-28).
--
-- Ids only, no email snapshot: emails are joined at read time, so account
-- deletion's anonymization of users also covers this history. No foreign keys
-- on purpose (same reason as server_events, 0045): history must survive a
-- removed membership and a deleted user.
CREATE TABLE account_audit (
    id             TEXT PRIMARY KEY,
    account_id     TEXT NOT NULL,
    actor_user_id  TEXT NOT NULL DEFAULT '',
    actor_kind     TEXT NOT NULL DEFAULT 'user',
    action         TEXT NOT NULL,
    target_user_id TEXT NOT NULL DEFAULT '',
    detail         TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX account_audit_account_idx ON account_audit (account_id, created_at DESC);

-- +goose Down
DROP TABLE account_audit;
