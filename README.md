# TrueTick

TrueTick was a Minecraft server hosting service at truetick.gg. It ran servers in
North America and Europe from mid-2026 and shut down on December 1, 2026. This
repository is its full source code, published after the shutdown.

**Status: archived.** Nothing here is maintained, and issues and pull requests are
not watched. Fork it if it is useful to you.

## What it did

The idea was a host that is honest about resources:

- CPU and RAM limits were enforced per container, and capacity was checked before
  a server was created or woken, so the fleet could not be oversold.
- Customers saw live TPS, MSPT and player counts read from their own server over
  RCON. When the data was stale, the panel said so instead of showing a number.
- Billing was metered: a server that nobody was playing on went to sleep, and the
  next player who joined woke it up.

## How it is built

One Go binary (`cmd/controlplane`) plus a Next.js panel (`web/`).

- **API.** `proto/` is the source of truth (gRPC). The REST API is grpc-gateway on
  top of it. `internal/api` is the service layer and `internal/store` is Postgres
  (pgx + sqlc, goose migrations). A change goes `proto` → `buf generate` →
  `internal/api` → migration + `query.sql` → `sqlc generate` → `web/lib/api`.
- **Panel → API.** The browser never sees the API key. The panel calls REST only
  from server components and server actions, sending `x-api-key` and the
  `account_id` from a signed session. Ownership checks live in `internal/api`.
- **Data plane.** Plain Docker, no orchestrator. `internal/provision` starts
  `itzg/minecraft-server` containers with `--cpus`/`--memory` and a bind-mounted
  data directory. `internal/lifecycle` handles start, stop, readiness and capacity
  admission.
- **Wake-on-join and scale-to-zero.** `internal/proxy` and `internal/protocol`
  read the Minecraft handshake and wake a sleeping server. `internal/idle` stops
  empty ones.
- **Metrics.** `internal/serverstats` polls RCON for TPS, MSPT and players, with a
  staleness gate.
- **Money.** `internal/billing` ticks every 60 seconds and keeps a ledger in
  micro-dollars. `internal/payments` handles Paddle webhooks and credits top-ups
  idempotently.
- **Multiple regions.** `internal/cluster` and `internal/clustersvc` run agent
  nodes. A node's role comes from `mode`, `nodeId`, `region` and `cluster` in its
  config.

Other directories:

| Path | What it is |
| --- | --- |
| `cmd/` | The control plane and smaller tools (Discord bot, limbo generator, load test, eval harness) |
| `web/` | The customer panel and marketing site (Next.js) |
| `docs-site/` | The public developer docs |
| `sdk/`, `cli/`, `mcp/` | The `@truetick/sdk`, `@truetick/cli` and `@truetick/mcp` npm packages |
| `tickwait/` | TickWait, a Paper/Spigot/Purpur plugin that measures CPU wait |
| `deploy/` | Backup, health and firewall scripts that ran on the nodes |
| `docs/decisions/` | Architecture decision records (in Russian) |
| `docs/architecture/`, `docs/conventions/`, `docs/api/` | Architecture notes, conventions and API docs |

## Running it locally

You need Go (see `go.mod`), Node.js 22, Docker, and for code generation `buf` and
`sqlc`.

```bash
docker compose up -d                       # Postgres for development
go run ./cmd/controlplane config.yaml      # env: DATABASE_URL, MCHOST_API_KEY; migrations run on startup
cd web && npm install && npm run dev       # panel on :3000 (env: MCHOST_API_KEY, SESSION_SECRET)
```

Start from `config.example.yaml` for `config.yaml`, and from `web/.env.example`
for the panel's environment. The production examples (`config.prod.example.yaml`,
`.env.prod.example`, `compose.prod.yml`) show how the live service was configured;
every secret in them is a placeholder. The container images they name were never
published: build your own from `Dockerfile`, `web/Dockerfile` and
`Dockerfile.discordbot`, and point `ghcr.io/your-org/...` at your registry.

Tests:

```bash
go build ./... && go test ./...
TEST_DATABASE_URL='postgres://mchost:mchost@127.0.0.1:5432/mchost?sslmode=disable' go test ./internal/store/
cd web && npm test && npm run build
buf generate && sqlc generate              # after editing proto/, query.sql or migrations
```

Never edit `internal/genpb/` or `internal/store/sqlc/` by hand; they are
generated.

## About this release

The code is published without its git history. Before publishing, personal
data and internal operations material were removed: the runbooks, the fleet
inventory, incident logs, the status board and marketing documents. Customer
server names that appeared in tests and comments were replaced with neutral
ones, and real IP addresses with documentation ranges. Some comments still point
to documents that were not published.

## License

Apache License 2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE). The `sdk/`,
`cli/`, `mcp/` and `tickwait/` directories keep the MIT License they were
published under.
