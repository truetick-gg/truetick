# TrueTick Web (`web/`)

Next.js 15 (App Router) + TypeScript. Two parts:
- **Landing** — public marketing site at `/` (EN, USD, honest-metered pitch). Design: [landing-port spec](../docs/superpowers/specs/2026-06-06-landing-port-design.md).
- **Panel** — single-tenant control panel at `/dashboard/*` (auth-gated) over the control-plane REST API. Design: [panel-mvp spec](../docs/superpowers/specs/2026-06-05-panel-mvp-design.md).

## What it does

**Landing (`/`, public):** hero with a live-demo TPS animation (illustrative), honesty/oversell, calculator (USD), pricing, migration, Discord support, FAQ. CTAs → `/dashboard`. **SEO/share-ready:** OG/Twitter cards (generated OG image via `next/og`), JSON-LD (no fabricated ratings), robots (dashboard noindex), sitemap, canonical `truetick.gg`.

**Panel (`/dashboard`, auth):** Sign up / log in (real users, bcrypt, per-account) → **Servers** (list, state) → **Server detail** (start/stop, **real** live TPS/MSPT/players via RCON, core+version, **Console** — RCON commands on a running server, **Files** — browse/view/edit/delete (≤1 MB inline, path-jailed), **Backups** — snapshot/restore/delete/download (daily auto + retention), **Delete** with confirm) → **Create** (hostname, RAM, **type** Paper/Purpur/Vanilla + **version**) → **Wallet** (USD balance, ledger, dev top-up). Per-server ops are ownership-checked. **Capacity-aware:** create/start show node load and disable with a friendly "at capacity — we don't oversell" message (no raw errors) when full. The browser never sees `MCHOST_API_KEY` — every call goes through a server-only API client; reads are server components, mutations are server actions, each gated by `requireSession()`. `middleware` gates `/dashboard`; `/` and `/login` are public.

**Honesty invariant:** the panel shows **no fabricated TPS/MSPT**. The source is real RCON against the running server. The **landing** hero is a marketing illustration and labels itself as one on the graphic ("live demo · illustrative animation, not a real server feed" — `components/landing/HeroDash.tsx`). Which rule produces the tick rate is the subject of [ADR-0057](../docs/decisions/ADR-0057-derived-tps-vanilla-tick-query.md) and its partial replacement [ADR-0060](../docs/decisions/ADR-0060-measured-tick-rate.md) — read those for the rules themselves, and [docs/STATUS.md](../docs/STATUS.md) for which one is live where (a README carries no date, so it must not answer a deploy question). Where there is nothing to show the tile renders an honest empty state rather than a zero: a sleeping or starting server, a proxy (no world tick at all), and **Vanilla or Fabric below Minecraft 1.20.3** — those two read tick stats through the vanilla `tick` command and have none below that floor. Paper, Purpur, Forge and NeoForge report tick stats on every version we offer, so they never hit that empty state.

## Run (end-to-end smoke)

```bash
# 1. backend (from repo root)
docker compose up -d
export DATABASE_URL='postgres://mchost:mchost@127.0.0.1:5432/mchost?sslmode=disable'
export MCHOST_API_KEY='dev-key'
cp config.example.yaml config.yaml
go run ./cmd/controlplane config.yaml &

# 2. panel
cd web
cp .env.example .env     # set MCHOST_API_KEY=dev-key, SESSION_SECRET=<16+ chars>
npm install
npm run dev              # http://localhost:3000
```

Smoke path: open `/` (public landing) → **Create server** → `/dashboard` (no session → `/login`) → **Sign up** (`/signup`, email + password ≥ 8) → servers list (empty) → **New server** → detail **Start**/**Stop** (with a real itzg container, live TPS/MSPT appears via RCON) → **Wallet** → dev top-up $10.

**Multi-tenant isolation:** in an incognito window, sign up a second user → their `/dashboard` shows **no** servers (isolated); navigating to the first user's `/dashboard/servers/<id>` → **404** (ownership). Real users live in the control-plane (`users` table); each user is 1:1 an account; the panel carries `{accountId,email}` in its signed session and scopes every call (trusted-gateway).

## Env (server-only)

| Var | Purpose |
|---|---|
| `CONTROLPLANE_URL` | control-plane REST base (default `http://127.0.0.1:8080`) |
| `MCHOST_API_KEY` | injected as `x-api-key`; never sent to the browser (service auth — trusted-gateway) |
| `SESSION_SECRET` | HMAC key for the session cookie (≥16 chars; required in production) |

**Public (client) env — payments:** `NEXT_PUBLIC_PADDLE_CLIENT_TOKEN` (Paddle client token; set ⇒ wallet shows card for custom top-ups), `NEXT_PUBLIC_PADDLE_ENV` (`sandbox`|`production`). Wallet shows card (Paddle) when configured, else dev top-up. Onboarding: [paddle](../docs/ops/paddle-onboarding.md).

## Test / build

```bash
npm test          # vitest: session (sign/verify/TTL), api (mapping/int64 coercion), money, components (honest-TPS, ledger USD)
npm run build     # next build
```

## Shipped since this README was written

This section used to be "Not yet (fast-follow)" and listed real tick metrics, multi-tenant
auth, the web console, SFTP, backups and live Paddle checkout as unbuilt. Tick metrics have been
real on Paper, Purpur, Forge and NeoForge since well before this branch — the 2026-07-18 copy
sweep (see `CHANGELOG.md` under v2026.07.18-3) exists precisely because those four already had
them while the copy over-promised the rest — and were extended to Vanilla and Fabric on 2026-07-30
by [ADR-0057](../docs/decisions/ADR-0057-derived-tps-vanilla-tick-query.md). The other four have
been in production for months:

- **Tick metrics are real measurements**, not a placeholder. The rule that produces the rate is
  [ADR-0060](../docs/decisions/ADR-0060-measured-tick-rate.md): TPS counted off the world's own
  tick counter (`time query gametime`) on Paper, Purpur, Vanilla and Fabric from Minecraft 1.20.3,
  while Forge, NeoForge, Pumpkin and Paper/Purpur below 1.20.3 report their own rate and we pass it
  through; `tps_source` on the wire says which, and a 24h history chart is backed by 30 days of
  minute buckets. Before it, Vanilla and Fabric from 1.20.3 followed
  [ADR-0057](../docs/decisions/ADR-0057-derived-tps-vanilla-tick-query.md) §1 and Paper/Purpur
  showed their own `/tps` — changing that second half is ADR-0060's own §1. Which of the two is
  live on which environment is a deploy fact, so it lives in
  [docs/STATUS.md](../docs/STATUS.md), not here.
- **Multi-tenant auth/registration**, signup through per-account API keys and subusers.
- **Web console, SFTP and backups** (create / restore / download).
- **Live Paddle checkout** — the only payment rail ([ADR-0024](../docs/decisions/ADR-0024-remove-crypto-rail-paddle-only.md)).

Current state of play lives in [docs/STATUS.md](../docs/STATUS.md), which is maintained; a
"not yet" list in a README is not.
