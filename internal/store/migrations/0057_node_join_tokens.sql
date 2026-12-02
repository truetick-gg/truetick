-- +goose Up
-- Single-use join tokens for auto-provisioned node bootstrap (ADR-0041 / F2b).
-- The raw token is never stored; token_hash = sha256(raw) hex. A token is
-- consumed atomically (used_at set) and is valid only while unused and unexpired.
CREATE TABLE node_join_tokens (
    token_hash TEXT PRIMARY KEY,
    node_id    TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE node_join_tokens;
