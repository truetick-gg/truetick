-- +goose Up
-- The paid idle reaper (internal/api/idlereaper.go) counts a server's idle
-- days from the last time it ran or anyone asked it to:
--   last_stopped_at    — stamped by SetServerState on the way out of running
--                        (a stop, a crash, a node reboot, an empty wallet), so
--                        a server that ran for months and stopped yesterday
--                        is one day idle. last_active_at keeps its meaning
--                        (the last start that came up), which the panel shows
--                        as "Last started" and the free reaper counts from.
--   start_requested_at — stamped by StartServer on every Start of a server
--                        that isn't running, whether or not it comes up: an
--                        owner, or support for them, who asked for it has not
--                        abandoned it.
-- Expand-only, nullable: old code ignores both.
ALTER TABLE servers ADD COLUMN last_stopped_at TIMESTAMPTZ;
ALTER TABLE servers ADD COLUMN start_requested_at TIMESTAMPTZ;

-- Fill last_stopped_at for servers that stopped before this migration, from
-- their last state.hibernated event (server_events keeps 90 days, longer than
-- the reaper's 60): without it a server that ran for months and stopped in
-- the weeks before would count from its last start. A server with no such
-- event last stopped more than 90 days ago, so it stays NULL and counts from
-- its last start, which is older still. An event from a start that never came
-- up only makes the date later — toward keeping the server.
UPDATE servers s SET last_stopped_at = e.at
FROM (SELECT server_id, max(created_at) AS at FROM server_events
      WHERE kind = 'state.hibernated' GROUP BY server_id) e
WHERE e.server_id = s.id AND s.state <> 'running';

-- +goose Down
ALTER TABLE servers DROP COLUMN start_requested_at;
ALTER TABLE servers DROP COLUMN last_stopped_at;
