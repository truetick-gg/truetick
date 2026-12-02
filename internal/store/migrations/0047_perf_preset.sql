-- +goose Up
-- perf_preset stamps the performance-preset version a server was born with
-- ('' = pre-preset/ineligible). Drives the seed-once config files AND the
-- USE_AIKAR_FLAGS env; '' keeps legacy servers' env unchanged so env-drift
-- never recreates their containers. Versioned TEXT (not bool) so a future
-- v2 needs no schema change. See docs/superpowers/specs/2026-07-11-perf-preset-v1-design.md.
ALTER TABLE servers ADD COLUMN perf_preset TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE servers DROP COLUMN perf_preset;
