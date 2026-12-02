-- +goose Up
-- NOTE: server_id/account_id are TEXT here, matching servers.id/accounts.id
-- (both TEXT, see 0001_servers.sql / 0002_billing.sql) — not uuid as an
-- earlier draft of this migration assumed.
create table discord_guild_servers (
    server_id          text primary key references servers(id) on delete cascade,
    guild_id           text not null,
    account_id         text not null references accounts(id) on delete cascade,
    bridge_channel_id  text,
    whitelist_role_ids jsonb not null default '[]',
    created_by         text not null,
    broken_at          timestamptz,
    created_at         timestamptz not null default now()
);
create index discord_guild_servers_guild_idx on discord_guild_servers (guild_id);

create table discord_guild_link_codes (
    code       text primary key,
    server_id  text not null references servers(id) on delete cascade,
    account_id text not null references accounts(id) on delete cascade,
    expires_at timestamptz not null,
    used_at    timestamptz
);

-- +goose Down
drop table discord_guild_link_codes;
drop table discord_guild_servers;
