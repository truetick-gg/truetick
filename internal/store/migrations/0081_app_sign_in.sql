-- +goose Up
-- Third-party app sign-in (ADR-0084). app_clients = manually registered public
-- clients (no secret: client_id is a consent label and a limit key, not an
-- authenticator). app_tokens = user-bound tta_ tokens, sha256 only, scopes
-- space-joined like api_keys. device_codes gains the app columns: a NULL
-- client_id is the unchanged CLI (ttk_) grant.
CREATE TABLE app_clients (
    client_id      TEXT PRIMARY KEY CHECK (client_id ~ '^[a-z0-9-]{3,40}$'),
    name           TEXT NOT NULL,
    allowed_scopes TEXT NOT NULL,
    homepage_url   TEXT NULL,
    disabled       BOOLEAN NOT NULL DEFAULT false,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE app_tokens (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_id    TEXT NOT NULL REFERENCES app_clients(client_id),
    prefix       TEXT NOT NULL,
    token_hash   BYTEA NOT NULL,
    scopes       TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ NULL,
    revoked_at   TIMESTAMPTZ NULL
);
CREATE UNIQUE INDEX app_tokens_hash_uniq ON app_tokens (token_hash);
CREATE INDEX app_tokens_user ON app_tokens (user_id);

ALTER TABLE device_codes
    ADD COLUMN client_id TEXT NULL REFERENCES app_clients(client_id),
    ADD COLUMN scope     TEXT NULL,
    ADD COLUMN user_id   TEXT NULL REFERENCES users(id) ON DELETE CASCADE;

-- +goose Down
ALTER TABLE device_codes DROP COLUMN user_id, DROP COLUMN scope, DROP COLUMN client_id;
DROP TABLE app_tokens;
DROP TABLE app_clients;
