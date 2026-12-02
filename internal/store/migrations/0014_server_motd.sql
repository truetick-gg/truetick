-- +goose Up
-- In-game server description (MOTD): shown by the sleeping-server ping responder
-- and passed to the itzg container as the MOTD env. Empty = default.
ALTER TABLE servers ADD COLUMN motd TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE servers DROP COLUMN motd;
