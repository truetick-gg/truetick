# ADR-0029: Публичная выкладка API через отдельный public-стек + rate-limit (Stage 1a)

- **Статус:** Accepted
- **Дата:** 2026-06-21

## Контекст

AI-native / dev-платформа ([[ai-native-dev-platform-idea]]), **Stage 1a**. Stage 0
([ADR-0028](ADR-0028-per-account-api-keys-dual-trust.md)) построил per-account `ttk_`-ключи со
скоупами, но они **дормантны** — REST/gRPC слушают loopback, наружу торчат только Caddy (панель +
`/webhooks/*`) и MC-прокси. Чтобы внешний dev/агент мог звонить API своим ключом, нужен **публичный
эндпоинт** `api.truetick.gg`.

Это новая security-поверхность с тремя опасностями, которых нет у текущего trusted-gateway (панель
держит общий `MCHOST_API_KEY`, co-located, loopback):
1. **Service-ключ — god-доступ** (доверяет ассертнутому `x-account-id`, полный доступ без скоупов).
   Публичный край НИКОГДА не должен его принимать.
2. **Header-spoof:** клиент мог бы прислать `x-account-id`/`x-user-id`; service-key-путь им доверяет.
3. **Raw HTTP файл-хендлеры** (backup-download/world-import/mods-upload) идут **мимо** scope-гейта
   (проверяют service-key напрямую) — их нельзя выставлять ключам.

Grpc-gateway транскодирует REST→gRPC; **auth живёт на gRPC-interceptor**, не на HTTP-слое — значит
изоляцию надо строить на уровне gRPC-сервера, не Caddy-хедеров.

Силы: не тронуть рабочий панельный trusted-gateway; конструктивная (а не проверко-зависимая) граница
на публичном крае; инертность до явного деплоя (long-lived ветка, soak-тест перед выкладкой);
честность/анти-абуз ([ADR-0020](ADR-0020-economic-resource-gate.md)).

## Решение

**Отдельный публичный стек** (defense-by-construction), а не общий gateway с edge-маркером:

- **Новый public gRPC-сервер** (loopback, config `publicApi.grpcListen`) с `PublicAPIKeyInterceptor` —
  принимает **только `ttk_`**: resolve по хэшу → scope-гейт (RPC→scope карта Stage 0) → metadata-rewrite
  (account-binding) → **per-key rate-limit**. **Ветки service-ключа нет вообще** → даже баг middleware
  не выдаст god-доступ. Регистрирует тот же `*Service`.
- **Новый public HTTP-gateway** (loopback, config `publicApi.httpListen`) — монтирует **только
  grpc-gateway RPC-mux**; raw файл-хендлеры на нём НЕ регистрируются → недостижимы. Диалит public gRPC.
- **Панельный стек не тронут** (gRPC `:9090` / HTTP `:8080`, dual-trust interceptor Stage 0).
- Общая логика ключ-аута (resolve + scope-гейт + metadata-rewrite) выносится в shared-хелпер,
  переиспользуется dual-interceptor (Stage 0) и public-interceptor (Stage 1a) — DRY, одна точка истины.

**Rate-limit:** per-key in-process token-bucket (single control-node; ключ = id/hash ключа), деф.
`publicApi.rateLimitPerMin` (120). Превышение → `codes.ResourceExhausted` → gateway маппит в HTTP 429.
Coarse per-IP — на Cloudflare-edge (против флудов невалидным `ttk_`-мусором).

**Edge (ops, валидируется при деплое):** Caddy-блок `api.{$DOMAIN}` → public HTTP-порт, **стрипает
входящие `x-account-id`/`x-user-id`** (defense-in-depth; ttk_-путь их и так перезаписывает); Cloudflare
проксирует `api.` сабдомен.

**Config-gated:** public-листенеры стартуют только если задан `publicApi.grpcListen`/`httpListen` —
иначе не поднимаются (как email/crypto-гейтинг). Код есть и тестируется в worktree, наружу не торчит до
деплоя.

## Последствия

**Плюсы:** публичная граница **конструктивная** — публичный порт физически не умеет ни service-key, ни
файл-хендлеры, независимо от багов; панельный путь byte-for-byte прежний; scope-гейт + account-binding
Stage 0 переиспользуются; инертно до деплоя (под soak-стратегию).

**Минусы / долги:** +2 loopback-листенера (public gRPC + HTTP) — лишняя wiring в `cmd/controlplane`;
rate-limit in-process (не покрывает multi-control-node — сейчас один control-узел; Redis-вариант
позже); per-IP флуд-защита делегирована Cloudflare (+опц. middleware); raw файл-API наружу, per-user
ключи, авто-expiry — отложены (Stage 1b+).

**Альтернативы:** (1) общий gateway + Caddy-инжектит доверенный `X-Public` маркер, interceptor при нём
отказывает service-ключу (отвергнуто — безопасность зависит от корректного стрипа Caddy, fragile);
(2) auth в HTTP-middleware публичного listener'а перед форвардом на общий `:9090` (отвергнуто —
reject-non-ttk_ становится load-bearing; баг → service-key достижим; отдельный gRPC-сервер строже).

Полный дизайн — [спека 2026-06-21 Stage 1a](../superpowers/specs/2026-06-21-public-api-exposure-stage1a-design.md).
