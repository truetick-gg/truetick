# ADR-0031: SFTP — per-server jailed Go-демон с push-кредами на ноды

- **Статус:** Accepted
- **Дата:** 2026-06-24

## Контекст

Файловый доступ сейчас — только веб-файл-менеджер ([Ф1b read-access](../superpowers/plans/2026-06-23-server-files-read-access.md) +
[Ф1a mutations](../superpowers/plans/2026-06-24-server-files-mutations.md)): inline-чтение до 8 MiB,
generic download, rename/move/mkdir/copy. SFTP остаётся пробелом паритета (есть у всех платных
конкурентов) — нужен для bulk-загрузки миров/паков внешними клиентами (FileZilla/WinSCP). Это **Ф5**
эпика [полноты управления сервером](../superpowers/specs/2026-06-23-server-management-completeness-design.md)
(там помечено «Р2 → новый ADR»).

Ограничения, формирующие решение:

- **Мульти-регион** ([ADR-0027](ADR-0027-multi-region-control-agent-split.md)): EU-агент **DB-less**;
  control держит БД/auth. Любая auth-схема не должна давать агенту БД.
- **Инвариант честности** ([ADR-0001](ADR-0001-positioning-honest-host.md)) + scale-to-zero: доступ к
  файлам **не должен будить** спящий сервер и **не должен метериться** (данные персистентны на диске).
- **Jail кодом**: `internal/files` уже джейлит per-server через `os.OpenRoot` (kernel-jail, Go 1.24).
- **ЦА — казуальные комьюнити**: вход должен быть низкопороговым (пароль, не SSH-ключ).
- Цепочка `cluster.proto`: control→agent (`NodeService`), agent→control (`ControlService`:
  `WatchServers` стримит `ServerSpec` агенту, `AuthorizeWake`/`ReportStats`).

## Решение

**Собственный Go SFTP-демон на каждой ноде, джейленный per-server через существующий `os.OpenRoot`,
с per-server паролем; хеш пароля пушится на ноды внутри `ServerSpec`, нода валидирует логин локально.**

Детали:

- **Демон** (`internal/sftp`): `golang.org/x/crypto/ssh` (server) + `github.com/pkg/sftp` (handlers).
  Один listen-порт на ноду (config `sftp.listen`, деф. `:2222`). Запускается на NA (control+agent
  co-located) и на EU-агенте. **НЕ** системный OpenSSH/chroot — свой демон переиспользует
  `files.FileStore` jail (нет OS-аккаунтов, полный контроль auth, портируемо).
- **Username = id сервера**; роутинг по username на одном порту (без per-server портов, без аллокатора).
- **Креды — per-server, пароль** (решение основателя 2026-06-24): `EnableSftp` генерит токен, хранится
  только **хеш (argon2id)** в `servers.sftp_password_hash` + флаг `servers.sftp_enabled` (новая миграция);
  plaintext показывается **один раз**, есть rotate/disable. **Opt-in**: демон принимает логин только для
  серверов с `sftp_enabled` и непустым хешем.
- **Мульти-регион auth (крукс):** control добавляет `sftp_enabled` + `sftp_password_hash` в `ServerSpec`,
  который уже стримится агенту через `ControlService.WatchServers`. Нода валидирует SFTP-логин **локально**
  против закешированного хеша → агент остаётся **DB-less**, auth быстрый и переживает кратковременную
  недоступность control. Нового agent→control RPC не нужно.
- **Не будит / не метерит:** handlers ходят только в `files` (персистентный том), никогда в `lifecycle`;
  сессия не влияет на состояние сервера и не учитывается биллингом.
- **Безопасность:** host-key (ed25519) генерится и персистится per-node (стабилен между рестартами);
  rate-limit на auth-фейлы (per-IP), лимит сессий/сервер; порт за файрволом (ufw) на проде; rotate рвёт
  живые сессии. Хеш — argon2id.
  > **Дополнение 2026-09-23 (sec-07).** Проверка пароля — argon2id-верификация до аутентификации, в том же
  > процессе, что wake-прокси, метеринг и провижининг, и раньше число таких проверок ничем не
  > ограничивалось: N параллельных pre-auth соединений с одного IP держали N верификаций по 64 МиБ. Теперь
  > одновременно идёт не больше `MaxConcurrentAuth` проверок на ноду (деф. 4); сверх лимита попытка сразу
  > отклоняется, без проверки и без штрафа. С одного IP — не больше `MaxPreauthPerIP` неаутентифицированных
  > соединений (деф. 3). Штраф IP начисляется за каждую неудачную попытку пароля в момент неудачи;
  > рукопожатие без попытки пароля считается один раз, как раньше. Новые хеши — argon2id m=19 МиБ, t=2,
  > p=1 (минимум OWASP), хеши на 64 МиБ проверяются по своим параметрам до ротации пароля.
- **API/панель:** owner-gated RPC `EnableSftp`/`RotateSftpPassword`/`DisableSftp`; карточка «SFTP access»
  в настройках сервера (тоггл, host:port + username, пароль-однократно, rotate/disable).

## Альтернативы

- **Системный OpenSSH + chroot per-server** — переиспользует зрелый демон, но требует OS-аккаунтов/PAM на
  ноду, плохо ложится на per-server динамику и на DB-less агента; джейл вне нашего `os.OpenRoot`-инварианта.
  Отвергнуто.
- **Auth через agent→control RPC на каждый коннект** (агент спрашивает control про пароль) — не нужен sync
  хешей, но добавляет RTT на логин и хрупкость при недоступности control. Push-хеш-в-ServerSpec проще и
  устойчивее (агент уже подписан на спеки). Отвергнуто в пользу push.
- **SSH-ключ вместо пароля** — безопаснее, но порог входа выше для казуальной ЦА. Отвергнуто для v1
  (ключ — возможный fast-follow).
- **Per-account / per-subuser креды** — удобнее при многих серверах / гранулярнее, но per-account джейл в
  мульти-регионе сложен (серверы аккаунта на разных нодах), per-subuser — много UI/модели. Отвергнуто для
  v1 в пользу per-server (ложится на trusted-gateway; per-user — позже).
- **Только веб-файл-менеджер (текущее)** — осознанная честная замена ранее ([competitive-gap-closure](../superpowers/specs/2026-06-15-competitive-gap-closure.md) T3),
  но упирается в капы и bulk-UX; эпик вернул SFTP в скоуп по запросу основателя.

## Последствия

- **Плюсы:** паритет с конкурентами по bulk-доступу; переиспользует аудированный `os.OpenRoot` jail и
  существующий spec-push (минимум новой инфры); агент остаётся DB-less; не подрывает честность (no-wake,
  no-meter); один порт на ноду.
- **Минусы/риски:** новый интернет-порт = поверхность скана/брутфорса (митигируется rate-limit + ufw +
  argon2id + opt-in); новые зависимости (`pkg/sftp`, `x/crypto/ssh` — под Dependabot/govulncheck CI);
  пароль (не ключ) — слабее ключа, ротация обязательна в UX; запись во время работы сервера допускается
  (как у конкурентов) — конкурентные правки файлов на свой риск пользователя.
- **Влечёт:** миграция (`sftp_enabled`/`sftp_password_hash`), расширение `ServerSpec` (proto cluster) +
  spec-push, новый пакет `internal/sftp`, RPC + панель, config-блок `sftp`, ufw-правило в deploy-доке,
  host-key в прод-сетапе. Реализация — отдельный spec → план(ы) (daemon-core → creds+multi-region →
  api+panel), TDD + security-review. Связано: [ADR-0027](ADR-0027-multi-region-control-agent-split.md),
  [ADR-0001](ADR-0001-positioning-honest-host.md), [ADR-0020](ADR-0020-economic-resource-gate.md) (квота
  диска через файлы применяется и к SFTP-записи), [ADR-0025](ADR-0025-subuser-account-membership.md)
  (per-subuser SFTP — будущее).
