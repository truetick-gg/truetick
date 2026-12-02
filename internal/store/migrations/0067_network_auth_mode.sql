-- +goose Up
-- auth_mode: 'premium' (Mojang-authenticated, the default) | 'offline'.
-- Property of the NETWORK, not of a server: PaperMC requires the backend's
-- proxies.velocity.online-mode to MATCH the proxy's velocity.toml, so a
-- per-server switch can express a state that cannot work.
-- CHECK constraint: an invalid auth_mode in this column is not a single-row
-- error. Network renders read this value once and reject the entire
-- configuration if it's unknown, silently blocking EVERY member of the network
-- from booting until fixed. The constraint catches the error at write time instead.
ALTER TABLE server_networks ADD COLUMN auth_mode text NOT NULL DEFAULT 'premium' CHECK (auth_mode IN ('premium', 'offline'));

-- +goose Down
ALTER TABLE server_networks DROP COLUMN auth_mode;
