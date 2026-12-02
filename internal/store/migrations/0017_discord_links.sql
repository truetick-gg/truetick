-- +goose Up
-- One-time code minted by the panel; redeemed by the bot via /link. Short TTL.
CREATE TABLE discord_link_codes (
    code       TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ
);

-- Discord user <-> account binding. 1:1 in both directions.
CREATE TABLE discord_links (
    discord_user_id TEXT PRIMARY KEY,
    account_id      TEXT NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE discord_links;
DROP TABLE discord_link_codes;
