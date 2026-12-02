-- +goose Up
-- Per-server disk-quota flag: set by the quota sweep when <data> exceeds the cap;
-- gates start/bake until the owner frees space. ADR-0020 (anti-abuse layer 3).
ALTER TABLE servers ADD COLUMN quota_exceeded BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE servers DROP COLUMN quota_exceeded;
