-- +goose Up
-- First-touch campaign tags (utm_source/medium/campaign) captured at signup so
-- paid channels can be tied to accounts and Paddle money in our own DB — no ad
-- tag, no advertising identifier (privacy page). Expand-only: nullable, no
-- backfill; existing accounts simply have no tags.
ALTER TABLE accounts ADD COLUMN utm_source text;
ALTER TABLE accounts ADD COLUMN utm_medium text;
ALTER TABLE accounts ADD COLUMN utm_campaign text;

-- +goose Down
ALTER TABLE accounts DROP COLUMN utm_campaign;
ALTER TABLE accounts DROP COLUMN utm_medium;
ALTER TABLE accounts DROP COLUMN utm_source;
