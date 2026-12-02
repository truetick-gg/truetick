-- +goose Up
-- plan: 'metered' (pay per played GB-hour, scale-to-zero) | 'flat' (24/7, daily charge).
ALTER TABLE servers ADD COLUMN plan TEXT NOT NULL DEFAULT 'metered';

-- +goose Down
ALTER TABLE servers DROP COLUMN plan;
