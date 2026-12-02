-- +goose Up
-- Monthly spend cap (spec 2026-07-07): opt-in ceiling on metered spend per
-- account. 0 = disabled. Enforced in Meter.tick + wake gate; flat/free excluded.
ALTER TABLE accounts ADD COLUMN spend_cap_micros BIGINT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE accounts DROP COLUMN spend_cap_micros;
