-- +goose Up
-- Discord webhook for TPS alerts; empty = alerts off. User-provided, per server.
ALTER TABLE servers ADD COLUMN alert_webhook_url TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE servers DROP COLUMN alert_webhook_url;
