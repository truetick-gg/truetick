-- +goose Up
-- Promo codes (founder-issued wallet credit) + signup referral attribution.
ALTER TABLE accounts ADD COLUMN referral_source TEXT NULL;

CREATE TABLE promo_codes (
    code          TEXT PRIMARY KEY,
    amount_micros BIGINT NOT NULL CHECK (amount_micros > 0),
    source        TEXT NOT NULL,
    max_uses      INT NOT NULL CHECK (max_uses > 0),
    expires_at    TIMESTAMPTZ NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE promo_redemptions (
    code        TEXT NOT NULL REFERENCES promo_codes(code),
    account_id  TEXT NOT NULL REFERENCES accounts(id),
    redeemed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (code, account_id)
);

-- +goose Down
DROP TABLE promo_redemptions;
DROP TABLE promo_codes;
ALTER TABLE accounts DROP COLUMN referral_source;
