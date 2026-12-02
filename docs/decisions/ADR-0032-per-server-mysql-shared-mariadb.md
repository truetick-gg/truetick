# ADR-0032: MySQL для плагинов — shared always-on MariaDB на ноду, scoped-БД per-server

- **Статус:** Accepted
- **Дата:** 2026-06-25

## Контекст

Многие плагины (LuckPerms, CoreProtect, Essentials и т.п.) хотят MySQL/MariaDB вместо SQLite/flatfile —
для производительности и шаринга между серверами. Сейчас БД нет вовсе. Это **Ф4** эпика
[полноты управления сервером](../superpowers/specs/2026-06-23-server-management-completeness-design.md)
(помечено «Р1 → новый ADR»).

Ограничения, формирующие решение:

- **Инвариант честности / scale-to-zero** ([ADR-0001](ADR-0001-positioning-honest-host.md),
  [ADR-0002](ADR-0002-c-core-metered-from-day-1.md)): спящий MC-контейнер не крутится; БД-движок в простое
  ~0 CPU, хранит крошечные данные плагинов. Always-on БД **не** нарушает scale-to-zero (нет скрытого
  CPU-оверселла), но её фиксированный CPU/RAM-футпринт надо **вычесть из ёмкости ноды** (анти-оверселл кодом).
- **Мульти-регион** ([ADR-0027](ADR-0027-multi-region-control-agent-split.md)): БД-движок и провижининг
  (CREATE DATABASE/USER/GRANT) живут на **agent-ноде** (она держит Docker/файлы/RCON); control хранит
  только метаданные (server_id → db_name/db_user/host/port/password). agent остаётся DB-less в смысле
  control-Postgres, но получает **MySQL-admin-коннект** к локальной MariaDB.
- **Сетевая модель данных-плоскости** (факт по коду `internal/lifecycle/engine.go`): MC-контейнеры — на
  **дефолтном docker bridge** с порт-паблишем на `127.0.0.1`; **нет** кастомной/host-сети для MC,
  `NetworkingConfig` в `Create` сейчас `nil`. Контейнер на bridge достаёт хост по **gateway-IP** бриджа
  (обычно `172.17.0.1`), не по `127.0.0.1` (это его собственный loopback).
- **Хранение пароля БД**: пароль должен быть **извлекаемым** (плагин-конфиг хранит его постоянно) — в
  отличие от SFTP ([ADR-0031](ADR-0031-sftp-per-server-jailed-daemon.md)), где пароль one-time + только хеш.
  Извлекаемых секретов в БД сейчас нет (SFTP/юзеры — хеш; RCON/Paddle — конфиг-файлы) → это новое решение.

## Решение

**Одна always-on MariaDB на agent-ноду (compose-сервис), каждому серверу — отдельная БД + scoped-юзер
(права только на свою БД); провижининг через agent (SQL-admin-коннект); плагины коннектятся по
discovered docker-bridge-gateway-IP; пароль хранится извлекаемым в метаданных control-плоскости.**

Детали:

1. **MariaDB — compose-сервис** (`mariadb`) на каждой ноде (`compose.prod.yml` + `compose.agent.yml` +
   локальный `docker-compose.yml`), `network_mode: host`, data-volume под `/srv/mchost/`, admin/root-пароль —
   из compose-env (оператор задаёт). **Не** agent-SDK-managed (декларативно, видно оператору, restart-policy,
   версия пинится). Контейнер НЕ называется `mc_<...>` (во избежание коллизии с reconcile/Deprovision —
   те name-addressed по `mc_<id>`).
2. **Connectivity (ключевая развилка — выбрано «gateway-IP», отклонено «named-network»):**
   - Agent-admin → MariaDB: `127.0.0.1:3306` (конфиг `dataPlane.database.{host,port,adminUser,adminPassword}`).
   - MC-плагины → MariaDB: по **gateway-IP** дефолтного docker-bridge. Agent на старте делает
     `docker network inspect bridge` → берёт `Gateway` → это `host`, который пишется в метаданные и
     показывается юзеру в панели. MariaDB слушает на всех интерфейсах (`bind-address=0.0.0.0`), **3306
     закрыт ufw снаружи** (доступ только loopback + docker-bridge) — gateway-IP не маршрутизируется извне.
   - **Почему не named-network + DNS:** потребовало бы первого в проекте `NetworkingConfig` в
     `dockerEngine.Create` → блас-радиус на **все** MC-контейнеры (риск сломать провижининг всех серверов
     ради opt-in фичи). gateway-IP **не трогает** MC-create-путь → минимальный риск. Цена — host в панели
     выглядит как внутренний IP (это и нужно: доступен только из MC-контейнера, не публично).
3. **Provisioning на agent** (`internal/clustersvc` `DatabaseOps`): `database/sql` + `go-sql-driver/mysql`
   (новые зависимости, **только agent-сайд**). `CreateDatabase` → `CREATE DATABASE <name>` +
   `CREATE USER <user>@'%' IDENTIFIED BY <pw>` + `GRANT ALL ON <name>.* TO <user>` (scoped — права только
   на свою БД, без глобальных). `RotateDbPassword` → `ALTER USER ... IDENTIFIED BY`. `DropDatabase` →
   `DROP DATABASE` + `DROP USER`. Имена детерминированы и **валидируются** (анти-SQL-инъекция: db/user из
   `s<server-id-hash>`, только `[a-z0-9_]`, ≤64; идентификаторы бэктик-квотятся). Новые NodeService-RPC в
   `cluster.proto` (unary): `CreateDatabase`/`DropDatabase`/`RotateDatabasePassword`.
   > **Поправка 2026-09-23 (sec-02).** Имена больше не детерминированы. Реализация брала не хеш, а сам id
   > сервера с вырезанными символами вне `[a-z0-9_]`, поэтому `a-b` и `ab` (валидные id разных аккаунтов)
   > получали на общей ноде одну БД и одного пользователя `sab`, а переименованный сервер оставлял своё
   > имя БД новичку под старым id. Второе «Create database» усыновляло чужую БД (`IF NOT EXISTS`), rotate
   > выдавал к ней рабочий пароль, drop и удаление сервера её уничтожали. Теперь имя БД и пользователя —
   > случайное неизменяемое `s_` + 12 hex (48 бит, `crypto/rand`), выданное при создании и сохранённое в
   > `server_databases.db_name`; rotate, drop и удаление сервера работают только по сохранённому значению.
   > `CreateDatabase` идёт без `IF NOT EXISTS` и отказывает (`dbprov.ErrExists`), если БД или пользователь
   > уже существуют, убирая за собой только созданное им самим. Старые строки сохраняют свои имена.
   > `UNIQUE(db_name)` в схеме пока нет: сначала read-only аудит дублей на проде. Суть решения
   > (shared MariaDB на ноду, scoped-БД на сервер) не меняется.
4. **Метаданные** (control-Postgres, миграция 0030 `server_databases`): `server_id (FK CASCADE)`, `db_name`,
   `db_user`, `db_password` (**извлекаемый, plaintext**), `host`, `port`, `created_at`. Один сервер = одна
   БД (v1). Control-RPC `CreateServerDatabase`/`DropServerDatabase`/`RotateServerDatabasePassword`
   (owner-gated), панель — таб «Database» (показ кред + copy + rotate + drop).
   - **Threat-model для plaintext-пароля:** компрометация control-Postgres = тотальная компрометация и так
     (там кошельки, сессии, хеши); db_user скоупан правами только на свою крошечную plugin-БД (без FILE/
     PROCESS/глобальных). Извлекаемость обязательна (плагин-конфиг). Шифрование-at-rest — возможный
     follow-up, не блокер v1. (SFTP — анти-прецедент: там НЕ нужна извлекаемость → хеш.)
5. **Drop при удалении сервера:** в `DeleteServer` (под `WithServerLock`, до `Deprovision`) зовём
   `DropServerDatabase` (drop БД+юзера на ноде), затем CASCADE дропает metadata-строку с `servers`.
6. **Ёмкость (анти-оверселл):** фиксированный MariaDB CPU/RAM-футпринт вычитается из `dataPlane`
   capacity-конфига оператором (доком). Capacity-аккаунтинг registry-driven + name-addressed → MariaDB-
   контейнер невидим для CPU/RAM-учёта (не в `byID`), reconcile его не трогает (см. карту Ф4).
7. **Disk-quota (DB-size):** размер БД = `SUM(data_length+index_length)` по `information_schema` per db_name.
   v1: учитывается для серверов на **локальной** ноде (где quota-воркер и MariaDB co-located = NA);
   remote-нода DB-size наследует тот же мульти-регион-гэп, что и dir-size (известный, вне Ф4). Не блокер.

## Последствия

- **Плюсы:** паритет (разблокирует ~половину плагинов), честность сохранена (scale-to-zero не нарушен,
  футпринт вычтен из ёмкости), мульти-регион-корректно (provisioning на правильной ноде через Router),
  минимальный блас-радиус (MC-create-путь не тронут).
- **Минусы / принятые компромиссы:** plaintext db_password (threat-model задокументирован); gateway-IP как
  host (внутренний, требует ufw-закрытия 3306); end-to-end «плагин коннектится» валидируется только на
  реальном Docker-хосте (оператор/прод) — agent-DatabaseOps (CREATE/DROP/GRANT) интеграционно тестируется
  против локального MariaDB-контейнера (docker-volume), но «MC-контейнер достаёт MariaDB по gateway-IP» —
  сетевой факт, проверяется на боксе.
- **Новые зависимости:** `go-sql-driver/mysql` + `database/sql` (agent-сайд only; control-store остаётся pgx).

## Отклонено

- **Per-server DB-контейнер** (жизненный цикл = сервер): чище «по нулям во сне», но +RAM/CPU на сервер и
  много движущихся частей; для крошечных plugin-БД оверкилл (epic Р1).
- **Named docker-network + DNS** (`mariadb:3306`): идиоматичнее, но требует `NetworkingConfig` на каждом
  MC-контейнере (блас-радиус на весь провижининг) — отклонено в пользу gateway-IP.
- **agent-SDK-managed MariaDB-контейнер** (boot-time ensure через Docker SDK): больше кода/failure-mode'ов;
  compose-сервис проще и декларативнее для always-on инфра-зависимости.
- **Хеш пароля (как SFTP):** невозможно — плагин-конфигу нужен извлекаемый пароль.
