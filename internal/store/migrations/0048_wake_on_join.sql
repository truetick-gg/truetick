-- +goose Up
-- wake_on_join: false → sleeping server does not wake on player join; start only
-- manually (panel/API). Gates ONLY join-path (edge), not manual Start.
ALTER TABLE servers ADD COLUMN wake_on_join BOOLEAN NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE servers DROP COLUMN wake_on_join;
