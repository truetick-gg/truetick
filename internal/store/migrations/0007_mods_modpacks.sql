-- +goose Up
ALTER TABLE servers ADD COLUMN modpack_platform TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN modpack_ref      TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN modpack_version  TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN install_error    TEXT NOT NULL DEFAULT '';
CREATE TABLE server_mods (
    server_id    TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    source       TEXT NOT NULL,
    project_id   TEXT NOT NULL,
    name         TEXT NOT NULL DEFAULT '',
    version_spec TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (server_id, source, project_id)
);

-- +goose Down
DROP TABLE server_mods;
ALTER TABLE servers DROP COLUMN install_error;
ALTER TABLE servers DROP COLUMN modpack_version;
ALTER TABLE servers DROP COLUMN modpack_ref;
ALTER TABLE servers DROP COLUMN modpack_platform;
