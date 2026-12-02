-- +goose Up
-- config_changed_at: when this network's DESIRED Velocity config (auth mode,
-- per-node member composition, a member's port/name) last changed.
-- server_networks.created_at marks only when the network row was created —
-- it never moves again, so nothing in the schema records "when did the
-- config last change" for a network that has been live for weeks.
--
-- This is the one piece design spec §4.2a's derived "applied" model is
-- missing: "applied" = the desired config was last true at the proxy's own
-- last successful start (servers.last_active_at, already stemped). "Unapplied
-- changes" = config_changed_at > that proxy's last_active_at, computed
-- per-proxy (network-config-ownership task 7 addendum §5) since regions
-- restart independently. Without this column the panel cannot tell "a config
-- change is sitting unapplied on this proxy" from "everything is in sync" —
-- exactly the silent-lie state this arc exists to remove.
--
-- DEFAULT now(): a freshly created network (or an existing row backfilled by
-- this migration) reads as "just changed", which is correct in both cases —
-- a brand-new network's proxy has never started with today's composition,
-- and an existing row predates this column entirely, so "unknown" is more
-- honestly represented as "recent" than as some fabricated past instant.
ALTER TABLE server_networks ADD COLUMN config_changed_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE server_networks DROP COLUMN config_changed_at;
