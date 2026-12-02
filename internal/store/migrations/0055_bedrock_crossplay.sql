-- +goose Up
-- bedrock_crossplay: single source of truth for the Geyser+Floodgate bundle.
-- Until now "enabled" was DERIVED from two modrinth server_mods rows, which was
-- only sound while the bundle installed through Modrinth. It never could:
-- Modrinth's floodgate project ships fabric/neoforge builds only (zero paper
-- builds in 70 versions since 2023) and every geyser paper build is
-- version_type=beta while itzg resolves release. The bundle now installs from
-- GeyserMC's own download service through itzg's PLUGINS env, which has no
-- server_mods rows to derive from — hence a real column. provision.BuildEnv
-- reads the same column the panel shows, so the flag cannot drift from what is
-- installed.
ALTER TABLE servers ADD COLUMN bedrock_crossplay BOOLEAN NOT NULL DEFAULT false;

-- Carry over anyone who has the old bundle: both rows present = it was on.
UPDATE servers s SET bedrock_crossplay = true
WHERE (
  SELECT count(DISTINCT m.project_id) FROM server_mods m
  WHERE m.server_id = s.id AND m.source = 'modrinth'
    AND m.project_id IN ('geyser', 'floodgate')
) = 2;

-- The old rows are dead weight now and would re-trigger the very Modrinth
-- resolution that broke the boot.
DELETE FROM server_mods WHERE source = 'modrinth' AND project_id IN ('geyser', 'floodgate');

-- Drop the bundle's leftover port where crossplay is off (a customer who
-- disabled crossplay by hand keeps an orphan 19132/udp that does nothing).
-- label='Bedrock' is what our bundle writes; the Ports UI preset a customer may
-- have added themselves is labelled 'Geyser' and must survive.
DELETE FROM server_ports p USING servers s
WHERE p.server_id = s.id
  AND s.bedrock_crossplay = false
  AND p.proto = 'udp' AND p.container_port = 19132 AND p.label = 'Bedrock';

-- +goose Down
-- Drops the flag only. It does NOT restore the server_mods rows or the
-- server_ports row the Up migration deleted — those are gone for good.
-- Acceptable under forward-only prod policy (docs/conventions/migrations.md):
-- this Down exists for local/dev rollback, not for undoing a prod deploy.
ALTER TABLE servers DROP COLUMN bedrock_crossplay;
