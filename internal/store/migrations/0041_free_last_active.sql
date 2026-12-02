-- +goose Up
-- Free-tier reap (public funnel spec, Task B5): marks that a HIBERNATED free
-- server has already received its "idle 27 days" warning email, so the daily
-- reaper never sends it twice for the same idle stretch.
--
-- No new "last active" column: servers.last_active_at already exists (0001)
-- and is bumped to now() by SetServerState whenever a server transitions to
-- "running" (registry.Cache.SetState -> store.SetServerState, called only
-- from the lifecycle controller on an actual successful start) -- that is
-- real play, not a guess, so Task B5 reuses it as-is (COALESCE with
-- created_at as the floor for a server that has never been woken).
ALTER TABLE servers ADD COLUMN reap_warned_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE servers DROP COLUMN reap_warned_at;
