-- +goose Up
-- Daily metered-usage rollup: one accrual row per (account, server, UTC day),
-- accumulated in place instead of one row per meter tick. The note carries the
-- dedup key "accrual-day:<serverID>:<YYYY-MM-DD>" (mirrors the flat-day key).
-- Partial unique index scoped to kind='accrual' so other kinds (topup, flat,
-- admin_adjust, signup_credit) are untouched and may repeat freely.
CREATE UNIQUE INDEX ledger_accrual_day_uniq
    ON ledger (account_id, server_id, note)
    WHERE kind = 'accrual';

-- +goose Down
DROP INDEX ledger_accrual_day_uniq;
