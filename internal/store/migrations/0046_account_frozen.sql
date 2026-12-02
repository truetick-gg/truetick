-- +goose Up
-- Admin account freeze (anti-abuse): frozen_at set = account suspended.
-- Enforcement is control-side (lifecycle admit + AuthorizeWake + CreateServer);
-- login/topup/delete stay allowed on purpose (owner can see status, pay, take data).
ALTER TABLE accounts ADD COLUMN frozen_at TIMESTAMPTZ;
ALTER TABLE accounts ADD COLUMN frozen_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE accounts DROP COLUMN frozen_reason;
ALTER TABLE accounts DROP COLUMN frozen_at;
