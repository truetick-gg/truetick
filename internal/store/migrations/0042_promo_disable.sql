-- +goose Up
-- Soft-disable for promo codes: a disabled code can no longer be redeemed but is
-- kept (with its redemption history) for audit/attribution. Nullable column =
-- pure expand, no backfill.
ALTER TABLE promo_codes ADD COLUMN disabled_at TIMESTAMPTZ NULL;

-- +goose Down
ALTER TABLE promo_codes DROP COLUMN disabled_at;
