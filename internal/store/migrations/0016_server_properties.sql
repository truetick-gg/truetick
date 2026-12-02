-- +goose Up
-- User-editable server.properties (subset, see internal/serverprops) stored as a
-- JSON object {propKey: value}; empty object = all defaults. idle_timeout_minutes
-- overrides the global idle timeout for this server (0 = use the global default).
ALTER TABLE servers ADD COLUMN properties JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE servers ADD COLUMN idle_timeout_minutes INT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE servers DROP COLUMN idle_timeout_minutes;
ALTER TABLE servers DROP COLUMN properties;
