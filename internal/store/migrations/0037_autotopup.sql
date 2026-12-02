-- +goose Up
CREATE TABLE autotopup_settings (
    account_id         TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    enabled            BOOLEAN NOT NULL DEFAULT false,
    threshold_micros   BIGINT  NOT NULL,
    amount_micros      BIGINT  NOT NULL,
    monthly_cap_micros BIGINT  NOT NULL,
    last_triggered_at  TIMESTAMPTZ,
    episode_notice_count INT NOT NULL DEFAULT 0,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE autotopup_settings;
