# ADR-0034: Terminal-native онбординг dev-CLI (unauth-эндпоинты + device-flow + Paddle server-API)

- **Статус:** Accepted
- **Дата:** 2026-06-30

## Контекст

dev-CLI `truetick` (Фаза 2, [спека](../superpowers/specs/2026-06-30-dev-cli-phase2-onboarding-design.md))
должна дать разработчику путь **zero → играю** целиком из терминала: регистрация, подтверждение почты,
оплата, вход. На `develop` уже есть Stage 0 (`ttk_` ключи, [ADR-0028](ADR-0028-per-account-api-keys-dual-trust.md))
и Stage 1a (публичный edge), но:

- Минт `ttk_` доступен только из owner-сессии панели — у CLI нет пути получить ключ программно.
- `Signup`/`Login` RPC не отдают сессионный токен (контракт — панель сама минтит cookie) и сидят за
  service-key-интерцептором (нет unauth-входа).
- Нет device-flow и нет server-side создания Paddle-checkout (только приём webhook).

Силы: **terminal-native UX** vs **минимизация новой публичной attack-surface на живом проде**
(инвариант честности/безопасности — rule #3; основатель security-сознателен). Карту в терминал вводить
нельзя (PCI/MoR — Paddle = MoR).

## Решение

**Вариант A.** Онбординг из терминала через:

1. **Unauth публичные эндпоинты** `POST /v1/public/signup|login` — raw HTTP-хендлеры на публичном
   `parentMux` (минуют key-интерцептор, паттерн SSE/webhook). Создают/верифицируют аккаунт
   (reuse `CreateUserAccount`/bcrypt) и **минтят `ttk_` ключ с `AllScopes`** (least-privilege:
   без admin/key-mgmt/billing-write). Защита: **per-IP rate-limit** (reuse `RateLimiter`, паритет с
   панелью — signup 5/ч, login 10/10м), `mail.ParseAddress`+CRLF-guard, constant-time bcrypt +
   dummy-hash anti-enumeration. Email-verify-гейт на start/bake **сохраняется** (минтнутый ключ его не
   обходит).
2. **Device-flow** для `login` (дефолт): таблица `device_codes` + `start`/`poll` (unauth, секрет =
   `device_code`) + `ApproveDeviceCode` RPC из **залогиненной панели** (`/dashboard/cli-auth`;
   `keyDenied` — ключам недоступно). Минтнутый секрет хранится в строке **транзиентно** (single-use,
   TTL 10м, стирается при выдаче). `--password` — узкий headless/CI-фоллбек через unauth login.
3. **CLI top-up** через **browser-handoff**: `CreateCheckoutLink` (scope `billing:read` — пополняет
   только **свой** аккаунт) зовёт Paddle server-API `POST /transactions` (`PADDLE_API_KEY`) → hosted
   checkout-URL с `custom_data.account_id` → CLI открывает браузер + поллит кошелёк. Карта — только в
   браузере.

## Альтернативы

- **(B) Browser-handoff на всё** (ноль unauth-эндпоинтов; `signup` и `login` через панель + device-flow).
  Меньше attack-surface и больше re-use, безопаснее. **Отвергнут основателем** в пользу прямого
  CLI-native signup (пароль вводится в терминале) — UX-приоритет.
- **(C) Онбординг только в дашборде** (CLI несёт лишь `login --key`). Минимальная поверхность, но
  подрывает цель «terminal-native». Отвергнут.

## Последствия

- **+** Полный жизненный цикл из терминала; максимум переиспользования (`CreateUserAccount`,
  `CreateApiKey`, `RateLimiter`, публичный edge, Paddle webhook).
- **−** Новая публичная unauth attack-surface (signup/login) на живом бэкенде — митигирована (per-IP
  rate-limit, anti-enum, least-privilege ключ, email-verify-гейт цел, ключ отзываем в дашборде).
- **−** Транзиентное хранение минтнутого секрета в `device_codes` (single-use/TTL/авто-эвикция —
  стандарт OAuth device-grant).
- **−** Новый серверный секрет `PADDLE_API_KEY` + зависимость от Paddle server-API; **founder-гейт** —
  без него `topup` инертен (фоллбек на дашборд). Стройка/тесты не зависят (Paddle-API мокается).
- Amends [ADR-0028](ADR-0028-per-account-api-keys-dual-trust.md): добавляет CLI-native путь выдачи ключей
  (раньше — только owner-сессия панели). Per-user ключи (vs per-account) — по-прежнему фоллоу-ап.
