# ADR-0030: Observability/сервисы на бесплатных планах — Sentry + Healthchecks + CI supply-chain

- **Статус:** Accepted
- **Дата:** 2026-06-21

## Контекст

К go-live платформа имеет алертинг на *смерть бокса* (`uptime.yml` — внешний GitHub-Actions
пробер сайт+`/status`+MC-порт→Discord; `deploy/healthcheck.sh` — box-local crash-loop/dead-gateway
→Discord/Resend), web-аналитику (self-hosted **Umami**, first-party `/t.js`) и offsite-бэкап (R2).

Чего **нет** (дыры, закрываемые бесплатно):

1. **Error tracking.** Падения бокса ловим, но не *прикладные* ошибки: Go-паники в фоновых
   горутинах, Next-эксепшены (server/client). Они не валят бокс целиком → uptime-пробер их не видит.
2. **Dead-man-switch на шедулеры.** `Meter`/`FlatBiller`/quota-sweep/backup-свип — каждый своя
   горутина с внутренним тикером. Если одна *молча* зависнет/запаникует (не крэш всего процесса —
   хотя сейчас unrecovered-паника валит процесс; но логическая остановка/дедлок — нет), никто не
   алертит. Молчащий `FlatBiller` = недосписанные деньги; молчащий backup = потерянные данные.
3. **Supply-chain в CI.** Нет автоматического апдейта зависимостей и сканов уязвимостей
   (Go-модули, npm, Docker-образы).

Бренд-ограничение ([ADR-0001](ADR-0001-positioning-honest-host.md), [ADR-0010](ADR-0010-gtm-global-mor-payments.md)):
solo-bootstrapped, EU-клиенты (EU-нода) → приоритет **бесплатным планам с EU-резидентностью**
и privacy-friendly инструментам.

## Решение

**Sentry Cloud (free) для error-tracking + Healthchecks.io (free) dead-man-switch + бесплатный
CI supply-chain (Dependabot + govulncheck + Trivy). Всё конфиг-gated и инертно без ключей** —
тот же паттерн, что Paddle/SMTP/Umami: код вписан, основатель вставляет DSN/ping-URL позже → оживает.

### 1. Error tracking — Sentry Cloud (free tier)

- **Go** (`internal/obs`): `Init(component, release)` читает `SENTRY_DSN` (пусто → no-op,
  лог «sentry disabled»); `TracesSampleRate=0` (только ошибки — free-tier дружелюбно);
  `Environment` из `SENTRY_ENVIRONMENT` (деф. `production`), `ServerName=component` (`controlplane`/`agent`).
  `Recover(label)` для `defer` в фоновых горутинах: ловит панику → репортит в Sentry → **re-panic**
  (сохраняем текущую семантику «unrecovered паника валит процесс → docker restart»). `defer Flush()`
  в `main()`/`runAgent()`. `BeforeSend` отбрасывает `http.ErrAbortHandler` (намеренный abort
  на backup-download — не ошибка).
- **Next** (`@sentry/nextjs`): `instrumentation.ts` (server+edge) + `instrumentation-client.ts` +
  `app/global-error.tsx` + `onRequestError`. DSN — `NEXT_PUBLIC_SENTRY_DSN` (DSN — публичный
  ingest-ключ, не секрет; пусто → SDK инертен). Source-map upload — только при `SENTRY_AUTH_TOKEN`
  на билде (`silent: true`, без токена просто не грузит карты, билд зелёный).
- **GlitchTip-свап.** SDK Sentry-совместим — миграция на self-host GlitchTip позже = смена одной
  env (`SENTRY_DSN`/`NEXT_PUBLIC_SENTRY_DSN`), без правок кода. (Беклог; решение «cloud сейчас» —
  zero-ops для solo.)

### 2. Dead-man-switch — Healthchecks.io (free, 20 checks)

Каждый шедулер пингует свой check-URL в конце **успешного** тика; нет пинга дольше grace-периода
→ Healthchecks алертит (в т.ч. на тот же Discord). Транзиентная ошибка БД (ранний `return` из
`tick`) → пропуск одного пинга, переживается grace-периодом.

- `internal/obs.Pinger(url) func(context.Context)` — best-effort GET, 5s timeout; пустой URL → no-op.
- `Meter`/`FlatBiller`/`quota.Worker` получают `SetOnTick(func())` (паттерн как `SetNotify`/`SetNodeDown`),
  вызывается в конце успешного `tick`. Backup-свип (inline в `main.go`) пингует после `wg.Wait()`.
- Env: `HC_PING_METER` / `HC_PING_FLAT` / `HC_PING_QUOTA` / `HC_PING_BACKUP` (полный ping-URL; пусто → off).
  Только control-режим (агент эти шедулеры не крутит — деньги/quota/backup-расписание на центре).

### 3. CI supply-chain (полностью бесплатно, без внешних аккаунтов)

- **Dependabot** (`.github/dependabot.yml`): экосистемы `gomod` (корень), `npm` (`/web`),
  `github-actions`, `docker` (Dockerfile'ы) — еженедельно, сгруппированные PR.
- **govulncheck** — джоба в `ci.yml` (Go vuln DB, `govulncheck ./...`).
- **Trivy** — `fs`-скан репозитория: vuln + secret + misconfig, `severity HIGH,CRITICAL`,
  `ignore-unfixed` (только устранимое).

**Обе джобы report-only (`continue-on-error: true`).** `deploy.yml` стартует на *зелёном* CI-run
(workflow_run) → блокирующая security-джоба на свежий апстрим-CVE заморозила бы авто-деплой
не-связанной фичи. Находки видны как аннотации/логи + Dependabot-PR. Promote в блокирующие —
после того как baseline чист (follow-up).

## Альтернативы

- **PostHog/Axiom/Grafana сейчас.** Free, но: PostHog дублирует уже-готовый Umami (его killer-фича
  — воронка free-тира — а тот ещё не запущен, [free-tier-aternos-funnel]); лог-агрегация = тяжёлый
  агент на оба бокса + действие основателя. → беклог.
- **GlitchTip self-host сразу.** Безлимит + данные у нас (on-brand privacy), но +контейнер(web+worker)
  +своя БД+Redis+Caddy-сабдомен и обслуживание. Для solo на старте — лишний ops. Cloud-free сейчас,
  свап тривиален. → беклог.
- **Better Stack / UptimeRobot.** Внешний uptime уже закрыт домашним `uptime.yml` бесплатно. Не дублируем.
- **TCPShield (DDoS MC).** Free-план есть, но это чисто DNS/routing основателя — из репо не сделать.
  Связан с [ADR-0023](ADR-0023-ddos-protection-wake-on-join.md). → runbook-задача основателю, не код.
- **Один process-level heartbeat вместо per-scheduler.** Не ловит «одна горутина зависла, остальные
  живы» — а именно это (молчащий FlatBiller) и есть целевой сценарий. → per-scheduler.

## Последствия

**Плюсы:**
- Прикладные ошибки (Go-паники, Next-эксепшены) видны до жалоб клиентов.
- Молчащий шедулер (особенно денежный FlatBiller) больше не невидим.
- Зависимости/уязвимости отслеживаются автоматически.
- Всё на $0; инертно без ключей → мердж не требует действий основателя, оживает по вставке env.

**Минусы / риски:**
- Sentry free — 5k errors/мес; при всплеске ошибок часть теряется (приемлемо на старте; апселл/GlitchTip позже).
- `@sentry/nextjs` — заметная build-зависимость; риск совместимости с Next 15/React 19 (закрывается
  зелёным `npm run build` в CI).
- Healthchecks-пинг на каждый тик метера (короткий интервал) = небольшой исходящий трафик; best-effort, не блокирует биллинг.
- Trivy/govulncheck могут шуметь на неустранимых CVE → политика «fail только на fixable CRITICAL».

**Затрагивает:** [ADR-0001](ADR-0001-positioning-honest-host.md) (honest-инвариант — молчащий биллинг
теперь виден), [ADR-0020](ADR-0020-economic-resource-gate.md) (наблюдаемость гейтов),
[ADR-0023](ADR-0023-ddos-protection-wake-on-join.md) (TCPShield — связанная runbook-задача).
Беклог: PostHog, GlitchTip self-host, лог-агрегация, TCPShield (см. [free-tier-aternos-funnel] для PostHog-триггера).
