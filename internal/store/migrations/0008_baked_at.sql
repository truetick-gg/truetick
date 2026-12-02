-- +goose Up
-- baked_at marks the first successful boot (jar download + world gen done);
-- NULL = the first boot has not completed yet (ADR-0018 pre-bake).
ALTER TABLE servers ADD COLUMN baked_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE servers DROP COLUMN baked_at;
