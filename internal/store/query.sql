-- name: ListNodes :many
SELECT id, region, label, kind, endpoint, public_host, public_ip, state, created_at,
       provider, instance_id, role, cost_per_hour_micros, provisioned_at, cordoned_at,
       free_pool_cores, free_existence_factor
FROM nodes ORDER BY id;

-- name: GetNode :one
SELECT id, region, label, kind, endpoint, public_host, public_ip, state, created_at,
       provider, instance_id, role, cost_per_hour_micros, provisioned_at, cordoned_at,
       free_pool_cores, free_existence_factor
FROM nodes WHERE id = $1;

-- name: UpsertNode :exec
INSERT INTO nodes (id, region, label, kind, endpoint, public_host, public_ip, state,
                   provider, instance_id, role, cost_per_hour_micros, provisioned_at, cordoned_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
ON CONFLICT (id) DO UPDATE SET
  region = EXCLUDED.region, label = EXCLUDED.label, kind = EXCLUDED.kind,
  endpoint = EXCLUDED.endpoint, public_host = EXCLUDED.public_host,
  public_ip = EXCLUDED.public_ip, state = EXCLUDED.state,
  provider = EXCLUDED.provider, instance_id = EXCLUDED.instance_id, role = EXCLUDED.role,
  cost_per_hour_micros = EXCLUDED.cost_per_hour_micros,
  provisioned_at = EXCLUDED.provisioned_at, cordoned_at = EXCLUDED.cordoned_at;

-- name: SetNodeState :exec
UPDATE nodes SET state = $2 WHERE id = $1;

-- name: CreateServer :one
INSERT INTO servers (id, hostname, container, addr, state, account_id, ram_mb, type, version,
                     modpack_platform, modpack_ref, modpack_version, plan, motd, node_id, perf_preset,
                     hostname_aliases)
VALUES ($1, $2, $3, $4, $5, sqlc.arg(account_id), sqlc.arg(ram_mb), sqlc.arg(type), sqlc.arg(version),
        sqlc.arg(modpack_platform), sqlc.arg(modpack_ref), sqlc.arg(modpack_version), sqlc.arg(plan), sqlc.arg(motd),
        sqlc.arg(node_id), sqlc.arg(perf_preset), sqlc.arg(hostname_aliases))
RETURNING *;

-- name: UpdateServerHostname :one
UPDATE servers SET hostname = $2, hostname_aliases = $3, updated_at = now() WHERE id = $1 RETURNING *;

-- name: GetServer :one
SELECT * FROM servers WHERE id = $1;

-- name: GetServerByHostname :one
SELECT * FROM servers WHERE hostname = $1;

-- name: ListServers :many
SELECT * FROM servers ORDER BY created_at;

-- name: DeleteServer :execrows
DELETE FROM servers WHERE id = $1;

-- name: SetServerState :one
-- reap_warned_at is cleared on a running transition (mirrors last_active_at's
-- CASE): a server warned during one idle stretch that then wakes starts a
-- fresh idle episode, and must be re-warned if it goes idle 27+ days again
-- instead of being silently reaped with no warning (Task B5 review fix — the
-- marker used to persist forever across wakes).
-- last_stopped_at is stamped on the way out of running (state on the right
-- is the old value): the paid idle reaper counts from the last moment the
-- server ran, so a server that ran for months and stopped yesterday — a stop,
-- a crash, a node reboot, an empty wallet — is one day idle, not months
-- (idle-removal review, C1; migration 0089). last_active_at keeps meaning
-- "the last start that came up".
UPDATE servers
SET state = $2, updated_at = now(),
    last_active_at = CASE WHEN $2 = 'running' THEN now() ELSE last_active_at END,
    last_stopped_at = CASE WHEN state = 'running' AND $2 <> 'running' THEN now() ELSE last_stopped_at END,
    reap_warned_at = CASE WHEN $2 = 'running' THEN NULL ELSE reap_warned_at END,
    baked_at = COALESCE(baked_at, CASE WHEN $2 = 'running' THEN now() END)
WHERE id = $1
RETURNING *;

-- name: SetServerPlan :one
-- A plan change clears the idle warning: the free and paid reapers warn on
-- different days with different leads, and a warning one sent must never
-- license the other's removal (idle-removal review, M1).
UPDATE servers SET plan = sqlc.arg(plan), updated_at = now(), reap_warned_at = NULL
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetServerRam :one
UPDATE servers SET ram_mb = sqlc.arg(ram_mb), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetServerTypeVersion :one
UPDATE servers SET type = sqlc.arg(type), version = sqlc.arg(version), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetServerAlertWebhook :one
UPDATE servers SET alert_webhook_url = sqlc.arg(url), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetServerMotd :one
UPDATE servers SET motd = sqlc.arg(motd), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetServerSftp :one
UPDATE servers SET sftp_enabled = sqlc.arg(enabled), sftp_password_hash = sqlc.arg(password_hash), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetPublicStatus :one
UPDATE servers SET
  public_status_enabled = sqlc.arg(enabled),
  public_show_address = sqlc.arg(show_address),
  public_slug = NULLIF(sqlc.arg(slug), ''),
  updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetWakeOnJoin :one
UPDATE servers SET
  wake_on_join = sqlc.arg(enabled),
  updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetBedrockCrossplay :one
UPDATE servers SET
  bedrock_crossplay = sqlc.arg(enabled),
  updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: RequestBuildUpdate :one
UPDATE servers SET
  build_update_requested_at = now(),
  updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ClearBuildUpdate :one
UPDATE servers SET
  build_update_requested_at = NULL,
  updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: GetServerByPublicSlug :one
SELECT * FROM servers WHERE public_slug = sqlc.arg(slug);

-- name: SetServerProperties :one
UPDATE servers SET properties = sqlc.arg(properties), idle_timeout_minutes = sqlc.arg(idle_timeout_minutes), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: PatchServerProperties :one
-- Key-level patch of the editable properties: clear_keys leave the object,
-- set_props are written over it, every other key keeps the value the row has
-- when this UPDATE runs. A NULL idle_timeout_minutes keeps the stored timeout.
UPDATE servers SET
  properties = (properties - sqlc.arg(clear_keys)::text[]) || sqlc.arg(set_props)::jsonb,
  idle_timeout_minutes = COALESCE(sqlc.narg(idle_timeout_minutes)::int, idle_timeout_minutes),
  updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetQuotaExceeded :exec
UPDATE servers SET quota_exceeded = sqlc.arg(quota_exceeded), updated_at = now() WHERE id = $1;

-- name: SetServerDiskQuota :one
UPDATE servers SET disk_quota_mb = sqlc.arg(disk_quota_mb), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetServerDiskUsage :exec
UPDATE servers SET disk_usage_mb = sqlc.arg(disk_usage_mb) WHERE id = $1;

-- name: SetServerAddr :one
UPDATE servers SET addr = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- name: GetWallet :one
SELECT account_id, balance_micros FROM wallets WHERE account_id = $1;

-- name: CreditWallet :one
UPDATE wallets SET balance_micros = balance_micros + sqlc.arg(amount), updated_at = now()
WHERE account_id = sqlc.arg(account_id) RETURNING account_id, balance_micros;

-- name: DebitWallet :one
UPDATE wallets SET balance_micros = balance_micros - sqlc.arg(amount), updated_at = now()
WHERE account_id = sqlc.arg(account_id) RETURNING account_id, balance_micros;

-- name: AppendLedger :exec
-- list_amount is NULL for non-price kinds (topup, admin_adjust, refund,
-- signup_credit, referral_*, contribution_reward): omit the param and sqlc's
-- zero pgtype.Int8 writes NULL. Price-formula rows pass the list amount with
-- the same sign as amount.
INSERT INTO ledger (account_id, amount_micros, kind, server_id, note, list_amount_micros)
VALUES (sqlc.arg(account_id), sqlc.arg(amount), sqlc.arg(kind), sqlc.narg(server_id), sqlc.narg(note), sqlc.narg(list_amount));

-- name: UpsertAccrualDay :exec
-- One accrual row per (account, server, day). The note is the dedup key
-- "accrual-day:<serverID>:<YYYY-MM-DD>"; on conflict accumulate BOTH the
-- (negative) charged amount and the (negative) list amount and bump ts.
-- A row that accumulated before migration 0073 has list_amount_micros NULL;
-- it seeds its list side from amount_micros, NOT from 0 — no discount existed
-- before 0073, so whatever such a row charged WAS the list price. Seeding
-- from 0 would leave the day captioned with a list smaller than the amount
-- actually paid, i.e. a made-up number in front of a non-partner (rule 5).
INSERT INTO ledger (account_id, amount_micros, kind, server_id, note, list_amount_micros)
VALUES (sqlc.arg(account_id), sqlc.arg(amount), 'accrual', sqlc.narg(server_id), sqlc.arg(note), sqlc.narg(list_amount))
ON CONFLICT (account_id, server_id, note) WHERE kind = 'accrual'
DO UPDATE SET amount_micros = ledger.amount_micros + EXCLUDED.amount_micros,
              list_amount_micros = COALESCE(ledger.list_amount_micros, ledger.amount_micros) + EXCLUDED.list_amount_micros,
              ts = now();

-- name: InsertWebhookEvent :execrows
INSERT INTO webhook_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: WebhookEventExists :one
SELECT EXISTS(SELECT 1 FROM webhook_events WHERE event_id = $1);

-- name: ListLedger :many
SELECT id, account_id, ts, amount_micros, kind, server_id, note, list_amount_micros
FROM ledger WHERE account_id = $1 ORDER BY id DESC LIMIT $2;

-- name: ListRunningServers :many
SELECT * FROM servers WHERE state = 'running';

-- name: InsertAccount :exec
INSERT INTO accounts (id, name, referral_source) VALUES ($1, $2, sqlc.narg(referral_source));

-- name: GetPromoForUpdate :one
SELECT code, amount_micros, source, max_uses, expires_at FROM promo_codes
WHERE code = $1 AND (expires_at IS NULL OR expires_at > now()) AND disabled_at IS NULL
FOR UPDATE;

-- name: DisablePromo :execrows
UPDATE promo_codes SET disabled_at = now() WHERE code = $1 AND disabled_at IS NULL;

-- name: PromoExists :one
SELECT EXISTS(SELECT 1 FROM promo_codes WHERE code = $1);

-- name: DeletePromoIfUnused :execrows
DELETE FROM promo_codes pc WHERE pc.code = $1
  AND NOT EXISTS (SELECT 1 FROM promo_redemptions pr WHERE pr.code = pc.code);

-- name: CountPromoRedemptions :one
SELECT COUNT(*) FROM promo_redemptions WHERE code = $1;

-- name: InsertPromoRedemption :execrows
INSERT INTO promo_redemptions (code, account_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: SetReferralIfEmpty :exec
UPDATE accounts SET referral_source = $2 WHERE id = $1 AND referral_source IS NULL;

-- name: InsertPromo :exec
INSERT INTO promo_codes (code, amount_micros, source, max_uses, expires_at)
VALUES ($1, $2, $3, $4, sqlc.narg(expires_at));

-- name: ListPromosWithUsage :many
SELECT pc.code, pc.amount_micros, pc.source, pc.max_uses, pc.expires_at, pc.created_at, pc.disabled_at,
       COUNT(pr.account_id) AS used
FROM promo_codes pc
LEFT JOIN promo_redemptions pr ON pr.code = pc.code
GROUP BY pc.code
ORDER BY pc.created_at DESC;

-- name: InsertWalletRow :exec
INSERT INTO wallets (account_id, balance_micros) VALUES ($1, 0);

-- name: InsertUser :exec
INSERT INTO users (id, email, password_hash, account_id) VALUES ($1, $2, $3, $4);

-- name: GetUserByEmail :one
-- Case-insensitive by identity (migration 0059): callers pass an address already
-- canonicalized by canonicalEmail, and lower(email) matches rows that predate
-- the backfill as well. Index-backed by users_email_lower_key.
SELECT id, email, password_hash, account_id, role, email_verified, last_login_at FROM users WHERE lower(email) = $1;

-- name: EmailVerified :one
SELECT email_verified FROM users WHERE account_id = $1;

-- name: AccountMaxRam :one
SELECT max_ram_mb FROM accounts WHERE id = $1;

-- name: SetAccountMaxRam :exec
UPDATE accounts SET max_ram_mb = sqlc.arg(max_ram_mb) WHERE id = sqlc.arg(id);

-- name: SpendCap :one
SELECT spend_cap_micros FROM accounts WHERE id = $1;

-- name: SetSpendCap :exec
UPDATE accounts SET spend_cap_micros = sqlc.arg(spend_cap_micros) WHERE id = sqlc.arg(id);

-- name: AccountSecurity :one
-- Role + session epoch for the panel to re-validate a signed cookie on sensitive
-- ops: epoch (session_version, a monotonic counter) increments on every password
-- change, so a cookie minted before the change is rejected with no granularity gap;
-- role is re-read so a demoted admin loses the UI immediately rather than after the
-- 24h cookie TTL.
SELECT role, session_version::bigint AS session_epoch
FROM users WHERE account_id = $1;

-- name: GetUserByAccount :one
SELECT id, email, password_hash, account_id, role, email_verified, last_login_at FROM users WHERE account_id = $1;

-- name: TouchUserLogin :exec
-- Stamps last_login_at on a successful login (rebalance's "owner recently
-- active" signal). Callers must only invoke this after password verification
-- succeeds — a failed login must never look like owner activity.
UPDATE users SET last_login_at = now() WHERE id = $1;

-- name: UpdateUserPassword :exec
-- Increment session_version (the session epoch) so it STRICTLY advances on every
-- password change with no granularity gap: every cookie minted before this change
-- is now stale and the panel will force a re-login. password_changed_at is also
-- refreshed for audit / "last changed" display.
UPDATE users SET password_hash = $1, password_changed_at = now(),
    session_version = session_version + 1 WHERE account_id = $2;

-- name: SetVerifyToken :exec
UPDATE users SET email_verify_token = sqlc.arg(token), email_verify_sent_at = now()
WHERE lower(email) = sqlc.arg(email);

-- name: VerifyEmailByToken :one
UPDATE users SET email_verified = true, email_verify_token = NULL
WHERE email_verify_token = sqlc.arg(token)
  AND email_verify_sent_at > now() - interval '24 hours'
RETURNING id, account_id, email, role;

-- name: ListServersByAccount :many
SELECT * FROM servers WHERE account_id = $1;

-- name: CountServersByAccount :one
SELECT count(*) FROM servers WHERE account_id = $1;

-- name: AccountMaxServers :one
-- Per-account override of dataPlane.maxServersPerAccount (ADR-0020); 0 = no
-- override, fall back to the config default. A network spanning two regions
-- eats 4 of the global 5 slots, and this lets one account's cap rise without
-- weakening the anti-abuse default for every other account.
SELECT max_servers FROM accounts WHERE id = $1;

-- name: SetAccountMaxServers :exec
-- Writer for AccountMaxServers above (final review #3, 2026-08-16): mirrors
-- SetAccountMaxRam. 0 clears the override.
UPDATE accounts SET max_servers = sqlc.arg(max_servers) WHERE id = sqlc.arg(id);

-- name: WalletPositive :one
SELECT (balance_micros > 0)::bool AS positive FROM wallets WHERE account_id = $1;

-- name: InsertBackup :exec
INSERT INTO backups (id, server_id, created_at, size_bytes, path, kind, reason, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: ListExpiredSnapshots :many
-- Snapshots taken before an operation (kind preop) whose TTL has run out, the
-- oldest first — the TTL janitor's work list (ADR-0102 §5). A preop row
-- recorded before snapshots carried expires_at (B1–B4) is dated from its
-- creation: created_before is now less the TTL (backup.PreopTTL, the one
-- constant), so none is immortal. A pinned one (B9, Keep) is never listed.
SELECT * FROM backups
WHERE kind = 'preop' AND pinned_at IS NULL
  AND ((expires_at IS NOT NULL AND expires_at <= sqlc.arg(now)::timestamptz)
    OR (expires_at IS NULL AND created_at <= sqlc.arg(created_before)::timestamptz))
ORDER BY created_at
LIMIT 500;

-- name: ListBackups :many
SELECT * FROM backups WHERE server_id = $1 ORDER BY created_at DESC;

-- name: GetBackup :one
SELECT * FROM backups WHERE id = $1;

-- name: DeleteBackupRow :exec
DELETE FROM backups WHERE id = $1;

-- name: SetBackupPinned :execrows
-- Keep (R-N4 B9, ADR-0102 §4): pinned_at is when the owner kept the backup,
-- NULL once unkept. Scoped by server: a stale or foreign id changes nothing.
UPDATE backups SET pinned_at = sqlc.narg(pinned_at)
WHERE id = sqlc.arg(id) AND server_id = sqlc.arg(server_id);

-- name: ListServerMods :many
SELECT * FROM server_mods WHERE server_id = $1 ORDER BY source, project_id;

-- name: ListAllServerMods :many
SELECT * FROM server_mods ORDER BY server_id, source, project_id;

-- name: UpsertServerMod :exec
-- Вердикт НЕ трогается при обычном upsert: его пишет SetServerModInstallState.
-- Исключение — повторное добавление той же записи: имя/версия обновились,
-- значит прежний вердикт мог относиться к другому version_spec, поэтому он
-- сбрасывается вместе с ними.
INSERT INTO server_mods (server_id, source, project_id, name, version_spec, version_label)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (server_id, source, project_id)
DO UPDATE SET name = EXCLUDED.name,
              version_spec = EXCLUDED.version_spec,
              version_label = EXCLUDED.version_label,
              install_state = '',
              checked_at = NULL;

-- name: SetServerModInstallState :one
-- checked_at is ALWAYS stamped, unconditionally (review round 3): the column
-- means "when we last checked", not "when the verdict last changed" — a row
-- re-confirmed hourly for a month that never actually changed must not lie
-- to a customer that it was "checked a month ago". A prior version filtered
-- this UPDATE on "install_state IS DISTINCT FROM $4" specifically to skip
-- the write (and checked_at) on a no-op re-confirm, which made the column
-- false for exactly the common case.
--
-- The FOR UPDATE CTE returns the row's PRE-IMAGE install_state atomically
-- with the write, so the caller (internal/modcheck) computes "changed" from
-- the database's own true prior value, never from a possibly-stale
-- in-memory snapshot. This is also what keeps two overlapping sweeps (the
-- hourly Sweep and a version-change-triggered SweepServer) computing the
-- same new verdict for one row from both reporting it as "changed": Postgres
-- serializes the two writers on the row lock, and the second writer's
-- returned prev IS the first writer's already-committed new value, so its
-- own change check (prev == new) comes out false (review round 1, I1 — same
-- guarantee, now delivered by the lock instead of a rows-affected count).
--
-- Returns no rows when the mod row no longer exists (deleted concurrently);
-- callers treat that as "gone, skip" rather than an error.
WITH prev AS (
    SELECT install_state FROM server_mods
    WHERE server_id = $1 AND source = $2 AND project_id = $3 FOR UPDATE
)
UPDATE server_mods s SET install_state = $4, checked_at = now()
FROM prev
WHERE s.server_id = $1 AND s.source = $2 AND s.project_id = $3
RETURNING prev.install_state;

-- name: SetServerModInstallStateForSpec :one
-- SetServerModInstallState, but only while the row still carries the
-- version_spec the verdict was earned for. The revalidator checks a pin from a
-- snapshot and writes up to a sweep later; if the owner re-pinned in between
-- (AddServerMod has already stamped the new pin ok), the old pin's verdict
-- must not land on the new pin. No rows = the row is gone or was re-pinned:
-- the caller skips it, exactly as for a deleted row.
WITH prev AS (
    SELECT install_state FROM server_mods
    WHERE server_id = $1 AND source = $2 AND project_id = $3 AND version_spec = $5 FOR UPDATE
)
UPDATE server_mods s SET install_state = $4, checked_at = now()
FROM prev
WHERE s.server_id = $1 AND s.source = $2 AND s.project_id = $3 AND s.version_spec = $5
RETURNING prev.install_state;

-- name: InvalidateServerModVerdicts :execrows
UPDATE server_mods SET install_state = '', checked_at = NULL
WHERE server_id = $1;

-- name: ListServerModsForCheck :many
-- Обход ревалидатора: самые давно проверенные первыми, непроверенные (NULL)
-- впереди всех. Uploads исключены — у них нет каталожной идентичности.
SELECT * FROM server_mods
WHERE source <> 'upload'
ORDER BY checked_at ASC NULLS FIRST
LIMIT sqlc.arg(row_limit)::int;

-- name: DeleteServerMod :execrows
DELETE FROM server_mods WHERE server_id = $1 AND source = $2 AND project_id = $3;

-- name: PopularModProjects :many
-- Catalog projects installed on at least $1 DISTINCT servers. Backs the
-- "used on other servers here" badge, which crosses the wire as a bool: the
-- count itself would leak fleet size to anyone with a panel login, and at our
-- size a number reads weaker than no claim.
-- source='modrinth' only: an 'upload' project_id is a filename ("plugins/x.jar"),
-- not a catalog identity, so it can never match a search hit.
-- count(DISTINCT server_id) rather than count(*) is defensive — today the PK
-- (server_id, source, project_id) already makes them equal.
SELECT project_id FROM server_mods
WHERE source = 'modrinth'
GROUP BY project_id
HAVING count(DISTINCT server_id) >= sqlc.arg(min_servers)::bigint;

-- name: ListServerPorts :many
SELECT server_id, slot, proto, container_port, label
FROM server_ports WHERE server_id = $1 ORDER BY slot;

-- name: ListAllServerPorts :many
SELECT server_id, slot, proto, container_port, label
FROM server_ports ORDER BY server_id, slot;

-- name: AddServerPort :exec
INSERT INTO server_ports (server_id, slot, proto, container_port, label)
VALUES ($1, $2, $3, $4, $5);

-- name: DeleteServerPort :execrows
DELETE FROM server_ports WHERE server_id = $1 AND slot = $2;

-- name: CountServerPorts :one
SELECT count(*) FROM server_ports WHERE server_id = $1;

-- name: SetServerInstallError :exec
UPDATE servers SET install_error = sqlc.arg(install_error), updated_at = now() WHERE id = $1;

-- name: SetServerStartError :exec
UPDATE servers SET start_error = sqlc.arg(start_error), updated_at = now() WHERE id = $1;

-- name: CountUsers :one
SELECT count(*) FROM users;

-- name: CountUsersSince :one
SELECT count(*) FROM users WHERE created_at >= now() - make_interval(days => sqlc.arg(days)::int);

-- name: SumLedgerKindSince :one
SELECT COALESCE(sum(amount_micros), 0)::bigint FROM ledger
WHERE kind = sqlc.arg(kind) AND ts >= now() - make_interval(days => sqlc.arg(days)::int);

-- name: SumPaddleTopupsSince :one
-- Net REAL money: paddle-noted topups plus refunds (negative). Promo credits
-- share kind='topup' and are excluded by note prefix (see AnalyticsRevenueByDay).
-- SUM total, not a chart -- rolling last-N-days cut is intentional (see
-- AnalyticsRevenueByDay for the calendar-aligned chart-series siblings).
SELECT COALESCE(sum(amount_micros), 0)::bigint FROM ledger
WHERE ts >= now() - make_interval(days => sqlc.arg(days)::int)
  AND ((kind = 'topup' AND note LIKE 'paddle:%') OR kind = 'refund');

-- name: AdminListAccounts :many
SELECT a.id, COALESCE(u.email, '') AS email, COALESCE(w.balance_micros, 0)::bigint AS balance_micros,
       count(s.id) AS servers_count, a.created_at, COALESCE(u.email_verified, false) AS email_verified,
       a.frozen_at, a.frozen_reason
FROM accounts a
LEFT JOIN users u   ON u.account_id = a.id
LEFT JOIN wallets w ON w.account_id = a.id
LEFT JOIN servers s ON s.account_id = a.id
GROUP BY a.id, u.email, w.balance_micros, a.created_at, u.email_verified, a.frozen_at, a.frozen_reason
ORDER BY a.created_at DESC;

-- name: SetAccountFrozen :exec
UPDATE accounts SET frozen_at = CASE WHEN sqlc.arg(frozen)::bool THEN now() ELSE NULL END,
                    frozen_reason = CASE WHEN sqlc.arg(frozen)::bool THEN sqlc.arg(reason)::text ELSE '' END
WHERE id = sqlc.arg(id);

-- name: AccountFrozen :one
SELECT frozen_at, frozen_reason FROM accounts WHERE id = $1;

-- name: ListUserEmails :many
SELECT account_id, email FROM users;

-- name: CreateDiscordLinkCode :exec
INSERT INTO discord_link_codes (code, account_id, expires_at)
VALUES (sqlc.arg(code), sqlc.arg(account_id), sqlc.arg(expires_at));

-- name: RedeemDiscordLinkCode :one
WITH c AS (
  UPDATE discord_link_codes SET used_at = now()
  WHERE code = sqlc.arg(code) AND used_at IS NULL AND expires_at > now()
  RETURNING account_id
)
INSERT INTO discord_links (discord_user_id, account_id)
SELECT sqlc.arg(discord_user_id), account_id FROM c
ON CONFLICT (discord_user_id) DO UPDATE SET account_id = EXCLUDED.account_id
RETURNING account_id;

-- name: ResolveDiscordAccount :one
SELECT account_id FROM discord_links WHERE discord_user_id = sqlc.arg(discord_user_id);

-- name: GetDiscordLinkByAccount :one
SELECT discord_user_id, created_at FROM discord_links WHERE account_id = sqlc.arg(account_id);

-- name: DeleteDiscordLink :execrows
DELETE FROM discord_links WHERE account_id = sqlc.arg(account_id);

-- name: DeleteExpiredLinkCodes :exec
DELETE FROM discord_link_codes WHERE expires_at < now();

-- name: InsertNotification :exec
INSERT INTO notifications (account_id, kind, server_id, payload, dedup_key)
VALUES (sqlc.arg(account_id), sqlc.arg(kind), sqlc.narg(server_id), sqlc.arg(payload), sqlc.narg(dedup_key))
ON CONFLICT (dedup_key) WHERE dedup_key IS NOT NULL DO NOTHING;

-- name: ListPendingNotifications :many
-- The bot's queue: a linked account's undelivered rows, except the Terms §8
-- notice, which only the email worker sends and marks (cmd/controlplane
-- notify.go) — left in, a mailing would fill the bot's window and hold up
-- every other DM until the emails drain.
SELECT n.id, n.account_id, n.kind, COALESCE(n.server_id, '') AS server_id,
       n.payload, n.created_at, d.discord_user_id
FROM notifications n
JOIN discord_links d ON d.account_id = n.account_id
WHERE n.delivered_at IS NULL AND n.kind <> 'terms_change'
ORDER BY n.id
LIMIT sqlc.arg(lim);

-- name: ListPendingDeliveries :many
-- ALL undelivered rows (linked or not), joined to the account's email and
-- LEFT-joined to the Discord link (empty discord_user_id when unlinked).
SELECT n.id, n.account_id, n.kind, COALESCE(n.server_id, '') AS server_id,
       n.payload, u.email, COALESCE(d.discord_user_id, '') AS discord_user_id
FROM notifications n
JOIN users u ON u.account_id = n.account_id
LEFT JOIN discord_links d ON d.account_id = n.account_id
WHERE n.delivered_at IS NULL
ORDER BY n.id
LIMIT sqlc.arg(lim);

-- name: MarkNotificationsDelivered :exec
UPDATE notifications SET delivered_at = now() WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: ListVerifiedServerOwnersForNotice :many
-- Every user with a verified email whose own account has a server, with that
-- account: the recipients of the Terms §8 notice (announce-terms) for a change
-- about servers — nobody without one is affected. The email notifier
-- addresses a row to the user whose account it names.
SELECT u.id, u.email, u.account_id FROM users u
WHERE u.email_verified AND EXISTS (SELECT 1 FROM servers s WHERE s.account_id = u.account_id)
ORDER BY u.id;

-- name: ListNotificationDedupKeysWithPrefix :many
-- The dedup keys of outbox rows that start with a prefix: which users a
-- notice was already queued for (announce-terms), so a rerun says what it
-- added and what was there.
SELECT dedup_key::text FROM notifications WHERE starts_with(dedup_key, sqlc.arg(prefix)::text);

-- name: DeleteOldNotifications :exec
DELETE FROM notifications WHERE created_at < now() - make_interval(days => sqlc.arg(days)::int);

-- ---- subusers: account_members (ADR-0025) ----

-- name: AddMember :exec
INSERT INTO account_members (account_id, user_id, role) VALUES ($1, $2, $3)
ON CONFLICT (account_id, user_id) DO UPDATE SET role = EXCLUDED.role;

-- name: GetMembership :one
SELECT role FROM account_members WHERE account_id = $1 AND user_id = $2;

-- name: ListMembersByAccount :many
SELECT m.user_id, u.email, m.role, m.created_at
FROM account_members m JOIN users u ON u.id = m.user_id
WHERE m.account_id = $1 ORDER BY m.created_at;

-- name: ListAccountsByUser :many
SELECT m.account_id, a.name, m.role
FROM account_members m JOIN accounts a ON a.id = m.account_id
WHERE m.user_id = $1 ORDER BY m.created_at;

-- RETURNING the removed role: the audit row is written only when a row was
-- actually deleted, so two owners removing the same person at once leave one
-- "removed" row, not two.
-- name: RemoveMember :one
DELETE FROM account_members WHERE account_id = $1 AND user_id = $2
RETURNING role;

-- RETURNING the role the row had before this UPDATE, read in the same
-- statement as the write — a separate read could see a member who was removed
-- before the UPDATE ran. FOR UPDATE in the subquery: a plain self-join keeps
-- its original snapshot, so when two owners change the same role at once the
-- second would record a stale "from" role; the locking read waits and sees
-- the latest.
-- name: SetMemberRole :one
UPDATE account_members m SET role = $3
FROM (SELECT cur.account_id, cur.user_id, cur.role FROM account_members cur
      WHERE cur.account_id = $1 AND cur.user_id = $2 FOR UPDATE) old
WHERE m.account_id = old.account_id AND m.user_id = old.user_id
RETURNING old.role AS old_role;

-- name: CountOwners :one
SELECT count(*) FROM account_members WHERE account_id = $1 AND role = 'owner';

-- name: CountMembersByAccount :one
SELECT count(*) FROM account_members WHERE account_id = $1;

-- ---- account-level audit (membership changes) ----

-- name: InsertAccountAudit :exec
INSERT INTO account_audit (id, account_id, actor_user_id, actor_kind, action, target_user_id, detail)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- Emails are joined here, not stored: an anonymized user reads as their
-- anonymized address, a deleted one as an empty string.
-- name: ListAccountAudit :many
SELECT a.id, a.account_id, a.actor_user_id, COALESCE(au.email, '')::text AS actor_email,
       a.actor_kind, a.action, a.target_user_id, COALESCE(tu.email, '')::text AS target_email,
       a.detail, a.created_at
FROM account_audit a
LEFT JOIN users au ON au.id = a.actor_user_id
LEFT JOIN users tu ON tu.id = a.target_user_id
WHERE a.account_id = $1
ORDER BY a.created_at DESC, a.id
LIMIT $2;

-- ---- subusers: account_invites ----

-- name: InsertInvite :exec
INSERT INTO account_invites (token, account_id, email, role, invited_by, scoped_server_ids)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetInvite :one
SELECT token, account_id, email, role, invited_by, created_at, accepted_at, scoped_server_ids
FROM account_invites WHERE token = $1;

-- name: ListInvitesByAccount :many
SELECT token, email, role, created_at, accepted_at, scoped_server_ids
FROM account_invites WHERE account_id = $1 AND accepted_at IS NULL ORDER BY created_at;

-- name: MarkInviteAccepted :exec
UPDATE account_invites SET accepted_at = now() WHERE token = $1 AND accepted_at IS NULL;

-- name: RevokeInvite :exec
DELETE FROM account_invites WHERE token = $1;

-- ---- per-server member scope (ADR-0077) ----

-- name: ServerMemberExists :one
SELECT EXISTS(SELECT 1 FROM server_members WHERE server_id = $1 AND user_id = $2);

-- name: ListServerIDsForMember :many
SELECT server_id FROM server_members
WHERE account_id = $1 AND user_id = $2 ORDER BY server_id;

-- name: ListServerScopesByAccount :many
SELECT user_id, server_id FROM server_members
WHERE account_id = $1 ORDER BY user_id, server_id;

-- name: AddServerMember :exec
INSERT INTO server_members (server_id, account_id, user_id) VALUES ($1, $2, $3)
ON CONFLICT (server_id, user_id) DO NOTHING;

-- name: DeleteServerMembersForUser :exec
DELETE FROM server_members WHERE account_id = $1 AND user_id = $2;

-- ---- subusers: by-user lookups ----

-- name: GetUserByID :one
SELECT id, email, password_hash, account_id, role, email_verified FROM users WHERE id = $1;

-- name: UserSecurity :one
-- Per-user role + session epoch keyed by user_id (subusers: AccountSecurity assumed
-- one user per account). Used by the panel's per-user cookie revalidation.
SELECT role, session_version::bigint AS session_epoch FROM users WHERE id = $1;

-- name: UserEmailVerified :one
-- Per-user live verification flag (EmailVerified above is keyed by account and
-- reads the account's user; this one is the acting user's own).
SELECT email_verified FROM users WHERE id = $1;

-- ---- api_keys ----

-- name: InsertApiKey :exec
INSERT INTO api_keys (id, account_id, name, prefix, key_hash, scopes)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetApiKeyByHash :one
SELECT account_id, scopes FROM api_keys
WHERE key_hash = $1 AND revoked_at IS NULL;

-- name: TouchApiKey :exec
UPDATE api_keys SET last_used_at = now() WHERE key_hash = $1;

-- name: ListApiKeysByAccount :many
SELECT id, name, prefix, scopes, created_at, last_used_at, revoked_at
FROM api_keys WHERE account_id = $1 ORDER BY created_at DESC;

-- name: RevokeApiKey :execrows
UPDATE api_keys SET revoked_at = now()
WHERE id = $1 AND account_id = $2 AND revoked_at IS NULL;
-- ---- server_schedules ----

-- name: CreateSchedule :one
INSERT INTO server_schedules (id, server_id, kind, cron_expr, command, enabled, next_run_at)
VALUES (sqlc.arg(id), sqlc.arg(server_id), sqlc.arg(kind), sqlc.arg(cron_expr), sqlc.arg(command), sqlc.arg(enabled), sqlc.arg(next_run_at))
RETURNING *;

-- name: ListSchedulesByServer :many
SELECT * FROM server_schedules WHERE server_id = sqlc.arg(server_id) ORDER BY created_at;

-- name: GetSchedule :one
SELECT * FROM server_schedules WHERE id = sqlc.arg(id);

-- name: DeleteSchedule :exec
DELETE FROM server_schedules WHERE id = sqlc.arg(id);

-- name: SetScheduleEnabled :one
UPDATE server_schedules SET enabled = sqlc.arg(enabled), next_run_at = sqlc.arg(next_run_at)
WHERE id = sqlc.arg(id) RETURNING *;

-- name: ListDueSchedules :many
SELECT * FROM server_schedules WHERE enabled = true AND next_run_at <= sqlc.arg(now) ORDER BY next_run_at;

-- name: RecordScheduleRun :exec
UPDATE server_schedules
SET last_run_at = sqlc.arg(last_run_at), last_status = sqlc.arg(last_status),
    last_error = sqlc.arg(last_error), next_run_at = sqlc.arg(next_run_at)
WHERE id = sqlc.arg(id);

-- ---- server_databases ----

-- name: CreateServerDatabase :one
INSERT INTO server_databases (server_id, db_name, db_user, db_password, host, port)
VALUES (sqlc.arg(server_id), sqlc.arg(db_name), sqlc.arg(db_user), sqlc.arg(db_password), sqlc.arg(host), sqlc.arg(port))
RETURNING *;

-- name: GetServerDatabase :one
SELECT * FROM server_databases WHERE server_id = sqlc.arg(server_id);

-- name: DeleteServerDatabase :exec
DELETE FROM server_databases WHERE server_id = sqlc.arg(server_id);

-- name: SetServerDatabasePassword :one
UPDATE server_databases SET db_password = sqlc.arg(db_password)
WHERE server_id = sqlc.arg(server_id)
RETURNING *;

-- ---- server_audit ----

-- name: InsertAudit :exec
INSERT INTO server_audit (id, server_id, account_id, user_id, action, detail, actor_kind)
VALUES (sqlc.arg(id), sqlc.arg(server_id), sqlc.arg(account_id), sqlc.arg(user_id), sqlc.arg(action), sqlc.arg(detail), sqlc.arg(actor_kind));

-- name: ListAudit :many
SELECT * FROM server_audit WHERE server_id = sqlc.arg(server_id) ORDER BY created_at DESC LIMIT sqlc.arg(lim);

-- ListAuditSince is ListAudit bounded to one server's life and one account —
-- the owner's read. A server's id is its name, freed when it is deleted, and
-- its rows outlive it (no FK since 0045): the next server made under the name
-- must not read them, nor may the account a server was moved to read the rows
-- written while it was another account's. Every writer stamps the server's
-- own account.
-- name: ListAuditSince :many
SELECT * FROM server_audit WHERE server_id = sqlc.arg(server_id) AND account_id = sqlc.arg(account_id) AND created_at >= sqlc.arg(since) ORDER BY created_at DESC LIMIT sqlc.arg(lim);

-- ---- node_join_tokens ----

-- name: IssueJoinToken :exec
INSERT INTO node_join_tokens (token_hash, node_id, expires_at)
VALUES ($1, $2, $3);

-- name: ConsumeJoinToken :one
UPDATE node_join_tokens
SET used_at = now()
WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now()
RETURNING node_id;

-- ---- drain / rehome ----

-- name: SetServerNode :exec
UPDATE servers SET node_id = $2, updated_at = now() WHERE id = $1;

-- name: ListServersByNode :many
SELECT * FROM servers WHERE node_id = $1 ORDER BY id;

-- ---- fleet_events ----

-- name: InsertFleetEvent :one
INSERT INTO fleet_events (node_id, provider, region, role, action, cost_per_hour_micros, started_at, note)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id;

-- name: EndFleetEvent :exec
UPDATE fleet_events SET ended_at = $2, cost_micros = $3 WHERE id = $1;

-- name: ListFleetEvents :many
SELECT id, node_id, provider, region, role, action, cost_per_hour_micros,
       started_at, ended_at, cost_micros, note, created_at
FROM fleet_events ORDER BY id DESC LIMIT $1;

-- ---- device_codes (CLI device-flow login, ADR-0034) ----

-- name: InsertDeviceCode :exec
INSERT INTO device_codes (device_code, user_code, expires_at)
VALUES ($1, $2, $3);

-- name: DeviceCodePendingExists :one
-- CLI grants only (client_id IS NULL): an app code must never reach the ttk_ mint.
SELECT EXISTS(SELECT 1 FROM device_codes WHERE user_code = $1 AND client_id IS NULL AND status = 'pending' AND expires_at > now());

-- name: ApproveDeviceCode :execrows
UPDATE device_codes
SET account_id = $2, secret = $3, status = 'approved'
WHERE user_code = $1 AND client_id IS NULL AND status = 'pending' AND expires_at > now();

-- name: ConsumeDeviceCode :one
-- Atomically claim an approved grant. The status flip from 'approved' IS the
-- single-use guard: only the first call matches status='approved' (a concurrent/
-- repeat call matches 0 rows -> pgx.ErrNoRows). Standard UPDATE...RETURNING yields
-- the secret; the store nulls it immediately after the claim via
-- ClearDeviceCodeSecret (shrinks at-rest plaintext exposure), so the 10-min expiry
-- sweep is now only a fallback for codes that were never consumed.
UPDATE device_codes
SET status = 'consumed'
WHERE device_code = $1 AND status = 'approved' AND expires_at > now()
RETURNING secret;

-- name: ClearDeviceCodeSecret :exec
UPDATE device_codes SET secret = NULL WHERE device_code = $1;

-- name: GetDeviceCodeStatus :one
SELECT status, (expires_at > now()) AS live FROM device_codes WHERE device_code = $1;

-- name: DeleteExpiredDeviceCodes :exec
DELETE FROM device_codes WHERE expires_at < now();

-- ---- app sign-in (ADR-0084) ----

-- name: GetAppClient :one
SELECT client_id, name, allowed_scopes, homepage_url, disabled FROM app_clients WHERE client_id = $1;

-- name: InsertAppDeviceCode :exec
INSERT INTO device_codes (device_code, user_code, expires_at, client_id, scope)
VALUES ($1, $2, $3, $4, $5);

-- name: GetPendingDeviceGrant :one
SELECT d.client_id, d.scope, c.name AS client_name, c.homepage_url
FROM device_codes d LEFT JOIN app_clients c ON c.client_id = d.client_id
WHERE d.user_code = $1 AND d.status = 'pending' AND d.expires_at > now();

-- name: LockPendingAppGrant :one
SELECT d.client_id, d.scope, c.allowed_scopes, c.disabled
FROM device_codes d JOIN app_clients c ON c.client_id = d.client_id
WHERE d.user_code = $1 AND d.status = 'pending' AND d.expires_at > now()
FOR UPDATE OF d;

-- name: InsertAppToken :exec
INSERT INTO app_tokens (id, user_id, client_id, prefix, token_hash, scopes)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: MarkAppGrantApproved :execrows
UPDATE device_codes SET user_id = $2, secret = $3, status = 'approved'
WHERE user_code = $1 AND client_id IS NOT NULL AND status = 'pending' AND expires_at > now();

-- name: DenyAppDeviceCode :execrows
UPDATE device_codes SET status = 'denied'
WHERE user_code = $1 AND client_id IS NOT NULL AND status = 'pending' AND expires_at > now();

-- name: GetDeviceCodeClient :one
SELECT client_id, scope FROM device_codes WHERE device_code = $1;

-- name: ResolveAppToken :one
SELECT t.user_id, t.client_id, t.scopes
FROM app_tokens t JOIN app_clients c ON c.client_id = t.client_id
WHERE t.token_hash = $1 AND t.revoked_at IS NULL AND NOT c.disabled;

-- name: TouchAppToken :exec
UPDATE app_tokens SET last_used_at = now() WHERE token_hash = $1;

-- name: ListAppTokensByUser :many
SELECT t.id, t.client_id, c.name AS client_name, t.prefix, t.scopes, t.created_at, t.last_used_at
FROM app_tokens t JOIN app_clients c ON c.client_id = t.client_id
WHERE t.user_id = $1 AND t.revoked_at IS NULL
ORDER BY t.created_at DESC;

-- name: RevokeAppToken :execrows
UPDATE app_tokens SET revoked_at = now()
WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL;

-- ---- referrals (activation: signup credit $1 + double-sided referral loop) ----

-- name: SetReferralCodeIfNull :execrows
UPDATE accounts SET referral_code = $2 WHERE id = $1 AND referral_code IS NULL;

-- name: GetReferralCode :one
SELECT referral_code FROM accounts WHERE id = $1;

-- name: GetAccountByReferralCode :one
SELECT id FROM accounts WHERE referral_code = $1;

-- name: InsertReferral :execrows
INSERT INTO referrals (referrer_account, referee_account, code_used)
VALUES ($1, $2, $3)
ON CONFLICT (referee_account) DO NOTHING;

-- name: CountCompletedReferralsByReferrer :one
SELECT count(*) FROM referrals WHERE referrer_account = $1 AND status = 'completed';

-- name: GetReferralByReferee :one
SELECT referrer_account, status FROM referrals WHERE referee_account = $1;

-- name: CompleteReferral :execrows
UPDATE referrals SET status = 'completed', completed_at = now()
WHERE referee_account = $1 AND status = 'pending';

-- name: SumLedgerKindForAccount :one
SELECT coalesce(sum(amount_micros),0)::bigint FROM ledger WHERE account_id = $1 AND kind = $2;

-- ---- account self-serve: password reset + verified email change ----

-- name: SetResetToken :execrows
-- Case-insensitive like GetUserByEmail: a reset request typed in a different
-- case must reach the same inbox, not silently match zero rows.
UPDATE users SET reset_token = $2, reset_token_expires = $3 WHERE lower(email) = $1;

-- name: GetUserByResetToken :one
SELECT id, account_id, email FROM users WHERE reset_token = $1 AND reset_token_expires > now();

-- name: ClearResetToken :exec
UPDATE users SET reset_token = NULL, reset_token_expires = NULL WHERE id = $1;

-- name: SetEmailChange :exec
UPDATE users SET pending_email = $2, email_change_token = $3, email_change_expires = $4 WHERE account_id = $1;

-- name: GetUserByEmailChangeToken :one
SELECT id, account_id, pending_email FROM users WHERE email_change_token = $1 AND email_change_expires > now();

-- name: ApplyEmailChange :execrows
-- Bumps session_version (the session epoch) in the same statement, the same
-- way UpdateUserPassword does for a password change: switching the live
-- email is a security-sensitive action, so every cookie minted before this
-- change must go stale.
-- Guarded on pending_email IS NOT NULL so a repeat/racing confirm (double-hit
-- confirmation link, or two concurrent requests that both passed the
-- GetUserByEmailChangeToken SELECT before either committed) is a clean no-op
-- (0 rows affected) instead of recomputing email = pending_email against an
-- already-cleared (NULL) pending_email and hitting the NOT NULL constraint.
UPDATE users SET email = pending_email, pending_email = NULL, email_change_token = NULL, email_change_expires = NULL, email_verified = true,
    session_version = session_version + 1 WHERE id = $1 AND pending_email IS NOT NULL;

-- ---- auto top-up (rail 1: email-link) ----

-- name: GetAutoTopUpSettings :one
SELECT account_id, enabled, threshold_micros, amount_micros, monthly_cap_micros,
       last_triggered_at, episode_notice_count
FROM autotopup_settings WHERE account_id = $1;

-- name: UpsertAutoTopUpSettings :exec
INSERT INTO autotopup_settings (account_id, enabled, threshold_micros, amount_micros, monthly_cap_micros)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (account_id) DO UPDATE SET
  enabled = EXCLUDED.enabled,
  threshold_micros = EXCLUDED.threshold_micros,
  amount_micros = EXCLUDED.amount_micros,
  monthly_cap_micros = EXCLUDED.monthly_cap_micros,
  updated_at = now();

-- name: ListAutoTopUpCandidates :many
SELECT a.account_id, a.threshold_micros, a.amount_micros, a.monthly_cap_micros, w.balance_micros
FROM autotopup_settings a
JOIN wallets w ON w.account_id = a.account_id
WHERE a.enabled AND w.balance_micros < a.threshold_micros;

-- name: ClaimAutoTopUpTrigger :execrows
UPDATE autotopup_settings
SET last_triggered_at = now(), episode_notice_count = episode_notice_count + 1
WHERE account_id = $1 AND enabled AND episode_notice_count < 3
  AND (last_triggered_at IS NULL OR last_triggered_at <= now() - interval '24 hours');

-- name: ResetAutoTopUpEpisodes :exec
UPDATE autotopup_settings a
SET episode_notice_count = 0
FROM wallets w
WHERE w.account_id = a.account_id
  AND a.episode_notice_count > 0
  AND w.balance_micros >= a.threshold_micros;

-- name: CountAutoTopUpNoticesMonth :one
SELECT count(*) FROM notifications
WHERE account_id = $1 AND kind = 'autotopup_link'
  AND created_at >= date_trunc('month', now());

-- name: WalletBurn7d :one
SELECT coalesce(sum(-amount_micros), 0)::bigint AS burn_micros,
       count(DISTINCT (ts AT TIME ZONE 'UTC')::date)::int AS active_days
FROM ledger
WHERE account_id = $1 AND kind IN ('accrual', 'flat') AND ts >= now() - interval '7 days';

-- name: MonthSpend :one
SELECT coalesce(sum(-amount_micros), 0)::bigint
FROM ledger
WHERE account_id = $1 AND kind = 'accrual'
  AND ts >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';

-- ---- free tier ----

-- name: IncrFreeAwake :one
INSERT INTO free_awake_usage (account_id, month_key, awake_seconds)
VALUES ($1, $2, $3)
ON CONFLICT (account_id, month_key)
  DO UPDATE SET awake_seconds = free_awake_usage.awake_seconds + EXCLUDED.awake_seconds,
                updated_at = now()
RETURNING awake_seconds;

-- name: FreeAwakeSeconds :one
SELECT coalesce(
  (SELECT awake_seconds FROM free_awake_usage WHERE account_id = $1 AND month_key = $2),
  0)::bigint;

-- name: CountServersByAccountAndPlan :one
SELECT count(*) FROM servers WHERE account_id = $1 AND plan = $2;

-- name: CountFreeServersByRegion :one
-- Region lives on the node row, not the server row, so this joins through
-- node_id. No "not deprovisioned" state filter is needed: DeleteServer hard-
-- deletes the row (see DeleteServer above), so every row in servers currently
-- exists — there is no soft-deleted/deprovisioned state to exclude.
SELECT count(*) FROM servers
JOIN nodes ON servers.node_id = nodes.id
WHERE servers.plan = 'free' AND nodes.region = $1;

-- name: CountFreeServersByNode :one
-- Per-node existence count (multi-node region spec §2.2): the existence cap
-- is enforced on the NODE — wake slots are physically per-node — and region
-- numbers are sums of per-node remainders. node_id is fixed at create.
SELECT count(*) FROM servers WHERE plan = 'free' AND node_id = $1;

-- name: SumRamMBByNode :one
-- Paid-placement spread heuristic (spec §2.3): total provisioned ram_mb on a
-- node across ALL plans (RAM is one shared pool per node). Deterministic,
-- DB-only — no cluster RPC in the create path. Empty node -> 0.
SELECT COALESCE(SUM(ram_mb), 0)::bigint FROM servers WHERE node_id = $1;

-- ---- free waitlist (spec 2026-07-08 §8) ----

-- name: InsertWaitlist :execrows
-- Idempotent join: UNIQUE(account_id) makes a repeat join a no-op while the
-- account is still waiting. A CLAIMED row (the account got a free server and
-- since lost it) is kept for analytics, so a re-join resets it as a fresh
-- join at the back of the FIFO — DO NOTHING there silently dropped the
-- account from the queue for good. Rows affected (0 or 1) tells the caller
-- whether the account was (re-)queued.
INSERT INTO free_waitlist (account_id, region) VALUES ($1, $2)
ON CONFLICT (account_id) DO UPDATE
  SET region = EXCLUDED.region, created_at = now(), notified_at = NULL, claimed_at = NULL
  WHERE free_waitlist.claimed_at IS NOT NULL;

-- name: GetWaitlistByAccount :one
SELECT id, account_id, region, created_at, notified_at, claimed_at
FROM free_waitlist WHERE account_id = $1;

-- name: WaitlistPosition :one
-- 1-based GLOBAL FIFO position among unclaimed entries across ALL regions,
-- ordered by created_at — matching the notify order, which is one global
-- FIFO (OldestUnnotifiedWaitlist, scale-up spec §3.3); the row's region
-- column is requested-region telemetry only. Cross-join against the
-- account's own row ("target") instead of correlated subqueries — avoids a
-- self-reference ambiguity in sqlc's analyzer and reads as "count fw rows
-- ahead of target's created_at". This is an aggregate (no GROUP BY), so it
-- always returns exactly one row — even when target has zero rows (account
-- not on the list) it yields count=0, i.e. "1", not "no rows". The store
-- wrapper therefore checks GetWaitlistByAccount first and returns 0 without
-- running this query when the account isn't on the list (brief's contract:
-- 0 = not on list).
SELECT count(*) + 1
FROM free_waitlist AS fw, free_waitlist AS target
WHERE target.account_id = $1
  AND fw.claimed_at IS NULL
  AND fw.created_at < target.created_at;

-- name: OldestUnnotifiedWaitlist :one
-- Oldest entry ACROSS ALL REGIONS that hasn't been notified or claimed yet
-- (scale-up spec §3.3): a slot opening in ANY free region notifies one global
-- FIFO — the user picks a region at create. The row's region column remains
-- as requested-region telemetry only.
SELECT id, account_id, region, created_at, notified_at, claimed_at
FROM free_waitlist
WHERE notified_at IS NULL AND claimed_at IS NULL
ORDER BY created_at LIMIT 1;

-- name: MarkWaitlistNotified :exec
UPDATE free_waitlist SET notified_at = now() WHERE id = $1;

-- name: MarkWaitlistClaimed :exec
UPDATE free_waitlist SET claimed_at = now() WHERE account_id = $1;

-- name: DeleteWaitlist :exec
DELETE FROM free_waitlist WHERE account_id = $1;

-- ---- free-tier reap (spec 2026-07-08 §B5) ----

-- name: SetServerStartRequested :exec
-- An owner asked to start a server that isn't running (StartServer), whether
-- or not the start comes up: the paid idle reaper counts from it
-- (migration 0089).
UPDATE servers SET start_requested_at = now() WHERE id = $1 AND state <> 'running';

-- name: SetServerReapWarned :one
-- Marks a HIBERNATED free server as warned (servers.reap_warned_at, migration
-- 0041) so the daily reap sweep never sends the "idle 27 days" email twice
-- for the same idle stretch.
UPDATE servers SET reap_warned_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- ---- discord community bot: guild bindings + guild link codes (migration 0044) ----

-- name: UpsertGuildBinding :exec
-- Re-running /setup fully repairs a stale binding: account_id is re-stamped
-- (ownership may have changed since the original setup) and broken_at clears.
insert into discord_guild_servers (server_id, guild_id, account_id, bridge_channel_id, whitelist_role_ids, created_by)
values (sqlc.arg(server_id), sqlc.arg(guild_id), sqlc.arg(account_id),
        nullif(sqlc.arg(bridge_channel_id)::text, ''), sqlc.arg(whitelist_role_ids), sqlc.arg(created_by))
on conflict (server_id) do update
   set guild_id = excluded.guild_id,
       account_id = excluded.account_id,
       bridge_channel_id = excluded.bridge_channel_id,
       whitelist_role_ids = excluded.whitelist_role_ids,
       broken_at = null;

-- name: GetGuildBinding :one
select b.server_id, b.guild_id, b.account_id,
       coalesce(b.bridge_channel_id, '') as bridge_channel_id,
       b.whitelist_role_ids, b.created_by,
       (b.broken_at is not null)::boolean as broken,
       s.hostname, s.account_id as owner_account_id
  from discord_guild_servers b
  join servers s on s.id = b.server_id
 where b.server_id = $1;

-- name: ListGuildBindings :many
-- Stale bindings (server owner changed since /setup) are filtered out:
-- s.account_id = b.account_id. GetGuildBinding still surfaces them with
-- ErrGuildBindingStale so /setup can offer a repair.
select b.server_id, b.guild_id, b.account_id,
       coalesce(b.bridge_channel_id, '') as bridge_channel_id,
       b.whitelist_role_ids, b.created_by,
       (b.broken_at is not null)::boolean as broken,
       s.hostname, s.account_id as owner_account_id
  from discord_guild_servers b
  join servers s on s.id = b.server_id
 where b.guild_id = $1
   and s.account_id = b.account_id
 order by s.hostname;

-- name: ListBridgeBindings :many
-- Only non-broken bindings with a bridge channel, and never stale ones
-- (s.account_id = b.account_id): the bridge must not run a follower for a
-- server that changed hands.
select b.server_id, b.guild_id, b.account_id,
       coalesce(b.bridge_channel_id, '') as bridge_channel_id,
       b.whitelist_role_ids, b.created_by,
       (b.broken_at is not null)::boolean as broken,
       s.hostname, s.account_id as owner_account_id
  from discord_guild_servers b
  join servers s on s.id = b.server_id
 where b.bridge_channel_id is not null and b.broken_at is null
   and s.account_id = b.account_id
 order by b.server_id;

-- name: DeleteGuildBinding :execrows
delete from discord_guild_servers where server_id = $1 and account_id = $2;

-- name: MarkGuildBindingBroken :exec
update discord_guild_servers set broken_at = now() where server_id = $1;

-- name: CreateGuildLinkCode :exec
insert into discord_guild_link_codes (code, server_id, account_id, expires_at)
values ($1, $2, $3, $4);

-- name: RedeemGuildLinkCode :one
update discord_guild_link_codes set used_at = now()
 where code = $1 and used_at is null and expires_at > now()
returning server_id, account_id;

-- ---- server_events (forensic timeline, admin-only, no FK by design) ----

-- name: InsertServerEvent :exec
INSERT INTO server_events (id, server_id, account_id, kind, detail, region)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ListServerEvents :many
SELECT * FROM server_events WHERE server_id = $1 ORDER BY created_at DESC LIMIT $2;

-- name: PruneServerEvents :execrows
DELETE FROM server_events WHERE created_at < now() - make_interval(days => $1::int);

-- ---- admin analytics (slice 4): honest money classification ----
-- "Real money" = paddle-noted topups + refunds (refunds are negative, net —
-- no abs()). kind='topup' ALSO covers promo/signup/referral credits, which
-- are NOT money; the note LIKE 'paddle:%' filter is what separates them.
-- kind alone lies here — see internal/api/admin.go systemAccountID comment
-- for the sibling "default account is not a real user" exclusion this
-- mirrors for account-level aggregates below.

-- name: AnalyticsRevenueByDay :many
-- CALENDAR-aligned (UTC day boundary), not a rolling now()-N-days cut: the
-- panel draws exactly N UTC calendar days, so the fetch window must start at
-- the start of the UTC day (days-1) days ago -- a rolling cut would fetch a
-- partial oldest bucket the panel never draws (up to ~24h of real revenue
-- invisible). See AnalyticsPayingAccounts/AnalyticsTopSpenders/
-- SumPaddleTopupsSince for the rolling-window siblings: those are roster/sum
-- totals, not charts, so they intentionally stay on a rolling last-N-days cut.
SELECT (ts AT TIME ZONE 'UTC')::date AS day, sum(amount_micros)::bigint AS micros
FROM ledger
WHERE ts >= (date_trunc('day', now() AT TIME ZONE 'UTC') - make_interval(days => sqlc.arg(days)::int - 1)) AT TIME ZONE 'UTC'
  AND ((kind = 'topup' AND note LIKE 'paddle:%') OR kind = 'refund')
GROUP BY 1 ORDER BY 1;

-- name: AnalyticsChargesByDay :many
-- CALENDAR-aligned (UTC day boundary) -- see AnalyticsRevenueByDay.
SELECT (ts AT TIME ZONE 'UTC')::date AS day, (-sum(amount_micros))::bigint AS micros
FROM ledger
WHERE ts >= (date_trunc('day', now() AT TIME ZONE 'UTC') - make_interval(days => sqlc.arg(days)::int - 1)) AT TIME ZONE 'UTC'
  AND kind IN ('accrual', 'flat')
GROUP BY 1 ORDER BY 1;

-- name: AnalyticsSignupsByDay :many
-- CALENDAR-aligned (UTC day boundary) -- see AnalyticsRevenueByDay.
SELECT (created_at AT TIME ZONE 'UTC')::date AS day, count(*)::bigint AS cnt
FROM accounts
WHERE created_at >= (date_trunc('day', now() AT TIME ZONE 'UTC') - make_interval(days => sqlc.arg(days)::int - 1)) AT TIME ZONE 'UTC' AND id <> 'default'
GROUP BY 1 ORDER BY 1;

-- name: AnalyticsSignupSources :many
-- CALENDAR-aligned (UTC day boundary) -- see AnalyticsSignupsByDay.
SELECT COALESCE(referral_source, '(none)') AS source, count(*)::bigint AS cnt
FROM accounts
WHERE created_at >= (date_trunc('day', now() AT TIME ZONE 'UTC') - make_interval(days => sqlc.arg(days)::int - 1)) AT TIME ZONE 'UTC' AND id <> 'default'
GROUP BY 1 ORDER BY cnt DESC;

-- name: AnalyticsPayingAccounts :many
-- "Paying" = NET real paddle money >= threshold AND real service usage
-- in-window. ROSTER total, not a chart -- rolling last-N-days cut is
-- intentional here (see AnalyticsRevenueByDay for the calendar-aligned
-- chart-series siblings).
SELECT a.id, COALESCE(u.email, '') AS email,
       t.topup_micros, (-c.spend_micros)::bigint AS spend_micros
FROM accounts a
LEFT JOIN users u ON u.account_id = a.id
JOIN LATERAL (
  -- NET of refunds -- a fully-refunded top-up must not still count as
  -- "paying" gross. Same classification as AnalyticsRevenueByDay.
  SELECT COALESCE(sum(amount_micros),0)::bigint AS topup_micros FROM ledger
  WHERE account_id = a.id AND ((kind = 'topup' AND note LIKE 'paddle:%') OR kind = 'refund')
    AND ts >= now() - make_interval(days => sqlc.arg(days)::int)
) t ON true
JOIN LATERAL (
  SELECT COALESCE(sum(amount_micros),0)::bigint AS spend_micros FROM ledger
  WHERE account_id = a.id AND kind IN ('accrual','flat')
    AND ts >= now() - make_interval(days => sqlc.arg(days)::int)
) c ON true
WHERE a.id <> 'default' AND t.topup_micros >= sqlc.arg(min_topup_micros)::bigint AND c.spend_micros < 0
ORDER BY t.topup_micros DESC;

-- name: AnalyticsTopSpenders :many
-- ROSTER total, not a chart -- rolling last-N-days cut is intentional (see
-- AnalyticsRevenueByDay for the calendar-aligned chart-series siblings).
SELECT a.id, COALESCE(u.email, '') AS email,
       0::bigint AS topup_micros, (-sum(l.amount_micros))::bigint AS spend_micros
FROM ledger l
JOIN accounts a ON a.id = l.account_id
LEFT JOIN users u ON u.account_id = a.id
WHERE l.kind IN ('accrual','flat') AND l.ts >= now() - make_interval(days => sqlc.arg(days)::int)
  AND a.id <> 'default'
GROUP BY a.id, u.email
ORDER BY 4 DESC
LIMIT sqlc.arg(max_rows)::int;

-- name: AnalyticsFreeFunnel :one
SELECT
  (SELECT count(*) FROM servers WHERE plan = 'free')::bigint AS free_active,
  (SELECT count(*) FROM free_waitlist WHERE claimed_at IS NULL)::bigint AS free_waiting,
  (SELECT count(DISTINCT f.account_id) FROM free_awake_usage f
     WHERE EXISTS (SELECT 1 FROM ledger x WHERE x.account_id = f.account_id
                   AND x.kind = 'topup' AND x.note LIKE 'paddle:%'))::bigint AS free_used_now_paying;

-- ---- Admin analytics v2 (overview / activity / cohorts) ----
-- Ranges are half-open [from_ts, to_ts) timestamptz bounds computed in Go from
-- inclusive UTC calendar days. bucket is "day" or "week" — validated in Go
-- (internal/api/admin_analytics_v2.go) before it reaches date_trunc.
--
-- LEDGER CATEGORY: the same CASE appears in AnalyticsLedgerBuckets,
-- AnalyticsActivity and AnalyticsActivityTypeCounts. Change all three together
-- (TestAnalyticsLedgerCategoryInSync pins it). Money = Paddle-noted topups and
-- refunds only; a 'topup' without the paddle: note is promo/legacy credit.

-- name: AnalyticsLedgerBuckets :many
SELECT date_trunc(sqlc.arg(bucket)::text, l.ts AT TIME ZONE 'UTC')::date AS bucket,
       (CASE
          WHEN l.kind = 'topup' AND l.note LIKE 'paddle:%' THEN 'payment'
          WHEN l.kind = 'refund' THEN 'refund'
          WHEN l.kind = 'flat' THEN 'charge_flat'
          WHEN l.kind = 'accrual' THEN 'charge_metered'
          WHEN l.kind = 'signup_credit' THEN 'credit_signup'
          WHEN l.kind = 'admin_adjust' AND l.amount_micros >= 0 THEN 'credit_admin'
          WHEN l.kind = 'admin_adjust' THEN 'credit_clawback'
          WHEN l.kind = 'topup' AND l.note LIKE 'promo:%' THEN 'credit_promo'
          WHEN l.kind IN ('referral_bonus', 'referral_reward') THEN 'credit_referral'
          WHEN l.kind = 'contribution_reward' THEN 'credit_contribution'
          ELSE 'other'
        END)::text AS category,
       sum(l.amount_micros)::bigint AS micros,
       count(*)::bigint AS cnt
FROM ledger l
WHERE l.ts >= sqlc.arg(from_ts)::timestamptz AND l.ts < sqlc.arg(to_ts)::timestamptz
  AND l.account_id <> 'default'
GROUP BY 1, 2
ORDER BY 1, 2;

-- name: AnalyticsCountBuckets :many
SELECT x.bucket::date AS bucket, x.metric::text AS metric, count(*)::bigint AS cnt
FROM (
  SELECT date_trunc(sqlc.arg(bucket)::text, a.created_at AT TIME ZONE 'UTC')::date AS bucket, 'signup' AS metric
  FROM accounts a
  WHERE a.created_at >= sqlc.arg(from_ts)::timestamptz AND a.created_at < sqlc.arg(to_ts)::timestamptz AND a.id <> 'default'
  UNION ALL
  SELECT date_trunc(sqlc.arg(bucket)::text, sa.created_at AT TIME ZONE 'UTC')::date,
         CASE sa.action WHEN 'server.create' THEN 'server_create' WHEN 'server.reap' THEN 'server_reap' ELSE 'server_delete' END
  FROM server_audit sa
  WHERE sa.action IN ('server.create', 'server.delete', 'server.reap')
    AND sa.created_at >= sqlc.arg(from_ts)::timestamptz AND sa.created_at < sqlc.arg(to_ts)::timestamptz
  UNION ALL
  SELECT date_trunc(sqlc.arg(bucket)::text, se.created_at AT TIME ZONE 'UTC')::date,
         CASE se.kind WHEN 'wake.join' THEN 'wake' WHEN 'error.start' THEN 'start_error' ELSE 'wake_timeout' END
  FROM server_events se
  WHERE se.kind IN ('wake.join', 'error.start', 'wake.timeout')
    AND se.created_at >= sqlc.arg(from_ts)::timestamptz AND se.created_at < sqlc.arg(to_ts)::timestamptz
) x
GROUP BY 1, 2
ORDER BY 1, 2;

-- name: AnalyticsDistinctCounts :one
SELECT
  (SELECT count(DISTINCT l.account_id) FROM ledger l
     WHERE l.kind = 'topup' AND l.note LIKE 'paddle:%' AND l.account_id <> 'default'
       AND l.ts >= sqlc.arg(from_ts)::timestamptz AND l.ts < sqlc.arg(to_ts)::timestamptz)::bigint AS payers,
  (SELECT count(*) FROM (
     SELECT l.account_id, min(l.ts) AS first_ts FROM ledger l
     WHERE l.kind = 'topup' AND l.note LIKE 'paddle:%' AND l.account_id <> 'default'
     GROUP BY l.account_id) f
   WHERE f.first_ts >= sqlc.arg(from_ts)::timestamptz AND f.first_ts < sqlc.arg(to_ts)::timestamptz)::bigint AS first_payers,
  (SELECT count(DISTINCT l.account_id) FROM ledger l
     WHERE l.kind IN ('accrual', 'flat') AND l.account_id <> 'default'
       AND l.ts >= sqlc.arg(from_ts)::timestamptz AND l.ts < sqlc.arg(to_ts)::timestamptz)::bigint AS billed_accounts,
  (SELECT count(DISTINCT l.server_id) FROM ledger l
     WHERE l.kind IN ('accrual', 'flat') AND l.account_id <> 'default' AND l.server_id IS NOT NULL
       AND l.ts >= sqlc.arg(from_ts)::timestamptz AND l.ts < sqlc.arg(to_ts)::timestamptz)::bigint AS billed_servers;

-- name: AnalyticsCoverage :one
SELECT
  (SELECT min(ts) FROM ledger WHERE account_id <> 'default')::timestamptz AS ledger_since,
  (SELECT min(created_at) FROM accounts WHERE id <> 'default')::timestamptz AS accounts_since,
  (SELECT min(created_at) FROM server_audit WHERE action = 'server.create')::timestamptz AS server_create_since,
  (SELECT min(created_at) FROM server_events)::timestamptz AS server_events_since;

-- name: AnalyticsAccountRoster :many
-- order_by: 'spend' ranks by usage charges (spend > 0 only); anything else
-- ranks by Paddle money net of refunds (paid != 0 only).
SELECT a.id, COALESCE(u.email, '')::text AS email, a.created_at,
       r.paid_micros, r.credit_micros, r.spend_micros,
       (SELECT min(p.ts) FROM ledger p
          WHERE p.account_id = a.id AND p.kind = 'topup' AND p.note LIKE 'paddle:%')::timestamptz AS first_paid_at
FROM (
  SELECT l.account_id,
         COALESCE(sum(l.amount_micros) FILTER (
           WHERE (l.kind = 'topup' AND l.note LIKE 'paddle:%') OR l.kind = 'refund'), 0)::bigint AS paid_micros,
         -- Credits = every row that is neither money nor a charge: the same
         -- set as the overview's credit_* categories plus "other".
         COALESCE(sum(l.amount_micros) FILTER (
           WHERE NOT ((l.kind = 'topup' AND COALESCE(l.note, '') LIKE 'paddle:%') OR l.kind IN ('refund', 'accrual', 'flat'))), 0)::bigint AS credit_micros,
         (-COALESCE(sum(l.amount_micros) FILTER (WHERE l.kind IN ('accrual', 'flat')), 0))::bigint AS spend_micros
  FROM ledger l
  WHERE l.ts >= sqlc.arg(from_ts)::timestamptz AND l.ts < sqlc.arg(to_ts)::timestamptz
    AND l.account_id <> 'default'
  GROUP BY l.account_id
) r
JOIN accounts a ON a.id = r.account_id
LEFT JOIN users u ON u.account_id = a.id
WHERE (sqlc.arg(order_by)::text = 'spend' AND r.spend_micros > 0)
   OR (sqlc.arg(order_by)::text <> 'spend' AND r.paid_micros <> 0)
ORDER BY CASE WHEN sqlc.arg(order_by)::text = 'spend' THEN r.spend_micros ELSE r.paid_micros END DESC, a.id
LIMIT sqlc.arg(max_rows)::int;

-- name: AnalyticsActivity :many
-- query matches an exact account id or server id, or an email substring
-- (strpos, not ILIKE: % and _ in the query are literal characters).
WITH ev AS (
  SELECT l.ts AS ts,
         (CASE
            WHEN l.kind = 'topup' AND l.note LIKE 'paddle:%' THEN 'payment'
            WHEN l.kind = 'refund' THEN 'refund'
            WHEN l.kind = 'flat' THEN 'charge_flat'
            WHEN l.kind = 'accrual' THEN 'charge_metered'
            WHEN l.kind = 'signup_credit' THEN 'credit_signup'
            WHEN l.kind = 'admin_adjust' AND l.amount_micros >= 0 THEN 'credit_admin'
            WHEN l.kind = 'admin_adjust' THEN 'credit_clawback'
            WHEN l.kind = 'topup' AND l.note LIKE 'promo:%' THEN 'credit_promo'
            WHEN l.kind IN ('referral_bonus', 'referral_reward') THEN 'credit_referral'
            WHEN l.kind = 'contribution_reward' THEN 'credit_contribution'
            ELSE 'other'
          END)::text AS type,
         l.account_id AS account_id, COALESCE(l.server_id, '')::text AS server_id,
         l.amount_micros AS amount_micros,
         (CASE WHEN l.kind IN ('topup','refund','flat','accrual','signup_credit','admin_adjust','referral_bonus','referral_reward','contribution_reward')
               THEN COALESCE(l.note, '') ELSE l.kind || ': ' || COALESCE(l.note, '') END)::text AS detail,
         ('l' || l.id::text)::text AS ref
  FROM ledger l
  WHERE l.ts >= sqlc.arg(from_ts)::timestamptz AND l.ts < sqlc.arg(to_ts)::timestamptz AND l.account_id <> 'default'
  UNION ALL
  SELECT a.created_at, 'signup', a.id, '', 0::bigint,
         concat_ws(' · ', 'source: ' || a.referral_source,
                   CASE WHEN a.utm_source IS NOT NULL
                        THEN 'utm: ' || concat_ws('/', a.utm_source, a.utm_medium, a.utm_campaign) END),
         'a' || a.id
  FROM accounts a
  WHERE a.created_at >= sqlc.arg(from_ts)::timestamptz AND a.created_at < sqlc.arg(to_ts)::timestamptz AND a.id <> 'default'
  UNION ALL
  SELECT sa.created_at,
         CASE sa.action WHEN 'server.create' THEN 'server_create' WHEN 'server.delete' THEN 'server_delete'
                        WHEN 'server.reap' THEN 'server_reap'
                        WHEN 'settings.resize' THEN 'server_resize' WHEN 'admin.migrate' THEN 'server_migrate'
                        WHEN 'server.reactive_migrate' THEN 'server_auto_migrate'
                        ELSE 'server_owner_move' END,
         sa.account_id, sa.server_id, 0::bigint, sa.detail, 's' || sa.id
  FROM server_audit sa
  WHERE sa.action IN ('server.create', 'server.delete', 'server.reap', 'settings.resize', 'admin.migrate',
                      'server.reactive_migrate', 'server.owner_move')
    AND sa.created_at >= sqlc.arg(from_ts)::timestamptz AND sa.created_at < sqlc.arg(to_ts)::timestamptz
  UNION ALL
  SELECT se.created_at,
         CASE se.kind WHEN 'wake.join' THEN 'wake' WHEN 'error.start' THEN 'start_error'
                      WHEN 'wake.timeout' THEN 'wake_timeout' ELSE 'quota_stop' END,
         se.account_id, se.server_id, 0::bigint, left(se.detail, 300), 'e' || se.id
  FROM server_events se
  WHERE se.kind IN ('wake.join', 'error.start', 'wake.timeout', 'quota.stop')
    AND se.created_at >= sqlc.arg(from_ts)::timestamptz AND se.created_at < sqlc.arg(to_ts)::timestamptz
)
SELECT ev.ts, ev.type, ev.account_id, COALESCE(u.email, '')::text AS email,
       ev.server_id, COALESCE(s.hostname, '')::text AS hostname,
       ev.amount_micros, ev.detail, ev.ref
FROM ev
LEFT JOIN users u ON u.account_id = ev.account_id
LEFT JOIN servers s ON s.id = ev.server_id
WHERE (cardinality(sqlc.arg(types)::text[]) = 0 OR ev.type = ANY(sqlc.arg(types)::text[]))
  AND (sqlc.arg(query)::text = ''
       OR ev.account_id = sqlc.arg(query)::text
       OR ev.server_id = sqlc.arg(query)::text
       OR strpos(lower(u.email), lower(sqlc.arg(query)::text)) > 0)
ORDER BY ev.ts DESC, ev.ref DESC
LIMIT sqlc.arg(max_rows)::int OFFSET sqlc.arg(skip_rows)::int;

-- name: AnalyticsActivityTypeCounts :many
-- Same stream as AnalyticsActivity (keep the two CTEs identical), counted per
-- type with the query filter applied and the types filter NOT applied.
WITH ev AS (
  SELECT (CASE
            WHEN l.kind = 'topup' AND l.note LIKE 'paddle:%' THEN 'payment'
            WHEN l.kind = 'refund' THEN 'refund'
            WHEN l.kind = 'flat' THEN 'charge_flat'
            WHEN l.kind = 'accrual' THEN 'charge_metered'
            WHEN l.kind = 'signup_credit' THEN 'credit_signup'
            WHEN l.kind = 'admin_adjust' AND l.amount_micros >= 0 THEN 'credit_admin'
            WHEN l.kind = 'admin_adjust' THEN 'credit_clawback'
            WHEN l.kind = 'topup' AND l.note LIKE 'promo:%' THEN 'credit_promo'
            WHEN l.kind IN ('referral_bonus', 'referral_reward') THEN 'credit_referral'
            WHEN l.kind = 'contribution_reward' THEN 'credit_contribution'
            ELSE 'other'
          END)::text AS type,
         l.account_id AS account_id, COALESCE(l.server_id, '')::text AS server_id
  FROM ledger l
  WHERE l.ts >= sqlc.arg(from_ts)::timestamptz AND l.ts < sqlc.arg(to_ts)::timestamptz AND l.account_id <> 'default'
  UNION ALL
  SELECT 'signup', a.id, ''
  FROM accounts a
  WHERE a.created_at >= sqlc.arg(from_ts)::timestamptz AND a.created_at < sqlc.arg(to_ts)::timestamptz AND a.id <> 'default'
  UNION ALL
  SELECT CASE sa.action WHEN 'server.create' THEN 'server_create' WHEN 'server.delete' THEN 'server_delete'
                        WHEN 'server.reap' THEN 'server_reap'
                        WHEN 'settings.resize' THEN 'server_resize' WHEN 'admin.migrate' THEN 'server_migrate'
                        WHEN 'server.reactive_migrate' THEN 'server_auto_migrate'
                        ELSE 'server_owner_move' END,
         sa.account_id, sa.server_id
  FROM server_audit sa
  WHERE sa.action IN ('server.create', 'server.delete', 'server.reap', 'settings.resize', 'admin.migrate',
                      'server.reactive_migrate', 'server.owner_move')
    AND sa.created_at >= sqlc.arg(from_ts)::timestamptz AND sa.created_at < sqlc.arg(to_ts)::timestamptz
  UNION ALL
  SELECT CASE se.kind WHEN 'wake.join' THEN 'wake' WHEN 'error.start' THEN 'start_error'
                      WHEN 'wake.timeout' THEN 'wake_timeout' ELSE 'quota_stop' END,
         se.account_id, se.server_id
  FROM server_events se
  WHERE se.kind IN ('wake.join', 'error.start', 'wake.timeout', 'quota.stop')
    AND se.created_at >= sqlc.arg(from_ts)::timestamptz AND se.created_at < sqlc.arg(to_ts)::timestamptz
)
SELECT ev.type, count(*)::bigint AS cnt
FROM ev
LEFT JOIN users u ON u.account_id = ev.account_id
WHERE sqlc.arg(query)::text = ''
   OR ev.account_id = sqlc.arg(query)::text
   OR ev.server_id = sqlc.arg(query)::text
   OR strpos(lower(u.email), lower(sqlc.arg(query)::text)) > 0
GROUP BY ev.type
ORDER BY ev.type;

-- name: AnalyticsSignupAccounts :many
-- One row per account created in range, with its all-time conversion
-- milestones. first_server_at takes the earlier of the server_audit
-- server.create record and the oldest surviving server (server_audit starts
-- later than accounts; deleted servers survive only in server_audit).
WITH lg AS (
  SELECT l.account_id,
         min(l.ts) FILTER (WHERE l.kind IN ('accrual', 'flat')) AS first_usage_at,
         min(l.ts) FILTER (WHERE l.kind = 'topup' AND l.note LIKE 'paddle:%') AS first_paid_at,
         COALESCE(sum(l.amount_micros) FILTER (
           WHERE (l.kind = 'topup' AND l.note LIKE 'paddle:%') OR l.kind = 'refund'), 0) AS paid_micros
  FROM ledger l
  GROUP BY l.account_id
),
sa AS (
  SELECT account_id, min(created_at) AS first_at FROM server_audit WHERE action = 'server.create' GROUP BY account_id
),
sv AS (
  SELECT account_id, min(created_at) AS first_at FROM servers GROUP BY account_id
)
SELECT a.id, a.created_at,
       COALESCE(a.referral_source, '')::text AS referral_source,
       COALESCE(a.utm_source, '')::text AS utm_source,
       LEAST(sa.first_at, sv.first_at)::timestamptz AS first_server_at,
       lg.first_usage_at::timestamptz AS first_usage_at,
       lg.first_paid_at::timestamptz AS first_paid_at,
       COALESCE(lg.paid_micros, 0)::bigint AS paid_micros
FROM accounts a
LEFT JOIN lg ON lg.account_id = a.id
LEFT JOIN sa ON sa.account_id = a.id
LEFT JOIN sv ON sv.account_id = a.id
WHERE a.created_at >= sqlc.arg(from_ts)::timestamptz AND a.created_at < sqlc.arg(to_ts)::timestamptz
  AND a.id <> 'default'
ORDER BY a.created_at;

-- ---- server_player_samples (public-status peak-players history) ----
-- name: InsertPlayerSample :exec
INSERT INTO server_player_samples (server_id, players) VALUES ($1, $2);

-- name: PeakPlayersSince :one
SELECT COALESCE(MAX(players), 0)::int FROM server_player_samples
WHERE server_id = $1 AND sampled_at >= $2;

-- name: PrunePlayerSamples :exec
DELETE FROM server_player_samples WHERE sampled_at < now() - make_interval(days => $1::int);

-- ---- server_events windowed reads (public-status uptime %) ----
-- name: ListServerEventsSince :many
SELECT * FROM server_events WHERE server_id = $1 AND created_at >= $2 ORDER BY created_at ASC;

-- name: LastEventBefore :one
SELECT * FROM server_events WHERE server_id = $1 AND created_at < $2 ORDER BY created_at DESC LIMIT 1;

-- ---- server_networks (ADR-0050: proxy + sleeping backends link) ----

-- name: CreateNetwork :one
INSERT INTO server_networks (id, account_id, proxy_server_id, region)
VALUES (sqlc.arg(id), sqlc.arg(account_id), sqlc.arg(proxy_server_id), sqlc.arg(region))
RETURNING *;

-- name: DeleteNetwork :execrows
DELETE FROM server_networks WHERE id = sqlc.arg(id) AND account_id = sqlc.arg(account_id);

-- name: ListNetworksByAccount :many
SELECT * FROM server_networks WHERE account_id = sqlc.arg(account_id) ORDER BY created_at;

-- SetServerNetwork's network_port CASE (task-2, migration 0054): the detach
-- branch (network_id = '') must also release the allocated port back to the
-- pool, but the attach branch does NOT go through this query (attach is
-- AttachServerToNetwork's transactional min-free-port allocation below) — the
-- CASE only has to protect against clobbering a port on a call this query
-- never actually attaches through.
-- name: SetServerNetwork :exec
UPDATE servers SET
  network_id = sqlc.arg(network_id),
  public_join_disabled = sqlc.arg(public_join_disabled),
  network_port = CASE WHEN sqlc.arg(network_id) = '' THEN 0 ELSE network_port END,
  updated_at = now()
WHERE id = sqlc.arg(id);

-- DetachAllFromNetwork: bulk-clear network_id/public_join_disabled/network_port
-- for every server currently attached to a network (task-5 review mandate:
-- DeleteNetwork must never leave a server pointing at a deleted
-- server_networks row; task-2/migration 0054: also release the port so it can
-- be reallocated to another server on the same network).
-- RETURNING id (task-6 fix wave I1): the caller needs the affected server ids
-- to repush each one's spec through registry.Cache so DB-less agents learn
-- about the detach without waiting for a reconnect.
-- name: DetachAllFromNetwork :many
UPDATE servers SET
  network_id = '',
  public_join_disabled = false,
  network_port = 0,
  updated_at = now()
WHERE network_id = sqlc.arg(network_id)
RETURNING id;

-- NetworkExistsForProxy backs the DeleteServer guard (task-5 review mandate):
-- a VELOCITY proxy with a live network must not be deletable out from under it.
-- name: NetworkExistsForProxy :one
SELECT EXISTS(SELECT 1 FROM server_networks WHERE proxy_server_id = sqlc.arg(proxy_server_id));

-- ProxyServerIDForNetwork resolves a network's anchor proxy id
-- (server-networks phase 1c): the WatchServers spec-push path
-- (clustersvc/controlserver.go) stamps this onto a network-member backend's
-- ServerSpec because the DB-less agent has no other way to learn it (mirrors
-- why network_id/network_port already ride the spec, ADR-0050). Returns
-- pgx.ErrNoRows (via :one) when networkID doesn't exist — callers treat any
-- error as "skip enrichment", never a resolve failure.
-- name: ProxyServerIDForNetwork :one
SELECT proxy_server_id FROM server_networks WHERE id = sqlc.arg(id);

-- AddProxyToNetwork makes a VELOCITY server a member of a network. Unlike a
-- backend attach it allocates no network_port: nothing dials the proxy through
-- an internal edge port — players reach it on its own public hostname.
-- :execrows, not :exec (review fix-round-1, Important): the WHERE clause
-- silently matches zero rows when id doesn't exist or isn't a VELOCITY
-- server, and a plain :exec would report that as success — the store layer
-- needs the affected-row count to turn a no-op into ErrProxyNotUpdated
-- instead of a silent lie (this repo's class of bug: disk-usage-on-wrong-node,
-- (0, nil) from a bulk update — see docs memory data-dir-root-ownership /
-- cluster-aware-disk-usage-fix).
-- The network_id predicate below, matching a blank network_id or one already
-- equal to network_id (task-6 review fix-round, Critical): without it, the
-- UPDATE matched ANY VELOCITY row by id regardless of its CURRENT
-- network_id, so attaching a proxy already serving network A onto network B
-- silently tore it out of A — no error, no audit trail on A's side, A's
-- affected node left with NetworkProxyForNode == "" from that moment on.
-- This predicate is the actual race-safe enforcement (not just an
-- app-layer check-then-act): the UPDATE can only ever claim a proxy with NO
-- current membership, or re-affirm its membership in THIS SAME network —
-- never move it sideways.
-- Zero rows now means one of two different things (id/type mismatch, OR a
-- real VELOCITY row already claimed by a different network_id); the store
-- layer classifies which via a follow-up read — see AddProxyToNetwork/
-- classifyProxyNotUpdated in networks.go.
-- name: AddProxyToNetwork :execrows
UPDATE servers SET network_id = sqlc.arg(network_id), updated_at = now()
WHERE id = sqlc.arg(id) AND type = 'VELOCITY'
  AND (network_id = '' OR network_id = sqlc.arg(network_id));

-- NetworkProxyForNode resolves which proxy of this network serves a given node.
-- This is THE derivation of "a backend's proxy" (spec §4.1) — a backend must be
-- glued to the proxy whose forwarding.secret its limbo verifies against, and
-- that secret is per-proxy.
-- name: NetworkProxyForNode :many
SELECT id FROM servers
WHERE network_id = sqlc.arg(network_id) AND node_id = sqlc.arg(node_id) AND type = 'VELOCITY'
LIMIT 1;

-- ListNetworkProxies lists every proxy of a network, for the panel's
-- region-by-region view.
-- name: ListNetworkProxies :many
SELECT id FROM servers
WHERE network_id = sqlc.arg(network_id) AND type = 'VELOCITY' ORDER BY id;

-- BackendsOnNode lists the non-proxy members of a network living on one
-- node — exactly the servers stranded if that node's proxy goes away (task
-- 8's proxyHasBackends guard: delete/type-change/plan-change all refuse to
-- pull a proxy out from under a node that still has backends on it), and
-- exactly the servers whose spec must be repushed when that node's proxy
-- membership changes (AttachProxy's post-write repush, closing the task-6
-- gap networks.go's NetworksStore doc names).
-- name: BackendsOnNode :many
SELECT id FROM servers
WHERE network_id = sqlc.arg(network_id) AND node_id = sqlc.arg(node_id) AND type <> 'VELOCITY' ORDER BY id;

-- ListNetworkServers lists EVERY member of a network — proxies AND backends,
-- on every node, unlike ListNetworkProxies (VELOCITY only) and
-- BackendsOnNode (one node only) above. Backs SetNetworkAuthMode's
-- whole-network repush (network-config-ownership Task 6): the auth mode is a
-- property of the network (design spec §3.1), so one write must reach every
-- member's spec, not just one node's.
-- name: ListNetworkServers :many
SELECT id FROM servers WHERE network_id = sqlc.arg(network_id) ORDER BY id;

-- SetNetworkAuthMode writes a network's Velocity forwarding-auth mode
-- (network-config-ownership Task 6). mode is validated by the caller
-- (internal/api's SetNetworkAuthMode RPC rejects anything but
-- "premium"/"offline" with InvalidArgument) BEFORE this call — this query is
-- the ONLY writer of the auth_mode column in the whole codebase, so nothing
-- else needs to guard it independently. Also bumps config_changed_at (task 7,
-- migration 0068) in the SAME statement: an auth-mode flip changes every
-- member's rendered config (online-mode on both sides of the proxy/backend
-- pair), so it must move the "config changed" clock exactly like the write
-- itself — no window where the mode changed but the column hasn't caught up.
-- name: SetNetworkAuthMode :exec
UPDATE server_networks SET auth_mode = sqlc.arg(auth_mode), config_changed_at = now() WHERE id = sqlc.arg(id);

-- TouchNetworkConfigChanged bumps a network's config_changed_at to now()
-- (migration 0068, task 7): the one write every OTHER render-affecting
-- mutation that does NOT live on server_networks itself — a backend's
-- attach/detach (servers.network_id/network_port), a proxy joining a node
-- (AddProxyToNetwork), a network member's hostname rewrite
-- (UpdateServerHostname, ReconcileDNS), or a network member's deletion
-- (DeleteServer) — calls after its own write commits, inside the same
-- transaction. id is a network_id that MUST already be known non-empty; the
-- caller (never this query) decides that from the row it just read/wrote,
-- since "" is not a valid server_networks.id and would just no-op here.
-- name: TouchNetworkConfigChanged :exec
UPDATE server_networks SET config_changed_at = now() WHERE id = sqlc.arg(id);

-- NetworkAuthMode reads a network's current auth_mode straight from the DB
-- (network-config-ownership Task 6 addendum §3.1) — the spec-push path
-- (specForWatch, internal/clustersvc/controlserver.go) calls this on EVERY
-- push, not just right after SetNetworkAuthMode, so a control-plane restart
-- (which repopulates the in-memory server projection from GetServer/
-- ListServers — neither of which touches server_networks) never leaves an
-- agent's spec silently stuck on a stale or blank mode. Returns
-- pgx.ErrNoRows (via :one) when the network id doesn't exist.
-- name: NetworkAuthMode :one
SELECT auth_mode FROM server_networks WHERE id = sqlc.arg(id);

-- UsedNetworkPorts: every currently-allocated network_port across the WHOLE
-- fleet, regardless of node. Superseded as AttachServerToNetwork's scan by
-- UsedNetworkPortsOnNode below (task-11/migration 0064: network_port is
-- node-local, not global — servers_network_port_per_node_idx is scoped to
-- (node_id, network_port)). Kept only because
-- TestAttachServerToNetworkRetriesExhaustedIsSentinel (networks_test.go)
-- still calls it directly for an incidental pre-flight "is this port already
-- taken anywhere" sanity check, not for production allocation logic.
-- name: UsedNetworkPorts :many
SELECT network_port FROM servers WHERE network_port > 0 ORDER BY network_port;

-- UsedNetworkPortsOnNode backs AttachServerToNetwork's min-free-port scan
-- (task-11/migration 0064): network_port is node-local by design (ADR-0050
-- port-routing — the proxy dials 172.17.0.1:<port> on its OWN node), so the
-- scan for a free port must be scoped to the node the attaching server lives
-- on, not the whole fleet (servers_network_port_per_node_idx enforces this at
-- the DB level).
-- name: UsedNetworkPortsOnNode :many
SELECT network_port FROM servers
WHERE network_port > 0 AND node_id = sqlc.arg(node_id) ORDER BY network_port;

-- SetServerNetworkPort is AttachServerToNetwork's write step: sets
-- network_id/public_join_disabled/network_port together inside the
-- allocation transaction. A concurrent attach racing for the same port ON THE
-- SAME NODE hits the servers_network_port_per_node_idx partial unique index
-- (migration 0064; was servers_network_port_idx/0054 before network_port
-- became node-local) and the store method retries with a fresh scan.
-- name: SetServerNetworkPort :exec
UPDATE servers SET
  network_id = sqlc.arg(network_id),
  public_join_disabled = sqlc.arg(public_join_disabled),
  network_port = sqlc.arg(network_port),
  updated_at = now()
WHERE id = sqlc.arg(id);

-- UsedExternalBackendPorts backs SetExternalBackend's min-free-port scan
-- (external-backend task-1, migration 0056): every currently-allocated
-- external_backend_port across ALL servers (global partial unique index, one
-- public port space per node — same shape as UsedNetworkPorts/0054).
-- name: UsedExternalBackendPorts :many
SELECT external_backend_port FROM servers WHERE external_backend_port > 0;

-- SetExternalBackendPort is SetExternalBackend's write step inside the
-- allocation transaction. A concurrent enable racing for the same port hits
-- the servers_external_backend_port_idx partial unique index (migration 0056)
-- and the store method retries with a fresh scan.
-- name: SetExternalBackendPort :exec
UPDATE servers SET external_backend_port = sqlc.arg(external_backend_port), updated_at = now() WHERE id = sqlc.arg(id);

-- ClearExternalBackendPort releases the port on disable (idempotent — safe to
-- call on a server that was never enabled).
-- name: ClearExternalBackendPort :exec
UPDATE servers SET external_backend_port = 0, updated_at = now() WHERE id = sqlc.arg(id);

-- MarkServerNodeMoved stamps node_moved_at = now() on a server the rebalancer
-- just relocated to a new node (migration 0060). Read back by the rebalancer's
-- serverCooldown check so a server that just moved isn't picked as a
-- candidate again right away.
-- name: MarkServerNodeMoved :exec
UPDATE servers SET node_moved_at = now(), updated_at = now() WHERE id = $1;

-- MarkServerRegionChanged stamps region_changed_at = now() on a server whose
-- REGION just changed (migration 0077, ADR-0079). Read back by
-- ChangeServerRegion's 24h cooldown gate. Deliberately does not touch
-- node_moved_at: see the migration's comment.
-- name: MarkServerRegionChanged :exec
UPDATE servers SET region_changed_at = now(), updated_at = now() WHERE id = $1;

-- ---- server_tick_minutes (migration 0062: minute buckets of tick health) ----

-- UpsertTickMinute writes one aggregated minute for a server. This comment
-- used to say the aggregator re-aggregates the current, still-open minute on
-- every poll; that stopped being true in Task 6, which deliberately aggregates
-- only CLOSED minutes (serverstats.BucketWriter.Run explains why: a bucket
-- built from a fraction of a minute permanently understates its own sample
-- count). In the steady state there is exactly one write per minute.
--
-- ON CONFLICT DO UPDATE is therefore not a de-duplicator for a re-flushed open
-- minute. It carries a different and now load-bearing guarantee:
-- BucketWriter.catchUp re-walks missed closed minutes after a delayed or
-- dropped ticker tick, and its safety argument is precisely that re-writing a
-- minute which already has a row is a harmless no-op. Drop the idempotence
-- here and catch-up would have to ask which minutes already exist, or start
-- failing on the primary key.
-- name: UpsertTickMinute :exec
INSERT INTO server_tick_minutes (server_id, minute, tps, mspt_mean, mspt_p95, players, lagging, samples)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (server_id, minute) DO UPDATE SET
    tps = EXCLUDED.tps, mspt_mean = EXCLUDED.mspt_mean, mspt_p95 = EXCLUDED.mspt_p95,
    players = EXCLUDED.players, lagging = EXCLUDED.lagging, samples = EXCLUDED.samples;

-- ListTickMinutesSince feeds the 24h history chart (Task 10) and the history
-- RPC (Task 7): every bucket for one server at or after a window start,
-- oldest first so the caller can plot left-to-right without re-sorting.
--
-- $3 bounds the row count. The caller passes a bound derived from the window
-- it asked for (api.tickHistoryRowCap), and the primary key
-- (server_id, minute) means a correct table can never hold more rows than
-- there are minutes in that window — so this LIMIT cannot truncate real data.
-- It exists so that one request can never turn into an unbounded response if
-- that assumption is ever wrong, and so the worst case is a stated number
-- rather than "however many rows are in the table".
-- name: ListTickMinutesSince :many
SELECT * FROM server_tick_minutes
WHERE server_id = $1 AND minute >= $2 ORDER BY minute ASC LIMIT $3;

-- PruneTickMinutes deletes buckets older than the retention window (days),
-- mirroring PrunePlayerSamples' days-based signature.
-- name: PruneTickMinutes :exec
DELETE FROM server_tick_minutes WHERE minute < now() - make_interval(days => $1::int);

-- ---- contributions (credits for links/content; manual review) ----

-- name: InsertContribution :one
INSERT INTO contributions (id, account_id, kind, url, url_norm, note, reward_micros)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: ListContributionsByAccount :many
SELECT * FROM contributions WHERE account_id = $1 ORDER BY created_at DESC LIMIT $2;

-- name: ListPendingContributions :many
SELECT * FROM contributions WHERE status = 'pending' ORDER BY created_at ASC LIMIT $1;

-- name: GetContribution :one
SELECT * FROM contributions WHERE id = $1;

-- Caps count pending AND approved for the current UTC calendar month: a
-- submitted row is a promise to pay, so it must occupy the ceiling.
-- The boundary MUST round-trip back to timestamptz: `now() AT TIME ZONE 'UTC'`
-- yields a timestamp WITHOUT time zone, and comparing that against a timestamptz
-- column casts it back using the SESSION TimeZone, not UTC — which silently
-- moves the window by the session's offset and mis-sizes the ceiling. Same form
-- as MonthSpend (the spend-cap query) elsewhere in this file.
-- name: SumContributionMicrosByAccountThisMonth :one
SELECT COALESCE(sum(reward_micros), 0)::bigint FROM contributions
WHERE account_id = $1 AND status IN ('pending', 'approved')
  AND created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';

-- name: SumContributionMicrosThisMonth :one
SELECT COALESCE(sum(reward_micros), 0)::bigint FROM contributions
WHERE status IN ('pending', 'approved')
  AND created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';

-- Every status counts, rejected included: this caps how many times an account
-- may submit in a UTC calendar month, not what it is owed.
-- name: CountContributionsThisMonth :one
SELECT count(*)::bigint FROM contributions
WHERE account_id = $1
  AND created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';

-- Approve/reject are guarded by status='pending' so a double click is a
-- no-op (execrows = 0) and cannot pay twice.
-- name: ApproveContribution :execrows
UPDATE contributions SET status = 'approved', reward_micros = $2, reviewed_by = $3, reviewed_at = now()
WHERE id = $1 AND status = 'pending';

-- name: RejectContribution :execrows
UPDATE contributions SET status = 'rejected', reward_micros = 0, reject_reason = $2, reviewed_by = $3, reviewed_at = now()
WHERE id = $1 AND status = 'pending';

-- ---- server_diagnostics (migration 0071: one row per lag diagnosis) ----

-- name: InsertDiagnostic :exec
INSERT INTO server_diagnostics (
    id, server_id, node_id, core_type, mc_version, kind, depth,
    throttled_pct, gc_wall_pct, heap_used_bytes, heap_max_bytes,
    ticking_entities, loaded_chunks,
    platform_absent, content_absent, platform_detail, content_detail,
    window_seconds
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18);

-- ListDiagnostics feeds the panel's card: newest first, because the owner
-- opens it to look at what just happened.
-- name: ListDiagnostics :many
SELECT * FROM server_diagnostics
WHERE server_id = $1 ORDER BY created_at DESC LIMIT $2;

-- name: GetDiagnostic :one
SELECT * FROM server_diagnostics WHERE id = $1;

-- LatestDiagnosticAt backs the per-server cooldown (spec §5). Returns no row
-- when the server has never been diagnosed.
-- name: LatestDiagnosticAt :one
SELECT created_at FROM server_diagnostics
WHERE server_id = $1 ORDER BY created_at DESC LIMIT 1;

-- name: PruneDiagnostics :exec
DELETE FROM server_diagnostics WHERE created_at < now() - make_interval(days => $1::int);

-- name: AccountDiscount :one
-- Partner discount (ADR-0076). Raw stored values — callers decide "effective"
-- with EffectiveDiscountBps(bps, until, now).
SELECT discount_bps, discount_until, discount_note FROM accounts WHERE id = $1;

-- name: SetAccountDiscount :exec
UPDATE accounts
SET discount_bps = sqlc.arg(discount_bps),
    discount_until = sqlc.narg(discount_until),
    discount_note = sqlc.arg(discount_note)
WHERE id = sqlc.arg(id);

-- name: ListActiveDiscounts :many
-- Accounts whose discount applies at `now`: bps > 0 and not yet expired. The
-- billers call this once per sweep and index the result by account.
SELECT id, discount_bps FROM accounts
WHERE discount_bps > 0
  AND (discount_until IS NULL OR discount_until > sqlc.arg(now)::timestamptz);

-- name: ListDiscountsExpiringBetween :many
-- Discounts whose expiry falls in (from_ts, to_ts]. Used by the expiry sweep
-- for both the 14-day warning (from=now, to=now+14d) and the "ended" notice
-- (from=now-7d, to=now). bps stays > 0 after expiry, so ended rows still match.
SELECT id, discount_bps, discount_until, discount_note FROM accounts
WHERE discount_bps > 0 AND discount_until IS NOT NULL
  AND discount_until > sqlc.arg(from_ts)::timestamptz
  AND discount_until <= sqlc.arg(to_ts)::timestamptz
ORDER BY discount_until;

-- name: AddServerDomain :one
INSERT INTO server_domains (domain, server_id, account_id, state)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListServerDomains :many
SELECT * FROM server_domains WHERE server_id = $1 ORDER BY created_at;

-- name: ListAllServerDomains :many
SELECT * FROM server_domains ORDER BY server_id, created_at;

-- name: RemoveServerDomain :exec
DELETE FROM server_domains WHERE server_id = $1 AND domain = $2;

-- name: SetServerDomainState :exec
-- verified_at is stamped only on the FIRST transition into 'verified'
-- (verified_at IS NULL) -- see internal/store/domains.go's doc on
-- SetServerDomainState. Task 6's re-verification sweep writes this on every
-- pass, including steady-state "still verified" passes to keep
-- last_checked_at honest; without the IS NULL guard that would restamp
-- verified_at every tick and destroy "when did this domain first verify".
-- server_id = $4 closes a release/re-claim race: the sweep snapshots a
-- row's server_id at the top of its pass, and if the domain is released and
-- re-claimed by a DIFFERENT server before this write lands, the WHERE
-- clause must fail closed (no row matches) rather than let the old owner's
-- verdict land on the new owner's row.
UPDATE server_domains
   SET state = $2,
       last_error = $3,
       last_checked_at = now(),
       verified_at = CASE WHEN $2 = 'verified' AND verified_at IS NULL THEN now() ELSE verified_at END
 WHERE domain = $1 AND server_id = $4;

-- name: CountServerDomains :one
SELECT count(*) FROM server_domains WHERE server_id = $1;

-- ── server_names (ADR-0083) ─────────────────────────────────────────────────

-- name: InsertPrimaryName :exec
INSERT INTO server_names (name, server_id, kind) VALUES (sqlc.arg(id), sqlc.arg(id), 'primary');

-- name: GetServerName :one
SELECT name, server_id, kind, expires_at FROM server_names WHERE name = $1;

-- name: GetServerNameForUpdate :one
SELECT name, server_id, kind, expires_at FROM server_names WHERE name = $1 FOR UPDATE;

-- name: WaitServerRowSettled :exec
-- Blocks while another transaction key-locks the row (a rename's UPDATE of
-- servers.id, a delete) and returns once it ends; an absent row returns at once.
SELECT 1 FROM servers WHERE id = $1 FOR KEY SHARE;

-- name: DeleteServerName :exec
DELETE FROM server_names WHERE name = $1;

-- name: GetServerForUpdate :one
-- Row-locks a server for the two writers of its name set (ADR-0083, final
-- review C1): RenameServer builds the new alias list from this row, and
-- ReleaseNameHold drops a released name's aliases from it. Both take it FIRST,
-- so they serialize on the server row and neither writes from a stale read.
SELECT * FROM servers WHERE id = $1 FOR UPDATE;

-- name: LockExpiredHoldOf :one
-- The hold ReleaseNameHold may release: STILL a hold, STILL expired, and STILL
-- the given server's (a rename re-keys it by cascade; a return-to-own-hold
-- rename turns it into a primary). Row-locked until the release commits.
SELECT name FROM server_names
WHERE name = sqlc.arg(name) AND server_id = sqlc.arg(server_id) AND kind = 'hold' AND expires_at <= now()
FOR UPDATE;

-- name: RenamePrimaryName :execrows
-- 0 rows means this server has no primary row yet (rollout window: created
-- before migration 0079's backfill ran, or backfill hasn't reached it) —
-- RenameServer falls back to InsertPrimaryName for NewID in the same tx.
UPDATE server_names SET name = sqlc.arg(new_name) WHERE server_id = sqlc.arg(server_id) AND kind = 'primary';

-- name: InsertHoldName :exec
INSERT INTO server_names (name, server_id, kind, expires_at) VALUES ($1, $2, 'hold', $3);

-- name: ListLiveHolds :many
SELECT name, server_id, expires_at FROM server_names
WHERE server_id = $1 AND kind = 'hold' AND expires_at > now()
ORDER BY expires_at;

-- name: ListExpiredHolds :many
SELECT name, server_id, expires_at FROM server_names
WHERE kind = 'hold' AND expires_at <= now()
ORDER BY expires_at;

-- name: BackfillPrimaryNames :execrows
INSERT INTO server_names (name, server_id, kind)
SELECT s.id, s.id, 'primary' FROM servers s
WHERE NOT EXISTS (SELECT 1 FROM server_names n WHERE n.server_id = s.id AND n.kind = 'primary')
ON CONFLICT (name) DO NOTHING;

-- name: RenameServerRow :one
UPDATE servers
SET id = sqlc.arg(new_id), hostname = sqlc.arg(hostname), container = sqlc.arg(container),
    hostname_aliases = sqlc.arg(hostname_aliases), renamed_at = sqlc.arg(renamed_at), updated_at = now()
WHERE id = sqlc.arg(old_id)
RETURNING *;

-- name: RekeyServerAudit :exec
UPDATE server_audit SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: RekeyServerEvents :exec
UPDATE server_events SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: RekeyServerDiagnostics :exec
UPDATE server_diagnostics SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: RekeyServerPlayerSamples :exec
UPDATE server_player_samples SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: RekeyServerTickMinutes :exec
UPDATE server_tick_minutes SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: RekeyNotifications :exec
UPDATE notifications SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: RekeyPendingInviteScopes :exec
-- A pending invite's server scope (ADR-0077) is a snapshot of ids: accepted
-- after a rename, it must grant the renamed server, and a dead namesake's
-- pending scope must move aside with its history rather than grant the server
-- that now carries the name (final review M1). Accepted invites keep their
-- snapshot — it is history; the members they created are server_members
-- rows, re-keyed by the FK cascade.
UPDATE account_invites
   SET scoped_server_ids = array_replace(scoped_server_ids, sqlc.arg(from_id)::text, sqlc.arg(to_id)::text)
 WHERE accepted_at IS NULL AND sqlc.arg(from_id)::text = ANY(scoped_server_ids);

-- name: RekeyGuildBrokenDedup :exec
-- guild_broken:<id> (spec §3) is a bare notifications.dedup_key, not caught by
-- RekeyNotifications' server_id UPDATE above. Unbounded lifetime (no day
-- suffix): a dead namesake's row must move to the archive id too, or the new
-- owner's own guild_binding_broken insert would collide on notifications_dedup
-- and silently drop their notification.
UPDATE notifications SET dedup_key = 'guild_broken:' || sqlc.arg(new_id)::text
WHERE dedup_key = 'guild_broken:' || sqlc.arg(old_id)::text;

-- name: RekeyLedgerServer :exec
UPDATE ledger SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: RekeyWebhookEvent :exec
UPDATE webhook_events SET event_id = sqlc.arg(to_event) WHERE event_id = sqlc.arg(from_event);

-- name: RekeyLedgerNote :exec
UPDATE ledger SET note = sqlc.arg(to_note) WHERE note = sqlc.arg(from_note);

-- name: ClearBackupPaths :exec
-- 39 of 536 production rows (2026-09-21) store an absolute path with the
-- server id inside it. After a rename moves the backup dir those paths point
-- nowhere; an empty path makes backup.Manager.resolvePath fall back to the
-- convention <backupRoot>/<serverID>/<id>.tar.gz — the only place backups
-- are ever written (internal/backup/backup.go:155-167).
UPDATE backups SET path = '' WHERE server_id = $1;

-- ── server_rename_intents (ADR-0083, Task 16b) ──────────────────────────────

-- name: InsertRenameIntent :execrows
-- 1 row: inserted, or the SAME pair re-written (its node, account and start
-- time become this attempt's). 0 rows: old_id already has an intent to another
-- name. Another old_id with this new_id fails the UNIQUE(new_id) constraint.
INSERT INTO server_rename_intents (old_id, new_id, node_id, account_id)
VALUES (sqlc.arg(old_id), sqlc.arg(new_id), sqlc.arg(node_id), sqlc.arg(account_id))
ON CONFLICT (old_id) DO UPDATE SET node_id = EXCLUDED.node_id, account_id = EXCLUDED.account_id, started_at = now()
WHERE server_rename_intents.new_id = EXCLUDED.new_id;

-- name: DeleteRenameIntent :exec
-- By the PAIR: a retried delete of a finished rename must not remove a newer
-- rename's intent for the same server.
DELETE FROM server_rename_intents WHERE old_id = sqlc.arg(old_id) AND new_id = sqlc.arg(new_id);

-- name: ListRenameIntents :many
SELECT old_id, new_id, node_id, account_id, started_at FROM server_rename_intents ORDER BY started_at, old_id;

-- ── AI assistant (ADR-0099) ────────────────────────────────────────────────

-- name: CreateAssistantThread :exec
INSERT INTO assistant_threads (id, server_id, account_id, user_id, provider, model)
VALUES (sqlc.arg(id), sqlc.arg(server_id), sqlc.arg(account_id), sqlc.arg(user_id), sqlc.arg(provider), sqlc.arg(model));

-- name: LatestOpenAssistantThread :one
SELECT * FROM assistant_threads
WHERE server_id = sqlc.arg(server_id) AND user_id = sqlc.arg(user_id) AND closed_at IS NULL
ORDER BY last_at DESC LIMIT 1;

-- name: GetAssistantThread :one
SELECT * FROM assistant_threads WHERE id = sqlc.arg(id);

-- name: CloseAssistantThread :exec
UPDATE assistant_threads SET closed_at = now() WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND closed_at IS NULL;

-- name: ListAssistantMessages :many
SELECT * FROM assistant_messages WHERE thread_id = sqlc.arg(thread_id) ORDER BY seq;

-- name: AppendAssistantMessage :exec
INSERT INTO assistant_messages (thread_id, seq, role, raw, display, input_tokens, output_tokens, cache_write_tokens, cache_read_tokens, cost_micros)
VALUES (sqlc.arg(thread_id), sqlc.arg(seq), sqlc.arg(role), sqlc.arg(raw), sqlc.arg(display), sqlc.arg(input_tokens), sqlc.arg(output_tokens), sqlc.arg(cache_write_tokens), sqlc.arg(cache_read_tokens), sqlc.arg(cost_micros));

-- name: TouchAssistantThread :exec
UPDATE assistant_threads SET last_at = now() WHERE id = sqlc.arg(id);

-- name: AddAssistantUsage :exec
INSERT INTO assistant_usage (account_id, month_key, input_tokens, output_tokens, cache_write_tokens, cache_read_tokens, cost_micros, turns)
VALUES (sqlc.arg(account_id), sqlc.arg(month_key), sqlc.arg(input_tokens), sqlc.arg(output_tokens), sqlc.arg(cache_write_tokens), sqlc.arg(cache_read_tokens), sqlc.arg(cost_micros), sqlc.arg(turns))
ON CONFLICT (account_id, month_key) DO UPDATE SET
  input_tokens       = assistant_usage.input_tokens + EXCLUDED.input_tokens,
  output_tokens      = assistant_usage.output_tokens + EXCLUDED.output_tokens,
  cache_write_tokens = assistant_usage.cache_write_tokens + EXCLUDED.cache_write_tokens,
  cache_read_tokens  = assistant_usage.cache_read_tokens + EXCLUDED.cache_read_tokens,
  cost_micros        = assistant_usage.cost_micros + EXCLUDED.cost_micros,
  turns              = assistant_usage.turns + EXCLUDED.turns,
  updated_at         = now();

-- name: AssistantMonthCost :one
SELECT coalesce((SELECT cost_micros FROM assistant_usage WHERE account_id = sqlc.arg(account_id) AND month_key = sqlc.arg(month_key)), 0)::bigint;

-- name: AssistantPlatformMonthCost :one
-- All accounts together — the platform cap (assistant.platformMonthCapMicros).
SELECT coalesce(sum(cost_micros), 0)::bigint FROM assistant_usage WHERE month_key = sqlc.arg(month_key);

-- name: MarkAssistantThreadEscalated :exec
UPDATE assistant_threads SET escalated_at = now() WHERE id = sqlc.arg(id) AND escalated_at IS NULL;

-- name: SetAssistantThreadSolved :exec
UPDATE assistant_threads SET solved = sqlc.arg(solved) WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: DeleteAssistantThreadsIdleSince :execrows
DELETE FROM assistant_threads WHERE last_at < sqlc.arg(before);

-- name: DeleteAssistantThread :exec
-- The owner deletes a conversation before retention does (spec §4). By user:
-- one member cannot delete another member's thread.
DELETE FROM assistant_threads WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: MonthConsumption :one
-- MonthSpend (выше) считает только 'accrual' — flat-аккаунт вышел бы с нулём и
-- получил бы минимальный бюджет, хотя flat 16 ГБ — это ICP.
SELECT coalesce(sum(-amount_micros), 0)::bigint
FROM ledger
WHERE account_id = $1 AND kind IN ('accrual', 'flat')
  AND ts >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';

-- name: AdminListAssistantThreads :many
SELECT t.*, coalesce(sum(m.cost_micros), 0)::bigint AS cost_micros, count(m.seq)::int AS messages
FROM assistant_threads t LEFT JOIN assistant_messages m ON m.thread_id = t.id
GROUP BY t.id ORDER BY t.last_at DESC LIMIT sqlc.arg(lim);

-- name: RekeyAssistantThreadsServer :exec
-- A rename (ADR-0083) must move an open thread with its server: after the
-- rename LatestOpenAssistantThread looks up the NEW id, and a thread whose
-- server_id still names the old id would look abandoned. Called from
-- names.go's rekeyHistory alongside the other non-FK server_id columns.
UPDATE assistant_threads SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- ── AI assistant S2: actions (undo journal + pending approvals) ──────────────

-- name: InsertAssistantAction :exec
INSERT INTO assistant_actions (id, thread_id, turn_id, server_id, account_id, user_id, tool, status, request, before, summary, diff, reason, expires_at, reported_at)
VALUES (sqlc.arg(id), sqlc.arg(thread_id), sqlc.arg(turn_id), sqlc.arg(server_id), sqlc.arg(account_id), sqlc.arg(user_id),
        sqlc.arg(tool), sqlc.arg(status), sqlc.arg(request), sqlc.narg(before), sqlc.arg(summary), sqlc.arg(diff), sqlc.arg(reason), sqlc.arg(expires_at), now());

-- name: ResolveAssistantAction :execrows
-- Moves an action to its next status. from_status guards the transition so two
-- racing clicks (Apply twice, Undo twice) cannot both win; the caller checks
-- the row count.
UPDATE assistant_actions SET status = sqlc.arg(status),
  before = coalesce(sqlc.narg(before), before),
  after = coalesce(sqlc.narg(after), after),
  result = sqlc.arg(result),
  resolved_at = now(),
  -- by_owner: the owner changed this outside the chat, so the model must be
  -- told at the start of its next turn.
  reported_at = CASE WHEN sqlc.arg(by_owner)::bool THEN NULL ELSE reported_at END,
  expires_at = coalesce(sqlc.narg(expires_at), expires_at)
WHERE id = sqlc.arg(id) AND status = sqlc.arg(from_status);

-- name: ClaimAssistantAction :execrows
-- Atomically takes an action out of from_status into a transient status so only
-- one Apply/Undo runs it.
UPDATE assistant_actions SET status = sqlc.arg(status), resolved_at = now()
WHERE id = sqlc.arg(id) AND status = sqlc.arg(from_status) AND expires_at > now();

-- name: GetAssistantAction :one
SELECT * FROM assistant_actions WHERE id = sqlc.arg(id);

-- name: ListAssistantActions :many
SELECT * FROM assistant_actions WHERE thread_id = sqlc.arg(thread_id) ORDER BY created_at, id;

-- name: ExpireAssistantActions :execrows
UPDATE assistant_actions SET status = 'expired', resolved_at = now(), reported_at = NULL
WHERE status = 'pending' AND expires_at <= now();

-- name: TakeUnreportedAssistantActions :many
-- What changed outside the chat since the model last heard, marked told in the
-- same statement so two turns cannot both report it.
UPDATE assistant_actions SET reported_at = now()
WHERE server_id = sqlc.arg(server_id) AND user_id = sqlc.arg(user_id) AND reported_at IS NULL
RETURNING *;

-- name: ListAssistantTurnActions :many
SELECT * FROM assistant_actions WHERE turn_id = sqlc.arg(turn_id) ORDER BY created_at, id;

-- name: ListUndoableAssistantActions :many
SELECT * FROM assistant_actions
WHERE server_id = sqlc.arg(server_id) AND user_id = sqlc.arg(user_id)
  AND status = 'applied' AND before IS NOT NULL AND expires_at > now()
ORDER BY created_at DESC LIMIT 50;

-- name: SettleStuckAssistantActions :execrows
-- A crash between the journal and the change leaves 'applying'/'undoing'
-- forever (final review I7). After 15 minutes nothing is still running them:
-- say so on the card instead of "Applying…" for good.
UPDATE assistant_actions SET
  status = CASE status WHEN 'applying' THEN 'failed' ELSE 'applied' END,
  result = CASE status
    WHEN 'applying' THEN 'interrupted before it was confirmed — check the server: the change may or may not have been made'
    ELSE 'the undo was interrupted — check the server before trying again' END,
  resolved_at = now(), reported_at = NULL
WHERE status IN ('applying', 'undoing') AND coalesce(resolved_at, created_at) < now() - interval '15 minutes';

-- name: RekeyAssistantActionsServer :exec
-- Same reason as RekeyAssistantThreadsServer: Undo/Apply of an action taken
-- before a rename must address the server by its new id.
UPDATE assistant_actions SET server_id = sqlc.arg(to_id) WHERE server_id = sqlc.arg(from_id);

-- name: SetSignupUTMIfEmpty :exec
-- First touch wins: never overwrites tags already recorded for the account.
UPDATE accounts
SET utm_source = sqlc.narg(utm_source), utm_medium = sqlc.narg(utm_medium), utm_campaign = sqlc.narg(utm_campaign)
WHERE id = sqlc.arg(id) AND utm_source IS NULL AND utm_medium IS NULL AND utm_campaign IS NULL;

-- name: InsertTickWaitReport :exec
INSERT INTO tickwait_reports (
  id, delete_token_hash, plugin_version, host_label, plan_label, server_software,
  mc_version, cpu_model, fleet_node_id, fleet_region, window_start, window_end, minutes, payload
) VALUES (
  sqlc.arg(id), sqlc.arg(delete_token_hash), sqlc.arg(plugin_version), sqlc.arg(host_label),
  sqlc.arg(plan_label), sqlc.arg(server_software), sqlc.arg(mc_version), sqlc.arg(cpu_model),
  sqlc.narg(fleet_node_id), sqlc.arg(fleet_region), sqlc.arg(window_start), sqlc.arg(window_end),
  sqlc.arg(minutes), sqlc.arg(payload)
);

-- name: GetTickWaitReport :one
SELECT id, created_at, plugin_version, host_label, plan_label, server_software, mc_version,
       cpu_model, fleet_node_id, fleet_region, window_start, window_end, minutes, payload
FROM tickwait_reports WHERE id = sqlc.arg(id);

-- name: GetTickWaitDeleteTokenHash :one
SELECT delete_token_hash FROM tickwait_reports WHERE id = sqlc.arg(id);

-- name: DeleteTickWaitReport :execrows
-- Only the holder of the delete token (handed to the uploader once) removes a report.
DELETE FROM tickwait_reports WHERE id = sqlc.arg(id) AND delete_token_hash = sqlc.arg(delete_token_hash);

-- name: ListFeaturedTickWaitReports :many
-- The "measured on TrueTick" section of /tickwait: only reports an operator marked as our
-- own measurement (featured_at), newest first. An upload merely coming from a node address
-- isn't enough — customers' servers share those addresses.
SELECT id, created_at, plugin_version, host_label, plan_label, server_software, mc_version,
       cpu_model, fleet_node_id, fleet_region, window_start, window_end, minutes, payload
FROM tickwait_reports WHERE featured_at IS NOT NULL
ORDER BY featured_at DESC LIMIT sqlc.arg(max_rows);

-- name: TickWaitReportsBytes :one
-- Total size of the table, for the upload endpoint's storage ceiling.
SELECT pg_total_relation_size('tickwait_reports')::bigint;

-- name: AccountCreatedAt :one
-- When the account was created — the EMERALD promo (2026-11-05) is for
-- accounts created on or after its start only.
SELECT created_at FROM accounts WHERE id = $1;

-- name: ListVerifiedUsersForNotice :many
-- The users with these ids and a verified email, with their account: a
-- follow-up notice (announce-reopen) reaches everyone the first one reached,
-- even after they deleted their servers.
SELECT u.id, u.email, u.account_id FROM users u
WHERE u.email_verified AND u.id = ANY(sqlc.arg(ids)::text[])
ORDER BY u.id;

-- name: CountServersByPlan :one
-- How many servers are on this plan (announce-reopen refuses to say "free
-- servers have been removed" while any free server remains).
SELECT count(*) FROM servers WHERE plan = $1;
