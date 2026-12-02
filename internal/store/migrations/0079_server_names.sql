-- +goose Up
-- server_names: пространство имён серверов (ADR-0083). PK на имени делает
-- «одно имя — один сервер» структурным: primary-строка (= id сервера) и бронь
-- старого имени после ренейма живут под одним PK, и гонку «создание имени» vs
-- «уход с этого имени» решает база, а не проверка в коде.
CREATE TABLE server_names (
    name       TEXT PRIMARY KEY,
    server_id  TEXT NOT NULL REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('primary', 'hold')),
    expires_at TIMESTAMPTZ,
    CHECK ((kind = 'primary') = (expires_at IS NULL))
);
CREATE UNIQUE INDEX server_names_one_primary ON server_names (server_id) WHERE kind = 'primary';
CREATE INDEX server_names_hold_expiry ON server_names (expires_at) WHERE kind = 'hold';

INSERT INTO server_names (name, server_id, kind)
SELECT id, id, 'primary' FROM servers
ON CONFLICT (name) DO NOTHING;

-- renamed_at: последний ренейм (кулдаун владельца, ADR-0083). NULL = не переименовывался.
ALTER TABLE servers ADD COLUMN renamed_at TIMESTAMPTZ;

-- Ренейм меняет servers.id, и дочерние строки обязаны уехать вместе с ним в той
-- же транзакции. Имена — ровно прод-имена (\d servers, 2026-09-20), без IF EXISTS:
-- несовпадение должно уронить миграцию, а не оставить второй FK без каскада.
-- NOT VALID + VALIDATE здесь не помог бы: goose гоняет файл одной транзакцией.
ALTER TABLE backups DROP CONSTRAINT backups_server_id_fkey,
  ADD CONSTRAINT backups_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE discord_guild_link_codes DROP CONSTRAINT discord_guild_link_codes_server_id_fkey,
  ADD CONSTRAINT discord_guild_link_codes_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE discord_guild_servers DROP CONSTRAINT discord_guild_servers_server_id_fkey,
  ADD CONSTRAINT discord_guild_servers_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE server_databases DROP CONSTRAINT server_databases_server_id_fkey,
  ADD CONSTRAINT server_databases_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE server_domains DROP CONSTRAINT server_domains_server_id_fkey,
  ADD CONSTRAINT server_domains_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE server_members DROP CONSTRAINT server_members_server_id_fkey,
  ADD CONSTRAINT server_members_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE server_mods DROP CONSTRAINT server_mods_server_id_fkey,
  ADD CONSTRAINT server_mods_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE server_networks DROP CONSTRAINT server_networks_proxy_server_id_fkey,
  ADD CONSTRAINT server_networks_proxy_server_id_fkey FOREIGN KEY (proxy_server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE server_ports DROP CONSTRAINT server_ports_server_id_fkey,
  ADD CONSTRAINT server_ports_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE server_schedules DROP CONSTRAINT server_schedules_server_id_fkey,
  ADD CONSTRAINT server_schedules_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON UPDATE CASCADE ON DELETE CASCADE;

-- +goose Down
ALTER TABLE backups DROP CONSTRAINT backups_server_id_fkey,
  ADD CONSTRAINT backups_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE discord_guild_link_codes DROP CONSTRAINT discord_guild_link_codes_server_id_fkey,
  ADD CONSTRAINT discord_guild_link_codes_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE discord_guild_servers DROP CONSTRAINT discord_guild_servers_server_id_fkey,
  ADD CONSTRAINT discord_guild_servers_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE server_databases DROP CONSTRAINT server_databases_server_id_fkey,
  ADD CONSTRAINT server_databases_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE server_domains DROP CONSTRAINT server_domains_server_id_fkey,
  ADD CONSTRAINT server_domains_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE server_members DROP CONSTRAINT server_members_server_id_fkey,
  ADD CONSTRAINT server_members_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE server_mods DROP CONSTRAINT server_mods_server_id_fkey,
  ADD CONSTRAINT server_mods_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE server_networks DROP CONSTRAINT server_networks_proxy_server_id_fkey,
  ADD CONSTRAINT server_networks_proxy_server_id_fkey FOREIGN KEY (proxy_server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE server_ports DROP CONSTRAINT server_ports_server_id_fkey,
  ADD CONSTRAINT server_ports_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE server_schedules DROP CONSTRAINT server_schedules_server_id_fkey,
  ADD CONSTRAINT server_schedules_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
ALTER TABLE servers DROP COLUMN renamed_at;
DROP TABLE server_names;
