-- +goose Up
-- Partner discount (ADR-0076): basis points off every price-formula charge on
-- the account, with an expiry. 5000 = 50 %. discount_until NULL is allowed by
-- the schema only so this stays a pure expand; the admin RPC refuses to store
-- a discount without an expiry (policy: 3 months, renewed at check-in).
ALTER TABLE accounts ADD COLUMN discount_bps   INT NOT NULL DEFAULT 0
    CHECK (discount_bps >= 0 AND discount_bps <= 10000);
ALTER TABLE accounts ADD COLUMN discount_until TIMESTAMPTZ NULL;
ALTER TABLE accounts ADD COLUMN discount_note  TEXT NOT NULL DEFAULT '';

-- list_amount_micros: the price-formula amount BEFORE the discount, same sign
-- as amount_micros, for rows the formula produced (flat day, accrual, resize
-- proration). NULL = rows written before this migration and non-price kinds
-- (topup, admin_adjust, refund, signup_credit, referral_*, contribution_reward).
-- Two sums rather than a bps on the row: an accrual row accumulates across a
-- UTC day and a discount can change mid-day — two sums still add up honestly.
ALTER TABLE ledger ADD COLUMN list_amount_micros BIGINT NULL;

-- +goose Down
ALTER TABLE ledger DROP COLUMN list_amount_micros;
ALTER TABLE accounts DROP COLUMN discount_note;
ALTER TABLE accounts DROP COLUMN discount_until;
ALTER TABLE accounts DROP COLUMN discount_bps;
