# TrueTick API Reference

The TrueTick API enables programmatic management of Minecraft servers. Base URL: `https://api.truetick.gg`

## Authentication

All API requests require the `x-api-key` header:

```bash
curl -H "x-api-key: ttk_your_key" https://api.truetick.gg/v1/servers
```

API keys start with `ttk_` and are created in the dashboard at [truetick.gg/dashboard/api-keys](https://truetick.gg/dashboard/api-keys).

### Scope Catalog

API keys are granted specific scopes that restrict which operations they can perform:

| Scope | Operations |
|-------|-----------|
| `servers:read` | List, inspect, and get metrics for servers; list regions; check capacity |
| `servers:write` | Create, start, stop, restart, delete servers; update version, MOTD, properties; manage mods |
| `console` | Execute RCON commands on running servers |
| `files:read` | List and read files on servers |
| `files:write` | Write and delete files on servers |
| `backups` | Create, list, restore, and delete server backups |
| `billing:read` | View wallet balance and ledger history |

### App Tokens (Sign in with TrueTick)

A second, narrower credential exists alongside `ttk_` API keys: **app tokens** (`tta_`), minted
for a third-party app — a launcher, a bot, a companion dashboard — acting on behalf of one
signed-in user, via the device-authorization flow
([ADR-0084](../decisions/ADR-0084-sign-in-with-truetick-app-tokens.md); full walkthrough with
`curl` and SDK examples — [Sign in with TrueTick](https://docs.truetick.gg/guides/sign-in-with-truetick)).

An app token is not account-scoped, isn't self-serve, and goes in `Authorization: Bearer`, not
`x-api-key`:

```bash
curl -H "Authorization: Bearer tta_your_token" https://api.truetick.gg/v1/me/servers
```

It carries its own scope, separate from the `ttk_` catalog above:

| Scope | Operations |
|-------|-----------|
| `servers:list` | List servers the signed-in user owns or has been invited to (`GET /v1/me/servers`, returns `{my, shared}`) |

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/whoami` | — (any valid `tta_`) | Identity of the signed-in user (same path as the `x-api-key` form above) |
| `GET` | `/v1/me/servers` | `servers:list` | Servers the user owns (`my`) or has access to on another account (`shared`) |

That's the entire reachable surface for a `tta_` token — every other endpoint in this reference
returns `403 forbidden` regardless of the scope it was granted; there is no escalation path to
the rest of the API. `client_id` registration has no self-serve endpoint — email
`support@truetick.gg` with your app's name, homepage URL, and the scopes you need.

### Rate Limiting

API requests are rate limited to **120 requests per minute** per key. Exceeding this limit returns HTTP 429 (Too Many Requests).

---

## Endpoints

### Authentication & Account

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `POST` | `/v1/auth/signup` | — | Create a new account (email + password; `emailVerified` depends on config) |
| `POST` | `/v1/auth/login` | — | Log in (returns account metadata) |
| `POST` | `/v1/auth/verify` | — | Verify email with token |
| `POST` | `/v1/auth/resend-verification` | — | Resend verification email |
| `POST` | `/v1/auth/change-password` | — | Change account password |
| `GET` | `/v1/whoami` | — | Get current account info and account ID |
| `GET` | `/v1/accounts/{accountId}/security` | — | Get account role + session epoch (for re-validation) |

### Servers

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/servers?account_id={id}` | `servers:read` | List all servers for an account |
| `GET` | `/v1/servers/{id}` | `servers:read` | Get server details |
| `POST` | `/v1/servers` | `servers:write` | Create a new server |
| `POST` | `/v1/servers/{id}:start` | `servers:write` | Start a stopped server |
| `POST` | `/v1/servers/{id}:stop` | `servers:write` | Stop a running server |
| `POST` | `/v1/servers/{id}:restart` | `servers:write` | Restart a running server |
| `DELETE` | `/v1/servers/{id}` | `servers:write` | Permanently delete a server |
| `POST` | `/v1/servers/{id}:set-version` | `servers:write` | Update server type/version |
| `POST` | `/v1/servers/{id}:set-properties` | `servers:write` | Update server.properties keys + idle timeout |
| `POST` | `/v1/servers/{id}:set-motd` | `servers:write` | Set Message of the Day |
| `POST` | `/v1/servers/{id}:set-plan` | `servers:write` | Change billing plan (metered/flat) |
| `POST` | `/v1/servers/{id}:set-alert-webhook` | `servers:write` | Set Discord alert webhook URL |
| `POST` | `/v1/servers/{id}:set-public-status` | `servers:write` | Enable/disable public status page |
| `POST` | `/v1/servers/{id}:reset-world` | `servers:write` | Reset server world (while stopped) |
| `POST` | `/v1/servers/{id}:retry-install` | `servers:write` | Retry failed modpack installation |
| `GET` | `/v1/templates` | `servers:read` | List all available server templates |
| `POST` | `/v1/templates/{id}:create` | `servers:write` | Create a server from template; derive hostname from `name` in request body |

### Server Metrics

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/servers/{id}/metrics` | `servers:read` | Get live TPS, MSPT, player count + historical series. `tps` is only a reading when `tpsSource` is `TPS_SOURCE_MEASURED`/`TPS_SOURCE_CORE`; under `TPS_SOURCE_UNSPECIFIED` it is a zero value, not a measured zero |
| `GET` | `/v1/servers/{id}/tick-history?hours={n}` | `servers:read` | One-minute buckets of tick health (`tps`, `msptMean`, `msptP95`, `players`, `lagging`, `samples`). `hours` is clamped server-side to `[1, 720]` and defaults to 24; the response's own `hours` reports the window applied. Minutes with no measurement have **no row** — a gap is a gap, never a zero |
| `GET` | `/v1/capacity` | `servers:read` | Get node-wide capacity snapshot (CPU, RAM, active servers) |
| `GET` | `/v1/servers/{id}/capacity` | `servers:read` | Capacity of the node **this server** lives on — `/v1/capacity` above is always the control node's own snapshot, which is the wrong number for a server on any other node. Disk fields are filled only when that node is the local one; for a remote node they stay `0`, which the panel renders "—". Returns `FAILED_PRECONDITION` when the node's snapshot is unavailable, rather than a zero snapshot that would read as "at capacity" |
| `GET` | `/v1/regions` | `servers:read` | List all regions with capacity |
| `GET` | `/v1/fleet-stats` | — | Public: fleet-wide aggregates (avg TPS, active servers, cores used) |
| `GET` | `/v1/public/servers/{slug}/status` | — | Public: server status page data (no auth required) |

### Console & RCON

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `POST` | `/v1/servers/{id}:command` | `console` | Execute RCON command on a running server |

### Logs

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/servers/{id}/logs?tail={n}&cursor={c}` | `servers:read` | Recent container log lines (snapshot). Returns `{lines, cursor, containerMissing}`; pass the returned `cursor` back to poll incrementally for new lines |
| `GET` | `/v1/servers/{id}/logs/stream?tail={n}` | `servers:read` | Live log stream over Server-Sent Events. Each `data:` event is one log line; `: ping` comment lines are heartbeats. Capped at 3 concurrent streams per key and 30 min per stream |

### Files

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/servers/{id}/files?path={path}` | `files:read` | List files in directory |
| `GET` | `/v1/servers/{id}/file?path={path}` | `files:read` | Read file contents (base64 encoded in response) |
| `GET` | `/v1/servers/{id}/file/stat?path={path}` | `files:read` | Measure a file or subtree. Returns `{files, dirs, bytes, truncated}`; `truncated` means the walk stopped early, so the counts are what it visited — report them as "more than N", never as an exact total |
| `POST` | `/v1/servers/{id}/file` | `files:write` | Write file (send content base64 encoded) |
| `POST` | `/v1/servers/{id}/file:delete` | `files:write` | Delete a file |

### Backups

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `POST` | `/v1/servers/{id}/backups` | `backups` | Create an on-demand backup |
| `GET` | `/v1/servers/{id}/backups` | `backups` | List backups for a server |
| `POST` | `/v1/servers/{id}/backups/{backupId}:restore` | `backups` | Restore a backup (stops server, overwrites data) |
| `POST` | `/v1/servers/{id}/backups/{backupId}:delete` | `backups` | Delete a backup |

### Mods & Plugins

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/servers/{id}/mods` | `servers:read` | List installed mods |
| `POST` | `/v1/servers/{id}/mods` | `servers:write` | Add a mod from Modrinth or CurseForge; `versionSpec` pins one build (an id from the versions list below). Adding an installed project again changes or clears its pin |
| `GET` | `/v1/servers/{id}/mods/versions?source={s}&project_id={p}` | `servers:read` | Builds of a project this server can pin — its loader and Minecraft version only, pre-releases included, newest first |
| `POST` | `/v1/servers/{id}/mods:remove` | `servers:write` | Remove a mod |
| `GET` | `/v1/catalog/modpacks?query={q}&platform={p}` | — | Search modpacks (public) |
| `GET` | `/v1/catalog/modpacks/{platform}/{project}/versions` | — | Get modpack versions (public) |
| `GET` | `/v1/catalog/projects?query={q}&platform={p}&server_type={t}&mc_version={v}` | — | Search mods/plugins (public) |

### Wallet & Billing

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/accounts/{accountId}/wallet` | `billing:read` | Get wallet balance (in microdollars) |
| `GET` | `/v1/accounts/{accountId}/ledger?limit=50` | `billing:read` | Get billing ledger entries |
| `POST` | `/v1/accounts/{accountId}/wallet:topup` | — | Top up wallet via Paddle (requires authenticated session) |
| `POST` | `/v1/accounts/{accountId}/wallet:redeem` | — | Redeem a promo code |

### API Keys

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/accounts/{accountId}/api-keys` | — | List all API keys for account |
| `POST` | `/v1/accounts/{accountId}/api-keys` | — | Create a new API key |
| `DELETE` | `/v1/accounts/{accountId}/api-keys/{id}` | — | Revoke an API key |

### Multi-Account (Members)

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `GET` | `/v1/my-accounts` | — | List all accounts the user is a member of |
| `GET` | `/v1/accounts/{accountId}/members` | — | List account members |
| `POST` | `/v1/accounts/{accountId}/invites` | — | Create an invite for a new member |
| `DELETE` | `/v1/accounts/{accountId}/members/{userId}` | — | Remove a member |
| `POST` | `/v1/accounts/{accountId}/members/{userId}:set-role` | — | Update member role (owner/admin/member) |
| `GET` | `/v1/accounts/{accountId}/invites` | — | List pending invites |
| `DELETE` | `/v1/accounts/{accountId}/invites/{token}` | — | Revoke an invite |
| `POST` | `/v1/invites:accept` | — | Accept an invite and join account |

### Discord Integration

| Method | Path | Scope | Description |
|--------|------|-------|-------------|
| `POST` | `/v1/accounts/{accountId}/discord/link-code` | — | Create a Discord link code |
| `GET` | `/v1/accounts/{accountId}/discord` | — | Get Discord link status |
| `POST` | `/v1/accounts/{accountId}/discord:unlink` | — | Unlink Discord account |

---

## Error Responses

API routes answer a refusal with the HTTP status mapped from the gRPC status behind it, and a JSON body
carrying that gRPC status: `code` is the numeric gRPC code (not the HTTP status), `message` the
server's own explanation, `details` a list of structured status details.

### Error Codes

| HTTP | gRPC `code` | Example `message` |
|------|-------------|-------------------|
| 400 | 3 `INVALID_ARGUMENT`, 9 `FAILED_PRECONDITION` | `top up your wallet to start this server` |
| 401 | 16 `UNAUTHENTICATED` | `invalid or missing api key` |
| 403 | 7 `PERMISSION_DENIED` | `api key not authorized for this operation`, `account mismatch` |
| 404 | 5 `NOT_FOUND` | Wrong ID or path, or a server owned by a different account |
| 409 | 6 `ALREADY_EXISTS`, 10 `ABORTED` | `that name is taken` |
| 429 | 8 `RESOURCE_EXHAUSTED` | `rate limit exceeded` (120 req/min per key), `node at capacity`, `server limit reached (N)` |
| 5xx | 13 `INTERNAL`, 14 `UNAVAILABLE`, 4 `DEADLINE_EXCEEDED`, 12 `UNIMPLEMENTED` | `internal error` |

### Example Error

```json
{ "code": 9, "message": "top up your wallet to start this server", "details": [] }
```

The unauthenticated onboarding endpoints (`/v1/public/signup`, `/v1/public/login`, `/v1/public/device/*`)
answer `{"error": "..."}` instead (with `Retry-After` when rate-limited), and the SSE log stream answers
one line of plain text. `/v1/public/servers/{slug}/status` is an API route like the rest and answers the
body above. The SDK wraps all of them in
`TrueTickError` (`status`, `code`, `message`, `grpcCode`, `retryAfter`, `details`); the full reference,
including which refusals are worth retrying, is [docs.truetick.gg/errors](https://docs.truetick.gg/errors).

---

## Common Patterns

### Account-Scoped Operations

When calling account-scoped endpoints (e.g., list servers, get wallet), you must pass the `account_id` query parameter or header. The API verifies your API key belongs to that account.

```bash
# Query parameter
GET /v1/servers?account_id=acc_xyz

# Get your own account_id from whoami
curl -H "x-api-key: ttk_…" https://api.truetick.gg/v1/whoami
```

### Parsing int64

The API uses JSON which encodes large integers (`ramMb`, `balanceMicros`, etc.) as **strings**. SDK clients automatically coerce to numbers; for raw HTTP, parse as:

```javascript
const server = await res.json();
const ramMb = Number(server.ramMb); // Convert string to number
```

### Pagination

List endpoints (servers, backups, ledger) support optional `limit` and `offset` query parameters:

```bash
GET /v1/accounts/acc_xyz/ledger?limit=50&offset=100
```

---

## Next Steps

- **Quickstart** — examples in SDK, CLI, curl, and MCP: [quickstart.md](quickstart.md)
- **SDK** — TypeScript client library: [sdk/README.md](../../sdk/README.md)
- **CLI** — command-line tool: [cli/README.md](../../cli/README.md)
- **MCP** — Claude Desktop integration: [mcp/README.md](../../mcp/README.md)
