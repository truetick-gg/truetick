-- +goose Up
-- Public status page: owner opt-in to a shareable live TPS/uptime page at
-- truetick.gg/s/<public_slug>. Slug is NULL until first enabled (UNIQUE treats
-- NULLs as distinct, so unset servers don't collide). show_address gates whether
-- the connect address is exposed on the public page.
ALTER TABLE servers ADD COLUMN public_slug TEXT UNIQUE;
ALTER TABLE servers ADD COLUMN public_status_enabled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE servers ADD COLUMN public_show_address BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE servers DROP COLUMN public_show_address;
ALTER TABLE servers DROP COLUMN public_status_enabled;
ALTER TABLE servers DROP COLUMN public_slug;
