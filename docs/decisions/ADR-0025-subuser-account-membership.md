# ADR-0025: Subusers через per-account membership (Owner/Member + per-user identity)

- **Статус:** Accepted
- **Дата:** 2026-06-15
- **Изменён:** [ADR-0090](ADR-0090-account-security-and-membership.md) (2026-09-23) — удаление бэкапов и управление backup-расписаниями уходят в owner-only; [ADR-0096](ADR-0096-shared-wallet-and-regions.md) (2026-09-23) — пополнять кошелёк может `member`

## Контекст

T1 fast-follow №1 ([гэп-спека](../superpowers/specs/2026-06-15-competitive-gap-closure.md), развилка
**D2**): казуальные комьюнити держат сервер вдвоём-втроём — нужен **co-admin**, который рулит
сервером, но без доступа к биллингу/кошельку и без права удалить сервер.

Текущая trusted-gateway-модель (только что захардена коммитами про `x-account-id`/`ownServer`/
`session_version`): подписанная cookie несёт **только** `account_id` (нет per-user идентичности);
API проверяет ownership как `server.account_id == x-account-id`; `email` глобально уникален;
`GetAccountSecurity` предполагает **1 user : 1 account**; permission-слоя сверх бинарного ownership
+ платформенного `users.role=admin` нет.

Силы: минимально ломать честную модель и анти-абуз ([ADR-0020](ADR-0020-economic-resource-gate.md));
не дать co-admin'у слить кошелёк или удалить сервер; человек хочет иметь **свой** аккаунт **и**
co-admin'ить чужой одним логином; email-инфра (Resend) уже на проде.

## Решение

Ввести per-account **membership** — таблица `account_members(account_id × user_id × role)` с двумя
ролями **Owner / Member** (account-wide scope), **per-user идентичность** в сессии (заголовок
`x-user-id` рядом с `x-account-id`) и permission-гейт `requireMember(account, minRole)` поверх
ownership. Инвайт — **email-линком** (одноразовый токен). **Member верифицирует свой email**
(каждый человек подтверждает почту — анти-абуз). Полный дизайн — [спека](../superpowers/specs/2026-06-15-subusers-membership-design.md).

Кратко, что это влечёт:
- Таблицы `account_members` + `account_invites`; бэкафилл существующих 1:1 → membership `owner`.
- Cookie `tt_session`: +`u`(user_id), +`m`(роль в активном аккаунте); `a` = **активный** аккаунт;
  epoch (`session_version`) остаётся **per-user**; `GetAccountSecurity` перекидывается на ключ `user_id`.
- API: новый `x-user-id`; `ownServer` резолвит `server.account_id` и проверяет членство caller-юзера
  + роль. **Member-allowed:** lifecycle (start/stop/restart), консоль, файлы, бэкапы, метрики,
  MOTD/версия. **Owner-only:** биллинг (кошелёк/топап/`SetServerPlan`), `DeleteServer`, управление
  участниками (invite/remove/role). Платформенный admin (`users.role=admin` — это мы) — оверрайд.
- Membership-изменения действуют **мгновенно** (членство чекается на каждом RPC; cookie `m` — только
  UX), epoch для remove не нужен.
- `email_verified`-гейт ([ADR-0020](ADR-0020-economic-resource-gate.md)) смотрит на **acting-user**
  (member тоже верифицирован), баланс — на активный аккаунт (owner финансирует).

## Альтернативы

- **Subuser как доп. `users`-строка с тем же `account_id` (без membership-таблицы).** Отвергнут:
  человек не может иметь свой аккаунт **и** co-admin'ить чужой одним email/логином; нет чистого
  мультиаккаунта; `email`-UNIQUE мешает.
- **Гранулярная permission-матрица** (console/files/billing/power/delete по галочкам per-user).
  Отвергнут для v1: сложнее UI+API, больше поверхности для дыр; 2 роли покрывают комьюнити-кейс.
  Матрица — возможный fast-follow поверх той же membership-основы.
- **Full-access co-owner** (любой subuser = полные права, включая биллинг/удаление). Отвергнут:
  риск слива кошелька / удаления сервера co-admin'ом подрывает доверие ([ADR-0001](ADR-0001-positioning-honest-host.md)).
- **Per-server делегирование** (ACL на конкретный сервер). Отвергнут (YAGNI): у казуальных комьюнити
  обычно 1 сервер; account-wide проще; вернуться при спросе.
  **Обновление (2026-09-04):** спрос пришёл (клиент с двумя серверами, `aldersmp` + `abyss ffa`) —
  принято ролью `limited` + ACL-таблицей `server_members`, [ADR-0077](ADR-0077-per-server-member-scope.md).

## Последствия

**Плюсы:**
- Закрывает T1 №1: co-admin без передачи денег/удаления — юзкейс №1 нашей ЦА.
- Мультиаккаунт одним логином (свой + чужие), account-switcher.
- Membership чекается живьём → remove мгновенен, без epoch-возни.
- Переиспользует Resend (инвайты) и существующий per-user epoch.

**Минусы / риски:**
- Ломает инвариант «`account_id` = один человек»: cookie +`user_id`, новый `x-user-id`,
  `GetAccountSecurity` на `user_id`, `ownServer` через membership. Трогает session/api/store/панель.
- Нужен account-switcher UX + `/dashboard/members` + `/invite`.
- Каждый server/account RPC надо классифицировать (owner-only vs member-allowed) — **пропуск = дыра**;
  покрыть тестами на оба исхода (как сделали для proxy-proto-гейта).
- Бэкафилл и дефолты не должны сломать существующие 1:1-сессии (старые cookie без `u`/`m`).

**Errata (2026-08-20):** обе строки решения выше — «Membership-изменения действуют **мгновенно**
(членство чекается на каждом RPC; cookie `m` — только UX)» и «Платформенный admin
(`users.role=admin` — это мы) — оверрайд» — были **не реализованы** с даты принятия этой ADR
(2026-06-15) до этой записи, 66 дней. Обе строки выше оставлены как есть (правило 11: запись
«мы это поймали» должна пережить мерж, а не стереть заявленный факт).

Что было на самом деле: `requireMemberOf` при отсутствии заголовка `x-user-id` (а панель его не
слала) возвращал `nil` — трактовал отсутствие как доказательство владения аккаунтом. RPC членство
вообще не проверял; единственным энфорсером роли была подписанная cookie с TTL 24 ч. Отсюда прямо
следовали оба ложных клейма:
- **Мгновенность была перевёрнута.** Membership-изменения не действовали мгновенно — они не
  действовали вовсе на API-стороне. Понижение owner→member или удаление участника сохраняло
  прежние права до истечения TTL cookie (до 24 ч), а не «мгновенно с cookie только для UX».
- **Admin-оверрайда в коде не было.** `requireMemberOf` ничего не знал про `users.role=admin`.
  Обе живые admin-страницы (открытие чужого сервера, `/dashboard/admin/accounts/<id>`) работали
  только потому, что тот же fail-open пропускал платформенного админа как «нет `x-user-id` →
  владелец» — тем же путём, каким проходил и любой member.

Обнаружено не пересказом, а прямым чтением `requireMemberOf` при подготовке роли `limited`
([спека](../superpowers/specs/2026-08-20-per-server-members-design.md), Часть 0, дефекты Д1/Д2).

Что чинит ветка `fix/member-gate-enforcement` (worktree `F:\code\mchost-membergate`, база
`dc8bc3d9`, 6 задач по SDD, 17 коммитов — **на момент этой записи НЕ смержено в develop и НЕ
задеплоено**, merge-gate умышленно не запускался):
- `requireMemberOf` больше не трактует отсутствие `x-user-id` как владение — закрыто `eb69a028`.
- `revalidate()` живьём перечитывает роль участника на каждый чувствительный запрос вместо
  cookie, выставленной при логине, — понижение/удаление действует сразу, без ожидания TTL —
  закрыто `6d702d1e`.
- Обещанный admin-оверрайд реализован явно (`roleRank` + `isPlatformAdmin`), а не как побочный
  эффект дыры, которую он же и заменяет, — `5f3da216`, тестовое покрытие добито `13fdeb0f`.

## Open questions
- Платный апгрейд до permission-матрицы — отдельный fast-follow, не в v1.
- Лимит участников на аккаунт (анти-абуз) — задать дефолт в спеке.

Cross-links: [D2 гэп-спеки](../superpowers/specs/2026-06-15-competitive-gap-closure.md),
[ADR-0020](ADR-0020-economic-resource-gate.md) (анти-абуз/email-verify), [ADR-0001](ADR-0001-positioning-honest-host.md).
