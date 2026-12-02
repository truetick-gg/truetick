-- +goose Up
ALTER TABLE accounts ADD COLUMN referral_code TEXT UNIQUE;

CREATE TABLE referrals (
    referrer_account TEXT NOT NULL REFERENCES accounts(id),
    referee_account  TEXT NOT NULL UNIQUE REFERENCES accounts(id),
    code_used        TEXT NOT NULL,
    status           TEXT NOT NULL DEFAULT 'pending',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at     TIMESTAMPTZ
);
CREATE INDEX referrals_referrer_idx ON referrals(referrer_account);

-- +goose Down
DROP TABLE referrals;
ALTER TABLE accounts DROP COLUMN referral_code;
