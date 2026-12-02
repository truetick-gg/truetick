# Архитектура — обзор (текущее состояние)

> Актуализирован 2026-07-06 (предыдущая версия — Фаза-1-снапшот от 2026-06-06, см. git-историю).
> Это сквозная карта «подсистема → пакет → ADR». Детали решений — в [ADR](../decisions/README.md)
> и спеках ([superpowers/specs/](../superpowers/specs/)); прод-топология и runbook — [ops/deploy.md](../ops/deploy.md).
> Принципы — [CLAUDE.md](../../CLAUDE.md); **инвариант честности** обязателен для любого изменения.

## Большая картина

Один Go-бинарь **`cmd/controlplane`** несёт всё; режим задаётся конфигом ([ADR-0027](../decisions/ADR-0027-multi-region-control-agent-split.md)):

- **control** (NA-бокс) — БД, auth/аккаунты, биллинг/платежи, admission/ёмкость, реестр нод, публичный API, оркестрация всех регионов. NA = control+agent co-located.
- **agent** (EU-бокс) — DB-less data-plane: Docker/proxy/порты/файлы/RCON/бэкапы; отдаёт `NodeService` по mTLS gRPC. Геймплей игроки→EU напрямую, деньги/допуск — центр.

Панель + лендинг — отдельный Next.js-процесс (`web/`); публичные dev-доки — отдельный Nextra-сайт (`docs-site/`, [ADR-0035](../decisions/ADR-0035-developer-docs-portal-nextra.md)).

Поток запроса (панель): браузер → Next server-component/action → REST (grpc-gateway) c `x-api-key`
(service-auth) + `account_id` из подписанной сессии — **trusted-gateway**, ключ в браузер не попадает;
ownership-проверки id-операций — в `internal/api`. Второй вход — **публичный API** `api.truetick.gg`
([ADR-0028](../decisions/ADR-0028-per-account-api-keys-dual-trust.md)/[ADR-0029](../decisions/ADR-0029-public-api-exposure-dual-stack.md)):
отдельный public-стек только с `ttk_`-ключами (скоупы, rate-limit, стримы отрезаны; SSE-логи — отдельным HTTP-хендлером).

## Карта: подсистема → пакет → решение

| Подсистема | Пакеты | Ключевые ADR/спеки |
|---|---|---|
| Wake-on-join / scale-to-zero | `proxy`, `protocol`, `idle`, `proxyproto` (PROXY v2) | [0011](../decisions/ADR-0011-data-plane-direct-docker.md), [0023](../decisions/ADR-0023-ddos-protection-wake-on-join.md), [0036](../decisions/ADR-0036-wake-abuse-hardening.md) (анти-wake-abuse) |
| Lifecycle + ёмкость (анти-оверселл кодом) | `lifecycle` (state-machine, admission на create **и** wake), `registry` (write-through кэш), `rebalance` (control-нода, dormant) | [0011](../decisions/ADR-0011-data-plane-direct-docker.md), [0022](../decisions/ADR-0022-right-sized-cpu-per-ram-tier.md) (cpuTiers), [0059](../decisions/ADR-0059-node-rebalance.md) (авто-ребаланс) |
| Провижининг (itzg-Docker) | `provision` (EnsureCurrent desired-state recreate, heap-headroom [0040](../decisions/ADR-0040-jvm-heap-headroom-below-container.md)), `startup`, `diag` (crash-сигнатуры) | [0011](../decisions/ADR-0011-data-plane-direct-docker.md), [0013](../decisions/ADR-0013-persistent-data-volumes.md) (bind-mount) |
| Моды/модпаки | `catalog` (Modrinth/CF-прокси), `install` (SETUP_ONLY, InstallActive) | [0017](../decisions/ADR-0017-mods-modpacks-autoinstall.md) |
| Метрики честности | `rcon`, `serverstats` (staleness-гейт, честный empty), `metrics` | спеки real-tps / server-resource-metrics |
| Деньги | `billing` (meter ГБ-сек + flat, enforcement ≤0), `payments` (Paddle webhook, идемпотентный top-up) | [0002](../decisions/ADR-0002-c-core-metered-from-day-1.md), [0009](../decisions/ADR-0009-base-currency-usd.md), [0012](../decisions/ADR-0012-usd-pricing.md), [0024](../decisions/ADR-0024-remove-crypto-rail-paddle-only.md) (Paddle-only) |
| Хранилище | `store` (pgx+sqlc, goose-миграции — [конвенция](../conventions/migrations.md)) | [0006](../decisions/ADR-0006-controlplane-api-stack.md) |
| API-слой | `api` (сервис + ownership/scoping), `apikey` (`ttk_`), `genpb` (генерённое) | [0006](../decisions/ADR-0006-controlplane-api-stack.md), [0028](../decisions/ADR-0028-per-account-api-keys-dual-trust.md)/[0029](../decisions/ADR-0029-public-api-exposure-dual-stack.md) |
| Мульти-регион | `cluster` (Router: localNode/remoteNode), `clustersvc` (mTLS, per-call peer-authz), `cmd/clustercerts`, `fleet` (drain/переезд между нодами региона) | [0027](../decisions/ADR-0027-multi-region-control-agent-split.md), [0037](../decisions/ADR-0037-cluster-peer-identity-authz.md), [0059](../decisions/ADR-0059-node-rebalance.md) (переезд между нодами, не между регионами) |
| Файлы/доступ | `files` (kernel-jail `os.OpenRoot`), `sftp` (per-server jailed демон), `dbprov` (per-server MySQL) | [0031](../decisions/ADR-0031-sftp-per-server-jailed-daemon.md), [0032](../decisions/ADR-0032-per-server-mysql-shared-mariadb.md) |
| Бэкапы | `backup` (tar.gz снапшоты, шедулер+retention; off-site R2 — скрипты в `scripts/`) | [0026](../decisions/ADR-0026-single-box-now-ha-standby-later.md) |
| Анти-абуз | `quota` (disk-свип), лимиты/гейты в `api`+`lifecycle`, email-verify | [0020](../decisions/ADR-0020-economic-resource-gate.md), [0036](../decisions/ADR-0036-wake-abuse-hardening.md) |
| Расписания / игроки / свойства | `scheduler` (cron-задачи), `players`, `serverprops`, `mcversions` (Mojang manifest), `templates` | спеки scheduled-tasks / server-templates |
| Edge / Discord / почта | `edgesvc` (edge-прокси :25565, отдельный контейнер), `discordbot`, `email` | [0019](../decisions/ADR-0019-apex-domain-layout.md), [0023](../decisions/ADR-0023-ddos-protection-wake-on-join.md) |
| Observability | `obs` (Sentry + Healthchecks dead-man-switch; honestly-inert без env) | [0030](../decisions/ADR-0030-observability-free-tier-stack.md) |
| Agent-eval harness (dev-тулинг) | `eval`, `cmd/agenteval` (gate/bench; merge-gate) | [спека](../superpowers/specs/2026-06-24-agent-eval-harness-design.md), [0033](../decisions/ADR-0033-release-flow-develop-main-promote.md) |

`web/` — Next.js (App Router): лендинг `/` + панель `/dashboard` (сессия HMAC httpOnly, ownership на
детали/actions, честные empty-states) — см. [web/README.md](../../web/README.md) и скил `panel-security`.

## Ключевой сценарий — wake-on-join

```
Игрок → (edge / DDoS-edge*) → internal/proxy (:25565, всегда up)
  handshake (internal/protocol) → hostname → lookup в registry
    спит? → admission (lifecycle: ёмкость, баланс>0, email-verify, rate-limit)
             → старт itzg-контейнера → hold TCP игрока до readiness → splice
    активен? → splice сразу
  0 игроков N минут → internal/idle → hibernate → биллинг перестаёт тикать
```
\* MC-aware DDoS-edge ([ADR-0023](../decisions/ADR-0023-ddos-protection-wake-on-join.md)) — Proposed:
PROXY v2 путь в коде готов (config-gated), вендор не выбран ([ресёрч](../research/ddos-edge-vendor-comparison-2026-07.md)).

Инвариант: активному серверу гарантирован ресурс (admission по cores/RAM, cpuTiers), спящие ёмкость
не держат; биллинг тикает только в активном состоянии (flat = duty 100%).

Admission на create и на wake — два разных момента: нода сервера фиксируется один раз на create
и дальше не пересматривается, а между create и первым wake могут пройти недели, за которые нода
заполняется чужими проснувшимися серверами. Закрывает разрыв **авто-ребаланс** ([ADR-0059](../decisions/ADR-0059-node-rebalance.md)):
периодический цикл на control-ноде (`internal/rebalance`) считает ожидаемый пик спроса каждой ноды
и заранее увозит горячие **спящие** серверы на свободную ноду того же региона — существующим
примитивом переезда (`hibernate → snapshot → stream → флип ноды`). Ребаланс не создаёт ёмкость:
если весь регион занят, работает существующий сигнал `capwatch` о нехватке бокса, не подменяемый
и не маскируемый. Раскатка dormant-first (`rebalance.enabled: false`), эксплуатация — [ops/fleet.md](../ops/fleet.md).

## Прод-топология и релизный поток

- **NA** (OVH RISE-S, control+agent) + **EU** (OVH Gravelines, agent) + **DEV** (VPS, staging). Одна
  центральная Postgres на NA; агенты DB-less. Caddy — TLS/маршрутизация (`truetick.gg`, `api.`, `docs.`,
  `stats.`); `edge`-контейнер владеет :25565 и не пересоздаётся деплоем.
- Релизы: feature-ветка → `merge-gate.sh` → `develop` (авто-деплой DEV) → `promote.sh` → `main` → CI →
  GHCR-образы → деплой NA+EU lockstep ([ADR-0033](../decisions/ADR-0033-release-flow-develop-main-promote.md), [deploy.md](../ops/deploy.md)).

## Отклонения от исходного стека (ADR-0004) — честно

- **Wings отвергнут** — direct Docker ([ADR-0011](../decisions/ADR-0011-data-plane-direct-docker.md) заменяет [ADR-0003](../decisions/ADR-0003-build-vs-reuse-hybrid.md)).
- **Redis / TimescaleDB / S3-MinIO не используются**: кэши и метрики-кольца — in-memory (staleness-гейт
  вместо тайм-серий), бэкапы — tar.gz на диске + шифрованный off-site R2 скриптом. Вернуться к ним —
  по факту нагрузки, не заранее.
- **Telegram-native снят** ([ADR-0010](../decisions/ADR-0010-gtm-global-mor-payments.md)) — рынок глобал/EN, комьюнити-канал = Discord.

## Открытые архитектурные вопросы (актуальные)

- **DDoS-edge вендор** (Proposed [ADR-0023](../decisions/ADR-0023-ddos-protection-wake-on-join.md)): платный пилот NeoProtect vs TCPShield Premium.
- **Fleet autoscaling** (burst-ноды DO/Vultr): построено на ветке `feat/fleet-autoscaling`, HOLD решением основателя; ADR при мерже станет 0041.
- **Warm-standby / HA** — отложено до выручки ([ADR-0026](../decisions/ADR-0026-single-box-now-ha-standby-later.md)); off-site R2 закрывает DR-минимум.
- **Free-tier** (Aternos-воронка) — продуктовое решение не принято.
