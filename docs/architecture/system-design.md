# System design — детальная карта текущей системы

> Снят с кода 2026-08-08 (читался worktree на `main`; лёг в `develop` веткой `feat/arch-decisions`). Это **описание того, что есть**, не план.
> Обзорная карта «подсистема → пакет → ADR» — [overview.md](overview.md); эта дока идёт глубже:
> процессы, порты, потоки запросов, где живёт состояние, инвентарь фоновых циклов.
>
> **Границы достоверности.** Каденции, порты и лимиты ниже взяты из `config.*.example.yaml`
> и констант в коде — это **дефолты репозитория**. Фактические per-node значения (usable cores,
> `free_pool_cores`, включённые блоки) живут в `config.prod.yaml` на боксах и в таблице `nodes`;
> расхождения фиксируются в [ops/fleet.md](../ops/fleet.md). Числа ёмкости конкретных нод здесь
> сознательно не дублируются — они дрейфуют.

---

## 1. Один бинарь, пять режимов

`cmd/controlplane` собирается один раз и разворачивается в пять ролей. Роль задаёт `mode:`
в конфиге; валидация требований к роли — `cmd/controlplane/config.go:validateCluster`.

| `mode` | Что несёт | Нужен mTLS | Где сейчас |
|---|---|---|---|
| `control` | БД, auth, биллинг, admission, реестр нод, публичный API, оркестрация всех регионов | опционально (нужен при наличии agent-нод) | NA-1 |
| `agent` | DB-less data-plane: Docker, порты, файлы, RCON, бэкапы; отдаёт `NodeService` | **обязателен** (`clusterListen` + cert/key/CA + `peerEndpoint`) | NA-2, EU-1/2/3 |
| `edge` | Только приём игроков на :25565; резолв/wake через `EdgeService` по loopback | нет (`edgeEndpoint`) | отдельный контейнер на каждой ноде |
| `frontproxy` | Пер-региональный L4-роутер: читает handshake, ищет edge-адрес нужной ноды, переигрывает handshake, splice | **обязателен** | **код есть, в проде не развёрнут** — прод-конфига нет, только план F4 в [eu-box-setup-guide.md](../ops/eu-box-setup-guide.md) |
| — | `mode` вне этого списка отвергается на старте | | |

NA — единственная нода, где `control` и `agent` **co-located**: тот же процесс и оркестрирует
флот, и держит игровые контейнеры.

### Сопутствующие процессы (не наш бинарь)

| Процесс | Роль | Где |
|---|---|---|
| `panel` (Next.js) | Лендинг `/` + панель `/dashboard` | NA |
| `docs-site` (Nextra) | `docs.truetick.gg` | NA |
| `postgres:16` | **Единственная** БД платформы | NA, `listen_addresses=127.0.0.1` |
| `mariadb:11` | Per-server MySQL для плагинов (ADR-0032) | NA + агент-ноды с `database.enabled` |
| `umami` | Веб-аналитика — **делит инстанс Postgres** с платформой | NA |
| `caddy:2` | TLS + маршрутизация `truetick.gg`, `api.`, `docs.`, `stats.` | NA |
| `discordbot` | Комьюнити-бот + чат-мост | NA |

---

## 2. Прод-топология

```mermaid
graph TB
    subgraph internet["Снаружи"]
        P[Игроки<br/>TCP 25565]
        B[Браузер]
        D[Dev / CLI / MCP<br/>ttk_-ключи]
    end

    subgraph na["NA — OVH RISE-S (control + agent)"]
        CADDY["caddy:2<br/>:80 :443"]
        PANEL["panel (Next.js)"]
        CP["controlplane<br/>mode: control<br/>grpc 127.0.0.1:9090<br/>rest 127.0.0.1:8080<br/>cluster :9091 mTLS"]
        EDGE1["edge<br/>mode: edge<br/>:25565"]
        PG[("postgres:16<br/>pgdata<br/>+ umami DB")]
        MDB[("mariadb:11")]
        MC1["игровые контейнеры<br/>itzg, порты 25600-25699"]
        BOT["discordbot"]
    end

    subgraph eu["EU / NA-2 — agent-ноды"]
        CPA["controlplane<br/>mode: agent<br/>cluster :9091 mTLS<br/>DB-less"]
        EDGE2["edge<br/>:25565"]
        MC2["игровые контейнеры<br/>порты 25700-25799"]
        MDB2[("mariadb:11")]
    end

    P -->|handshake| EDGE1
    P -->|handshake| EDGE2
    B --> CADDY
    D --> CADDY
    CADDY --> PANEL
    CADDY -->|"/webhooks/*, api."| CP
    PANEL -->|"REST + x-api-key<br/>+ x-account-id"| CP
    BOT --> CP
    CP <--> PG
    CP -->|Docker API| MC1
    CP -.->|"RCON :порт+1000"| MC1
    EDGE1 -->|"EdgeService<br/>127.0.0.1:9092"| CP
    EDGE2 -->|"EdgeService<br/>127.0.0.1:9092"| CPA
    CP <==>|"ClusterService / NodeService<br/>mTLS gRPC :9091"| CPA
    CPA -->|Docker API| MC2
    CPA -.->|RCON| MC2
    MC1 --> MDB
    MC2 --> MDB2
```

**Публичные порты — ровно три:** 80/443 (Caddy) и 25565 (edge). Всё остальное —
loopback либо firewall-ограниченный mTLS-канал (`clusterListen` на агенте открыт только
для IP control-ноды).

---

## 3. Четыре плоскости

### Control plane
Единственный держатель истины. Живёт на NA: Postgres, `internal/api` (сервис + ownership/scoping),
`internal/store` (pgx + sqlc, goose-миграции), `internal/lifecycle` (state-machine + admission),
`internal/registry` (write-through кэш серверов), `internal/cluster` (Router: локально или на удалённую ноду).

### Data plane
Прямой Docker без Wings (ADR-0011). `internal/provision` — desired-state recreate (`EnsureCurrent`):
контейнер `itzg/minecraft-server` с `--cpus` / `--memory` по тиру и bind-mount
`<dataRoot>/<id>:/data` **по одинаковому пути внутри и снаружи**. `internal/lifecycle` гоняет
state-machine, `internal/idle` гасит пустые, `internal/serverstats` поллит RCON.

### Edge plane
`edge`-контейнер владеет :25565 и **не пересоздаётся деплоем** — поэтому редеплой агента
не рвёт живые сессии. Splice идёт edge↔контейнер напрямую; резолв и wake — RPC по loopback
в `EdgeService` своей ноды.

### Плоскость денег
`internal/billing` (meter + flat + auto-topup) и `internal/payments` (Paddle webhook →
идемпотентный `ProcessTopUp`). Работает **только в control-режиме** — агент денег не касается.

---

## 4. Потоки

### 4.1 Игрок заходит (wake-on-join)

```
Игрок ──TCP :25565──▶ edge-контейнер (mode: edge)
   │
   ├─ protocol.ReadPacket / ParseHandshake → hostname (напр. abc123.truetick.gg)
   │
   ├─ EdgeService.Resolve (loopback 127.0.0.1:9092) ─▶ controlplane своей ноды
   │      │
   │      ├─ [agent] резолв из ЛОКАЛЬНОГО in-memory agentStore (не из БД)
   │      └─ [control] резолв из registry-кэша
   │
   ├─ сервер УЖЕ running? ──▶ splice сразу ────────────────────────────────┐
   │                                                                        │
   └─ спит? ─▶ wake:                                                        │
         │                                                                  │
         ├─ [agent] ClusterService.AuthorizeWake ──mTLS──▶ NA control       │
         │     проверяет: unknown / frozen / moving / quota /               │
         │                balance / email / grant / spend_cap               │
         │     (internal/clustersvc/controlserver.go:214)                   │
         │                                                                  │
         │     ⚠ control недоступен → codes.Unavailable                     │
         │        → lifecycle.ErrAuthorizeWakeUnavailable → FAIL-CLOSED     │
         │        (internal/cluster/remote.go:707)                          │
         │                                                                  │
         ├─ admission по ёмкости ноды (cores/RAM, cpuTiers)                 │
         ├─ старт itzg-контейнера, hold TCP игрока до readiness             │
         │   (либо limbo-сессия, если limbo.enabled на ноде)                │
         └─ readiness ──▶ splice ────────────────────────────────────────────┘

0 игроков idleTimeout (8m) ─▶ internal/idle ─▶ hibernate ─▶ meter перестаёт тикать
```

Счёт игроков для idle берётся из RCON `list`, **не** из числа TCP-соединений —
удержанный коннект без живого игрока не должен доить кошелёк. Источником «людей» выбран
именно RCON, а не status-ping — [ADR-0048](../decisions/ADR-0048-defer-status-ping-player-count.md).

> Мелкий долг: комментарий над этой развязкой в `cmd/controlplane/main.go` приписывает
> обоснование «denial-of-wallet» **ADR-0033**, а ADR-0033 — это релизный поток
> develop→main. Ссылка в коде протухшая; сюда она не перенесена.

### 4.2 Панель → API (trusted gateway)

```
Браузер ──HTTPS──▶ Caddy ──▶ panel (Next.js)
                                │
                                │ ТОЛЬКО из server components / server actions
                                │ (MCHOST_API_KEY в браузер не попадает никогда)
                                ▼
                       REST 127.0.0.1:8080 (grpc-gateway)
                         заголовки: x-api-key (service-auth)
                                    x-account-id (из подписанной HMAC-сессии)
                                    x-user-id
                                    x-actor-kind (см. ниже — панель его НЕ шлёт)
                                │
                                ▼
                       gRPC 127.0.0.1:9090
                         api.APIKeyInterceptor (unary)
                         api.APIKeyStreamInterceptor (streaming — отдельно,
                           gRPC НЕ прогоняет unary-интерсептор для стримов)
                                │
                                ▼
                       internal/api: ownership-проверка на КАЖДОЙ id-операции
                                │
                                ├─ сервер на этой ноде? → локально
                                └─ на удалённой?  → cluster.Router → NodeService (mTLS)
```

API **доверяет** `account_id` от панели (панель — доверенный шлюз); ownership-проверки
в `internal/api` — defense-in-depth поверх этого доверия, а не замена ему.

**Четвёртый заголовок несущий полномочия: `x-actor-kind`.** `requireMemberOf`
(`internal/api/caller.go`) читает его в дополнение к трём выше: значение
`"account"` — безусловный пропуск на ЛЮБОЙ `minRole` (caller действует «за весь
аккаунт», а не за конкретного пользователя — владелец-эквивалент). Два разных
пути его выставляют:

- **`ttk_`-ключ / Discord-бот.** `applyKeyAuth` (`internal/api/auth.go:78-93`)
  ПРИНУДИТЕЛЬНО ставит `x-actor-kind: account` (через `md.Set`, не `Append` —
  перезаписывает, а не сливает с тем, что мог прислать вызывающий) и удаляет
  `x-user-id`. Это единственный путь, где значение выставляет сама
  control-plane, а не доверяет клиенту.
- **Общий service-key путь (панель).** Здесь `x-actor-kind` доверяется **точно
  так же**, как `x-account-id` и `x-user-id` — trusted-gateway, сервер верит
  значению от держателя service-key. Панель сегодня **никогда** его не
  отправляет (`web/lib/api.ts`'s `cp()` не несёт `x-actor-kind` в заголовках —
  закреплено тестом `web/test/api.test.ts`: «never emits x-actor-kind for a
  scoped helper or for getUserSecurity»), поэтому панель всегда действует как
  конкретный пользователь. Но ничто в самом протоколе это не запрещает: один
  случайный заголовок в блоке `cp()`, или хелпер, чей `init.headers`
  просочится в этот заголовок (`init` разворачивается ПОСЛЕ заголовков
  вызывающего в `cp()`), молча восстановил бы ровно тот баг, который закрыла
  эта ветка («отсутствие `x-user-id` = владелец») — вот почему тест выше
  существует и почему REST-матчер (`cmd/controlplane/main.go`) намеренно НЕ
  даёт `X-Actor-Kind` явного маппинга (комментарий там же).

### 4.3 Публичный API (второй вход)

Отдельный стек, поднимается только если задан `publicApi.grpcListen` (ADR-0028/0029):

```
Caddy (api.truetick.gg) ─▶ pubMux (gateway) ─▶ pubGrpc
                                                 │
   api.PublicAPIKeyInterceptor ── ТОЛЬКО ttk_-ключи, скоупы, rate-limit
   api.DenyStreams()           ── стримы отрезаны целиком
   монтируются ТОЛЬКО RPC-роуты ── сырые file-хендлеры недоступны
```

Сырые HTTP-хендлеры (`backup-download`, `world-import`, `mods-upload`) остаются
**service-key-only** — на них `ttk_` не работает by design. SSE-логи — отдельный HTTP-хендлер.

### 4.4 Control → удалённая нода

```
internal/api ─▶ cluster.Router.<Op>(serverID)
                  │  nodeOf(serverID)  ← registry-кэш
                  │  specOf(serverID)  ← store.Server
                  │
                  ├─ drainingCheck: нода cordoned/draining? → отказ
                  ├─ movingCheck:  сервер в переезде?       → отказ
                  │                 (иначе SETUP_ONLY-инсталл пишет в snapshot'нутую копию
                  │                  ИСХОДНОЙ ноды — это тихая потеря данных, не staleness)
                  │
                  ├─ localNode  → прямой вызов в процессе
                  └─ remoteNode → NodeService по mTLS :9091
                                     │
                                     ▼
                        ⚠ Контракт ошибок — ПО ПОДСТРОКЕ СООБЩЕНИЯ.
                          nodeserver.go:mapStartErr пишет err.Error() в gRPC-message,
                          remote.go:remapStatusErr матчит strings.Contains обратно
                          в sentinel-ошибки lifecycle. Комментарий в коде честно
                          называет это "load-bearing".
```

### 4.5 Синхронизация состояния на агент

Агент **DB-less** — истину получает стримом и держит в памяти:

```
agent старт
  ├─ ClusterService.WatchServers(node_id) ──▶ control
  │     ├─ requireClaimedNode: нода может смотреть ТОЛЬКО свой срез
  │     │   (специи несут SFTP-пароль-хеши — кросс-нодовый watch = утечка, ADR-0037 H-2)
  │     ├─ НАЧАЛЬНЫЙ СНАПШОТ: по одному PUT на каждый сервер этой ноды
  │     └─ дальше дельты: PUT / REMOVE / STATE / ADDR
  │
  ├─ applyWatchEvent → clustersvc.AgentStore (in-memory)
  ├─ разрыв стрима → реконнект через 2с, снапшот заново
  │
  │   ⚠ Снапшот только PUT — записей, которых в нём НЕТ, он не вычищает.
  │      REMOVE, случившийся пока агент был отключён, не переигрывается.
  │
  └─ heartbeat каждые 10s (cluster.HeartbeatInterval):
        снапшот ёмкости (cores usable/used, RAM, active servers) + список контейнеров
```

Реконсайлер агента (каждые `reconcileInterval`) приводит Docker в соответствие
с `agentStore` — то есть с **этой** копией истины, а не с БД.

---

## 5. Где живёт состояние

| Что | Где | Durability | Кто читает |
|---|---|---|---|
| Серверы, аккаунты, кошельки, леджер, ноды, ключи, бэкап-мета | **Postgres на NA** (63 goose-миграции) | volume `pgdata`, реплики нет | только control |
| Кэш серверов | `internal/registry`, write-through in-memory | теряется на рестарте, восстанавливается из БД | control |
| Срез серверов ноды | `clustersvc.AgentStore`, in-memory | теряется на рестарте, восстанавливается из `WatchServers` | agent |
| TPS / MSPT / игроки / CPU / heap | `internal/serverstats`, in-memory кольцо (60 семплов) | **не персистится** | панель через API |
| Долгие тик-бакеты (графики) | таблица `server_tick_minutes`, retention 30 дней | Postgres | панель |
| Семплы игроков | `player_samples`, семпл 60с, prune 6ч, retention 8 дней | Postgres | панель |
| Миры | `<dataRoot>/<id>` на диске ноды, bind-mount | диск ноды + tar.gz бэкапы | контейнер |
| Бэкапы | `<backupRoot>` tar.gz, интервал 24ч, retention 7 | диск ноды + off-site R2 по cron | — |
| Счётчик соединений | edge → `EdgeService` снапшотами | in-memory | idle-монитор |

**Redis / Timescale / S3-MinIO из ADR-0004 не используются.** Кэши и метрики — in-memory
со staleness-гейтом вместо тайм-серий; бэкапы — tar.gz + rclone в R2.

---

## 6. Инвентарь фоновых циклов

### На control-ноде (`cmd/controlplane/main.go`)

| Воркер | Каденция | Что делает |
|---|---|---|
| `reconcile` | `reconcileInterval` 30s | БД ↔ Docker: желаемое состояние в фактическое |
| `idle-monitor` | 10s | Гасит серверы без игроков после `idleTimeout` |
| `prune` | 24h | Чистка |
| `meter` | `meterInterval` 60s | Списание µ$ за активные metered-серверы, enforcement при балансе ≤0; предупреждение о низком балансе по запасу хода (< 24 ч, < 2 ч) для аккаунтов только с metered; spend cap: предупреждение на 80% и стоп на 100% |
| `flat` | 1h | Дневная ставка для flat-плана (`flatRatePerGbMonthUsd` / 30 за день работы), списывается на первом часовом проходе UTC-суток; стоп при балансе ≤0 с уведомлением владельцу; предупреждение по запасу хода для аккаунтов с flat-сервером (считается после списаний прохода, metered-расход аккаунта учитывается) |
| `quota` | `quotaSweepInterval` 10m | Дисковая квота per-server (ADR-0020 слой 3). Замер и стоп идут через `router` на ноде, где живёт сервер; сервер с флагом, который ещё running и всё ещё сверх квоты, гасится снова каждый проход. Событие `quota.stop` в админ-таймлайне пишется при срабатывании (с «stop failed», если стоп не прошёл) и ещё раз, когда повтор погасил сервер («stopped on retry») |
| `autotopup` | — | Авто-пополнение (config-gated) |
| `stats` | `statsInterval` 5s | RCON-скрейп **локальных** серверов; remote шлют через `ReportStats`. TPS-алерт в Discord-вебхук сервера (если задан): локальным серверам — из скрейпа, серверам agent-нод — из `ReportStats` (свой экземпляр `Alerter`; семпл чужой ноды отбрасывается, повторно присланный — не считается новым замером) |
| `remote-dip-evict` | `statsInterval` 5s | Сбрасывает состояние авто-снапшотов (`remoteDipDetector`) и TPS-алертов (`remoteAlerter`) серверов agent-нод, которые больше не running |
| `notify-email` | 30s | Письма по outbox: low_balance (с запасом хода), server_stopped_no_balance, spend_cap_warning/spend_cap_reached и другие email-eligible kind'ы (`cmd/controlplane/notify.go`) |
| `capwatch` | 1m | Сигнал оператору о нехватке ёмкости региона → Discord (ADR-0058) |
| `rebalance` | — | Превентивный переезд горячих **спящих** серверов (ADR-0059, dormant-first) |
| `memwatch` | `memWatch.interval` | Предупреждение до cgroup-OOM |
| `player-sampler` | семпл 60s, prune 6h, retention 8d | Семплы числа игроков |
| `tick-buckets` | retention 30d, prune при старте **и** по 24h-тикеру | Минутные тик-бакеты для графиков |
| `backup` | проход через 5 мин после старта, затем раз в час | Бэкапит сервер, у которого самый свежий бэкап (любой: авто, по расписанию, ручной) не моложе `backupInterval` (24h) минус полчаса (`backupDueSlack`: `CreatedAt` — конец tar, через минуты после прохода, и без допуска авто-бэкап выходил раз в 25 ч), или которого нет; retention; адопшн осиротевших архивов. Срок считается по таблице `backups`, поэтому рестарт его не сбрасывает. Сервер, чей бэкап падает, повторяется через 1, 2, 4, 8, 16 ч, дальше раз в `backupInterval` (счётчик в памяти, рестарт его сбрасывает) |
| `backup-parts` | при старте, затем раз в час | Удаляет `<backupRoot>/<id>/*.tar.gz.part`, в которые никто не писал ≥ 1 ч: недописанный tar процесса, умершего посреди бэкапа (каждый деплой пересоздаёт control). Живой tar пишет непрерывно, готовые `.tar.gz` не трогаются |
| `dns-reconcile` | 15m | Пер-серверные DNS-записи (ADR-0046) |
| `free-waitlist-sweep` | 1h | Free-tier очередь |
| `free-reap-sweep` | 24h | Free-tier реап |
| `mod-verdict-sweep` | `modCheckInterval` 1h | Ревалидатор per-plugin install-вердиктов (`internal/modcheck`, spec 2026-08-23-plugin-install-validity); плюс on-demand `SweepServer` сразу после смены версии сервера (`Service.SetOnModVerdictsInvalidated`) |
| node-down ticker | 10s | Нода молчит дольше heartbeat → пометить down; meter такие серверы **не списывает** |
| apikey reap | config | Протухшие ключи |
| rate-limiter evict | 10m | Публичный API |

### На agent-ноде (`cmd/controlplane/agent.go`)

| Воркер | Каденция | Что делает |
|---|---|---|
| heartbeat | 10s | Ёмкость + контейнеры → control. Единственный путь, которым защёлка `start_failed` доходит до control: на переходе control шлёт в Discord-вебхук сервера (если задан) тот же пост «failed to start», что и для серверов своей ноды |
| `agent-watch` | стрим, реконнект 2s | `WatchServers` → `AgentStore` |
| `agent-reconcile` | 30s | `ReconcileAll` + пересев idle-монитора + `BakeNext` **инлайн в одной горутине** (параллельные bake = параллельные world-gen, ADR-0018) |
| `agent-idle-monitor` | 10s | Гашение пустых |
| `agent-backup-parts` | при старте, затем раз в час | То же, что `backup-parts` на control, для диска этой ноды (агент умер посреди tar: рестарт, OOM) |
| `agent-stats` | 5s | Локальный RCON-скрейп → `ReportStats` в центр |

Каждый воркер обёрнут `obs.Recover(<имя>)` — паника в одном цикле не роняет процесс.

---

## 7. Где именно энфорсится инвариант честности

Не лозунг, а конкретные точки в коде:

| Обещание | Механизм | Где |
|---|---|---|
| Нет оверселла CPU/RAM | Admission по `cores`/`ramMb` ноды **на create И на wake** — два разных момента | `internal/lifecycle` |
| Активному гарантирован ресурс | `--cpus` по `cpuTiers` (RAM-тир → доля ядра), `--memory` жёстко | `internal/provision` |
| Спящие ёмкость не держат | Ёмкость считается по активным; hibernate освобождает | `lifecycle` + heartbeat-снапшот |
| Метрики настоящие | Измеренный тик-рейт из счётчика мира, не выведенный из MSPT (ADR-0060) | `serverstats` |
| Нет данных → пусто, не выдумка | Staleness-гейт `3 × statsInterval` = 15с; семпл старше не показывается | `serverstats.New(...)` |
| Не берём денег за непроверяемое | Нода в down → meter **пропускает** и списание, и enforcement | `billing/meter.go:162` |
| Alert не врёт | Alert только если `TickLive && HasTPSReading` — «нет замера» ≠ «TPS упал в 0». Для серверов agent-нод тот же гейт плюс «новый замер»: агент пересылает последний семпл, пока тот не устарел, и повтор (тот же `at_unix`) не засчитывается в серию низких замеров | `serverstats/collector.go` (`scrapeAndStore`), `clustersvc/controlserver.go` (`ReportStats`) |
| Биллинг тикает только активным | flat = duty 100%, metered = только running | `billing` |

**Разрешение биллинга — 60 секунд.** Единица учёта пропорциональна ГБ×секунды, но это
не то же самое, что «посекундный учёт» — формулировка «per-second metering» / «GB-seconds»
в клиентских текстах запрещена (породила ложный публичный клейм, проживший 15 дней).

---

## 8. Релизный поток

```
feature-worktree от develop
   │
   ├─ bash scripts/merge-gate.sh <branch>
   │     agenteval: build / test / codegen / gofmt / vet / tsc / tamper / sentinels
   │     PASS → FF-merge в develop (гейт мержит САМ)
   │
   ├─ push develop ──▶ авто-деплой DEV-бокса        ← «На DEV», это НЕ Done
   │
   └─ bash scripts/promote.sh ──▶ main ──▶ CI ──▶ GHCR-образы
                                                └─▶ деплой NA + агент-ноды lockstep
```

`git push` в `main` руками = прод-деплой мимо гейта, запрещено жёстким правилом 2.
Деплой на боксе — только `IMAGE_TAG=sha-<sha> docker compose --env-file .env.prod up -d`;
голый `up -d` возьмёт stale `:latest` (инцидент 2026-07-01).

CD агент-нод — отдельные джобы (`deploy-na2`, `deploy-eu`, `deploy-eu2`, `deploy-eu3`),
каждая требует свой секрет `DEPLOY_HOST_*`; без секрета джоба **молча скипается** и релиз
на эту ноду доносится руками.

---

## 9. Известные узкие места

Разбор от 2026-08-08, отранжирован по близости стены. Ниже — состояние **как есть**;
**решения по всем пунктам приняты 2026-08-08**, но ещё не реализованы:

| # | Принято |
|---|---|
| 1 | [спека: параллельный скрейп](../superpowers/specs/2026-08-08-serverstats-parallel-scrape-design.md) |
| 2 | [ADR-0064](../decisions/ADR-0064-wake-grace-window-without-control.md) — wake grace-окно · [ADR-0065](../decisions/ADR-0065-central-db-isolation-and-rpo.md) — Umami вон + WAL-архив |
| 3 | [спека: снапшот-prune](../superpowers/specs/2026-08-08-watchservers-snapshot-prune-design.md) |
| 4 | [ADR-0066](../decisions/ADR-0066-cluster-error-contract-enum.md) |
| 5 | ops-хвост в [ADR-0065](../decisions/ADR-0065-central-db-isolation-and-rpo.md) |

1. **`serverstats` — серийный скрейп в 5-секундном бюджете.** `collector.tick` — обычный
   `for`-цикл; один скрейп = dial (timeout 3с) + 4 RCON round-trip, каждый с дедлайном 3с.
   Один залипший жилец съедает 60% бюджета ноды; переполнение → семплы стареют за 15с →
   панель показывает пусто **для здоровых серверов**. Плюс каждая RCON-команда исполняется
   на главном потоке MC-сервера — мы платим и чужим тиком. Радиус = нода (коллектор локальный).
2. **NA перегружена ролями.** control + agent + Postgres + MariaDB + панель + Umami + Caddy +
   игровые контейнеры на одном боксе. Wake **fail-closed** при недоступности control →
   NA лёг = ни один спящий сервер не проснётся ни в одном регионе. Umami делит инстанс
   Postgres с биллингом. Реплики нет.
3. **`WatchServers`: снапшот на реконнекте только PUT, без prune.** Удаление во время
   разрыва не переигрывается → фантом в `AgentStore` → реконсайлер держит и пересоздаёт
   контейнер удалённого сервера: реальные ядра, попадание в heartbeat-ёмкость, живой мир клиента.
4. **Контракт кластерных ошибок — по подстроке сообщения.** Переформулировали текст
   sentinel-ошибки → денежный отказ тихо переклассифицируется в `Internal`.
5. **MVCC hot rows.** `wallets`-строка аккаунта и дневная `ledger`-строка переписываются
   раз в минуту на каждый активный сервер. Рост леджера линеен по дням (дневной ролл-ап,
   migration 0015 — это уже сделано правильно), но мёртвые кортежи и раздувание
   `ledger_accrual_day_uniq` — вопрос autovacuum-тюнинга.

Открытые архитектурные вопросы, не входящие в этот список (продуктовые/вендорские):
DDoS-edge вендор (ADR-0023 Proposed), fleet autoscaling (построен, HOLD), warm-standby/HA
(ADR-0026 отложен до выручки), free-tier воронка, front-proxy F4 (код есть, не развёрнут).
