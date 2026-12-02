# ADR-0028: Per-account scoped API-ключи (dual-trust auth-модель)

- **Статус:** Accepted
- **Дата:** 2026-06-21
- **Amended by:** [ADR-0034](ADR-0034-cli-terminal-native-onboarding.md) (CLI-native выдача ключей), [ADR-0035](ADR-0035-developer-docs-portal-nextra.md) (scope-карта фильтрует публичные доки)

## Контекст

AI-native / dev-платформа ([[ai-native-dev-platform-idea]]) — serious bet основателя. **Stage 0**
(prerequisite для MCP/SDK/CLI) — **per-account API-ключи со скоупами**: разработчик/агент должен
управлять своими серверами программно, своим ключом, ограниченным least-privilege скоупами.

Текущая auth-модель — **trusted-gateway** ([ADR-0025](ADR-0025-subuser-account-membership.md)):
`APIKeyInterceptor` проверяет **один общий** `MCHOST_API_KEY`; держит его только панель/бот
(co-located, REST/gRPC слушают loopback). Панель ассертит `x-account-id`/`x-user-id` из подписанной
сессии; API **доверяет** этим заголовкам и проверяет ownership как `server.account_id == x-account-id`.
То есть «кто звонит» = «панель», а «за кого» = ассертнутый заголовок. Внешний вызывающий с
**собственным** ключом, привязанным к **своему** аккаунту, в эту модель не вписан.

Силы: не сломать существующую trusted-gateway-дорожку (панель/бот работают как есть); ключ **не должен**
позволять действовать за чужой аккаунт (в отличие от панели, которая по дизайну может назвать любой
account); скоупы должны **реально** ограничивать (иначе ложная безопасность); честность/анти-абуз
([ADR-0020](ADR-0020-economic-resource-gate.md)) — least-privilege по умолчанию.

## Решение

Ввести **вторую trust-дорожку** в `x-api-key`-перехватчике — два класса credential, различаемых по
**префиксу**:

1. **Service-ключ** (`MCHOST_API_KEY`, существующий): trusted-gateway. Доверяет ассертнутым
   `x-account-id`/`x-user-id`, полный доступ, **без** скоуп-лимитов. Поведение не меняется.
2. **Per-account ключ** (`ttk_<random>`, новый): внешний вызывающий. Резолвится по **sha256-хэшу** в
   `(account_id, scopes, revoked?)`. **Привязывает** вызывающего к аккаунту ключа — `callerAccount(ctx)`
   возвращает аккаунт ключа, **игнорируя** любой пришедший `x-account-id` (ключ физически не может
   действовать за чужой аккаунт). Скоупы энфорсятся **per-RPC** (карта RPC→required-scope); нет скоупа
   → `PermissionDenied`. Все существующие `ownServer`/`requireMemberOf` работают как есть поверх
   привязанного аккаунта.

Ключи — **account-level** (создаёт owner), секрет показывается **один раз**, хранится только хэш
(как пароль). Скоупы — coarse фикс-набор (`servers:read/write`, `console`, `files:read/write`,
`backups`, `billing:read`).

**Границы Stage 0:** ключи и enforcement строятся и тестируются, но **публичной выкладки наружу нет**
(REST остаётся loopback). Публичный `api.truetick.gg` + MCP/SDK/CLI — **Stage 1+**. Дорожка готова и
энфорсит скоупы (defense-in-depth до экспозиции), но реальный внешний трафик появится позже.

## Последствия

**Плюсы:** dev-ICP разблокирован одним foundation-кирпичом (общий с [[b2b-wholesale-platform-idea]]);
trusted-gateway не тронут; account-binding делает cross-account невозможным конструктивно; скоупы
энфорсятся сразу — ключ-дорожка корректна к моменту экспозиции.

**Минусы / долги:** ключ-дорожка в Stage 0 **дормантна** (нет публичного caller'а до Stage 1) — полный
e2e появится с выкладкой; нужен per-RPC scope-маппинг и его поддержка при добавлении RPC; rate-limit
per key, per-user ключи, per-server скоупы, авто-expiry/ротация — **отложены** (нужны к/после
экспозиции). Префиксное различение credential требует, чтобы service-ключ **не** начинался с `ttk_`
(гарантируется генерацией/конфигом).

**Альтернативы:** (1) только trusted-gateway + панель проксирует всё (отвергнуто — не даёт
программного доступа внешнему dev/агенту, цель Stage 0); (2) OAuth2/JWT (отвергнуто для Stage 0 —
оверкилл, ключи проще для dev-DX «один токен»); (3) per-user токены вместо per-account (отложено —
идея-док просит per-account; per-user = fast-follow при субusers-спросе).

Полный дизайн — [спека 2026-06-21](../superpowers/specs/2026-06-21-api-keys-stage0-design.md).
