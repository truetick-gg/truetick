# ADR-0035: Developer Docs Portal — Nextra + generated OpenAPI (self-hosted)

- **Статус:** Accepted
- **Дата:** 2026-07-01

## Контекст

DX — наш единственный ров для dev/AI-native ICP ([[ai-native-dev-platform-idea]], idea-док: «выигрыш
Resend = убийственный DX: API + доки + SDK»). Публичный API (`api.truetick.gg`, grpc-gateway над
`proto/controlplane/v1`, `ttk_`-ключи со скоупами — [ADR-0028](ADR-0028-per-account-api-keys-dual-trust.md))
+ SDK + CLI + MCP уже есть, но без профессиональной документации разработчик, дёргающий платформу
программно, остаётся ни с чем. Основатель выбрал «full docs-site сейчас». Нужны: фреймворк, способ
держать API-reference в синхроне с кодом, хостинг.

Силы: **самообслуживаемость/без-SaaS-локина** (cost-conscious, self-host позиция — ср. [ADR-0030](ADR-0030-observability-free-tier-stack.md));
**стек команды = Next.js/TS** (панель); **честность** (reference не должен показывать внутренние/admin-
эндпоинты как публичные).

## Решение

**Nextra (Next.js/MDX) docs-сайт, self-hosted на `docs.truetick.gg` через Caddy static `file_server`;
API-reference = OpenAPI, генерируемый из proto и отфильтрованный до публичной key-accessible поверхности
по scope-карте, рендер Redoc.**

- **Фреймворк — Nextra:** Next.js-нативный (ноль нового тулчейна, команда знает стек), бесплатный,
  static-export, self-hosted. Гайды — MDX.
- **API-reference — generated, не рукописный:** отдельный `buf.gen.openapi.yaml` (`protoc-gen-openapiv2`,
  **вне** gated `buf.gen.yaml` — codegen-drift гейт не трогается) → полный gateway-OpenAPI →
  `cmd/gen-public-openapi` (Go) пересекает с `api.scopeByMethod` (дропает `keyDenied`/internal/admin,
  инжектит `x-required-scope`) → `openapi.json` только публичной поверхности → Redoc. Источник истины —
  scope-карта; регенер на правку proto/scopes держит доки в синхроне и **честными** (rule #3: внутренних
  эндпоинтов в публичном reference нет).
- **Хостинг — Caddy `docs.{$DOMAIN}` `file_server`** над static export (без нового контейнера). Founder:
  DNS + Caddy-блок.

## Альтернативы

- **Mintlify** (SaaS docs-платформа, лучший API-DX из коробки, нативный OpenAPI-ingest) — **отвергнут**:
  SaaS-зависимость/локин + потенциальная стоимость против self-host позиции; Nextra+Redoc даёт
  профессиональный результат на стеке команды бесплатно.
- **Docusaurus** (+ `docusaurus-openapi-docs`) — мощный, но React-фреймворк вне Next.js-стека команды;
  тяжелее Nextra. Отвергнут в пользу стек-выравнивания.
- **Рукописный markdown-reference** (без OpenAPI-кодогена) — устаревает руками; подрывает DX-ров.
  Отвергнут.

## Последствия

- **+** Профессиональный dev-портал на стеке команды, бесплатный, self-hosted; API-reference **никогда
  не устаревает** (кодоген из proto) и **честен** (только key-accessible, тегнут скоупами).
- **+** CLI/SDK/MCP-доки консолидируются в секцию «Libraries» (поглощает CLI-доки Фазы 3).
- **−** Новый под-проект `docs-site/` (Next.js) + Go gen-tool — поверхность для поддержки; static export
  надо пересобирать на правки.
- **−** Redoc — отдельный reference-вид (не нативные per-endpoint MDX как у Docusaurus-плагина); приемлемо
  для v1.
- **Founder-гейт:** DNS `docs.truetick.gg` + Caddy-блок. До этого портал собирается/превьюится локально.
- Amends ничего; дополняет [ADR-0028](ADR-0028-per-account-api-keys-dual-trust.md) (scope-карта теперь ещё и
  источник публичного API-reference).
