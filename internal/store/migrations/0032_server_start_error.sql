-- +goose Up
ALTER TABLE servers ADD COLUMN start_error TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE servers DROP COLUMN start_error;
