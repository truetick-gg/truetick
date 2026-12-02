-- +goose Up
-- OAuth device-grant codes for CLI login (ADR-0034). device_code is the opaque
-- poll secret; user_code is the short human code confirmed in the panel. The minted
-- ttk_ secret is stowed transiently and returned exactly once (status -> consumed).
CREATE TABLE device_codes (
    device_code TEXT PRIMARY KEY,
    user_code   TEXT NOT NULL UNIQUE,
    account_id  TEXT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    secret      TEXT NULL,
    status      TEXT NOT NULL DEFAULT 'pending',  -- pending | approved | consumed
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL
);
CREATE INDEX device_codes_expires ON device_codes (expires_at);

-- +goose Down
DROP TABLE device_codes;
