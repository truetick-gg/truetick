-- +goose Up
-- Per-server disk quota (per-server-disk-quota): disk_quota_mb is an admin
-- override (0 = use the per-tier/global default); disk_usage_mb is the last du
-- measurement (NULL = never measured) surfaced honestly in the panel.
ALTER TABLE servers ADD COLUMN disk_quota_mb BIGINT NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN disk_usage_mb BIGINT;

-- +goose Down
ALTER TABLE servers DROP COLUMN disk_usage_mb;
ALTER TABLE servers DROP COLUMN disk_quota_mb;
