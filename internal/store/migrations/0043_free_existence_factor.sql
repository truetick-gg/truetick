-- +goose Up
-- free_existence_factor: operator-set multiplier (free-tier scale-up spec §3.1).
-- A node's free-server existence cap = wake slots (free_pool_cores budget)
-- × this factor. DEFAULT 1 = existence == wake concurrency (the pre-scale-up
-- model), so this migration is honestly inert until an operator raises it.
ALTER TABLE nodes ADD COLUMN free_existence_factor INT NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE nodes DROP COLUMN free_existence_factor;
