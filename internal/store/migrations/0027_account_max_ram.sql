-- +goose Up
-- Per-account RAM ceiling (ram-tiers-24-32gb): gates the max RAM the account can
-- create. Default 16384 = the public top tier (no regression). Admin raises it to
-- unlock 24/32 GB premium tiers for a specific account.
ALTER TABLE accounts ADD COLUMN max_ram_mb INT NOT NULL DEFAULT 16384;

-- +goose Down
ALTER TABLE accounts DROP COLUMN max_ram_mb;
