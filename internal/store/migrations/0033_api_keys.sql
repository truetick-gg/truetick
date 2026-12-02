-- +goose Up
-- Per-account scoped API keys (AI-native Stage 0, ADR-0028). Secret stored as
-- sha256 hash only; scopes space-joined; not publicly exposed yet.
CREATE TABLE api_keys (
    id           TEXT PRIMARY KEY,
    account_id   TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    key_hash     BYTEA NOT NULL,
    scopes       TEXT NOT NULL,             -- space-joined scope tokens
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ NULL,
    revoked_at   TIMESTAMPTZ NULL
);
CREATE UNIQUE INDEX api_keys_hash_uniq ON api_keys (key_hash);
CREATE INDEX api_keys_account ON api_keys (account_id);

-- +goose Down
DROP TABLE api_keys;
