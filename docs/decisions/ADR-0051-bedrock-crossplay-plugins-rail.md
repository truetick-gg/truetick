# ADR-0051: Bedrock crossplay ставится через itzg `PLUGINS`, а не Modrinth-моды

- **Статус:** Accepted
- **Дата:** 2026-07-21
- **Изменён:** [ADR-0091](ADR-0091-bedrock-crossplay-on-metered.md) (2026-09-23) — flat-only гейт снимается: Bedrock crossplay доступен на metered, гейт по типу ядра остаётся

## Контекст

Одноклик Bedrock crossplay (спека [2026-07-03](../superpowers/specs/2026-07-03-bedrock-crossplay-oneclick-design.md)) ставил Geyser и Floodgate как managed-моды с Modrinth и выводил состояние «включено» из двух строк `server_mods`. На Paper это **не могло работать никогда**, что вскрылось на платящем сервере `emberbay` (Paper 26.2, EU) 2026-07-21:

- Modrinth-проект `floodgate` публикует сборки **только** под fabric/neoforge — ноль paper/spigot-сборок за 70 версий с 2023-03-20 (замер `api.modrinth.com/v2/project/floodgate/version`, 2026-07-21);
- у Modrinth-проекта `geyser` есть 629 paper-сборок, но `version_type` у **всех** = `beta`, а itzg по умолчанию резолвит `release` (замер `.../project/geyser/version?loaders=["paper"]`, 2026-07-21).

Итог: включение crossplay на любом Paper-сервере валило install-фазу в `mc-image-helper` **до** старта Java (`No files are available for the project 'Floodgate'…` / `No candidate versions of 'Geyser' … matched versionType=release`). Панель при этом показывала «Server crashed on startup», хотя сервер не крэшился.

Почему не поймали раньше: DEV-QA 2026-07-03 валидировала derived-состояние (строки в БД + порт + UI), а не факт установки; в отчёте прямо: «Bedrock UDP binding ⚠️ не проверен физически».

## Решение

Бандл ставится через itzg-переменную `PLUGINS` (список URL джарок) с двух адресов GeyserMC — это ровно та пара URL, что itzg несёт в собственном `examples/geyser/docker-compose.yml`:

```
https://download.geysermc.org/v2/projects/geyser/versions/latest/builds/latest/downloads/spigot
https://download.geysermc.org/v2/projects/floodgate/versions/latest/builds/latest/downloads/spigot
```

Modrinth из бандла уходит целиком — вместе с ним исчезают обе причины отказа. Сопутствующие решения:

- **Источник правды — колонка `servers.bedrock_crossplay`**, а не вывод из двух строк модов (миграция 0055 бэкфиллит носителей старого бандла и чистит осиротевший порт `19132/udp label='Bedrock'`). `provision.BuildEnv` собирает `PLUGINS` из той же колонки, что показывает панель, — расхождение «показали, но не поставили» невозможно (инвариант честности).
- **Сид `java.auth-type: floodgate`** в `plugins/Geyser-Spigot/config.yml` (seed-once, как perf-пресет). Двух джарок недостаточно: без этого шага Bedrock-игроку всё равно нужен Java-аккаунт (инструкция GeyserMC, `geysermc.org/wiki/floodgate/setup`).
- **Честная диагностика install-фейлов** (`internal/diag`): правила `plugin_no_build_for_version` / `plugin_prerelease_only` / `plugin_file_not_found` / `plugin_unknown` называют виновный плагин и версию вместо «Server crashed on startup». Это же чинит текущее падение `emberbay` (`AuthMe Reloaded` без сборки под 26.2).

Рельс проверен **живым спайком** против `itzg/minecraft-server:java25` + Paper 26.2 (2026-07-21): обе джарки ставятся и грузятся, `PLUGINS=""` снимает **только** свои две джарки по манифесту (юзерская загруженная джарка и `MODRINTH_PROJECTS`-джарки выживают), предзасеянный минимальный конфиг Geyser принимается и `auth-type: floodgate` сохраняется, RakNet отвечает на `19132/udp`.

Это отменяет выбор рельса установки из спеки 2026-07-03; RPC-контракт `SetBedrockCrossplay` не меняется. Flat-only гейт сохранён ([ADR-0039](ADR-0039-extra-ports-derived-flat-only.md): metered-сервер нельзя разбудить RakNet-пакетом). Гейт по типу сервера **не** «не-VANILLA» — он строже: enable проверяет `provision.PaperFamilyPlain(srv.Type, srv.ModpackPlatform)` (та же функция, что использует инсталлятор), пропуская только PAPER/PURPUR/пустой тип. Первая реализация (Task 5 плана) гейтила только VANILLA + modpack, что оставляло дыру: flat FABRIC/FORGE/NEOFORGE мог включить crossplay, панель показывала «установлено», а `BuildEnv` не ставил ничего (гейт-инсталлятор `paperFamilyPlain` строже, чем RPC-гейт) — поймано финальным ревью ветки, закрыто тем, что RPC и инсталлятор теперь зовут одну и ту же экспортированную функцию (`provision.PaperFamilyPlain`), так что разойтись им больше нельзя.

## Альтернативы

- **`geyser:beta` + оставить Floodgate на Modrinth** — отвергнуто: у Floodgate на Modrinth нет paper-сборок в принципе, `:beta` его не спасает.
- **Честно отключить фичу до фикса рельса** — рассматривалось как первый шаг; отвергнуто в пользу сразу рабочего рельса, раз спайк доказал его на живом образе.
- **Пин версий вместо `latest`** — отложено: плавающий `latest` даёт бандлу догонять новую версию MC (это и есть корень инцидента). Цена — плохая сборка апстрима доедет до всех сразу; принято осознанно, обе URL живут одним местом в коде.
- **Префлайт-валидация плагинов против loader+MC-версии** (при добавлении и смене версии) — вынесено из скоупа отдельной задачей: это лечит более широкий класс, чем Bedrock.

## Последствия

- **Плюс:** crossplay реально работает на Paper 26.2 (и следующих версиях — рельс плавающий); панель не врёт про причину install-фейлов; derived-дрейф устранён по конструкции.
- **Плюс:** класс «install-фейл показан как crash» закрыт диагностикой на чтении — переобъясняет и старые сохранённые ошибки.
- **Минус/риск:** плавающий `latest` = плохая сборка GeyserMC ломает всех crossplay-разом. Принято; возврат к пину — отдельным решением, если случится.
- **Операционное:** промоут несёт миграцию 0055 (данные) → `pg_dump` перед промоутом по рулбуку. Готовность фичи подтверждается **живым заходом Bedrock-клиентом на DEV**, не зелёными тестами (именно зелёные тесты пропустили баг в июле).
- **⚠️ Дефект дизайна, найден на проде (2026-07-21):** DEV-пруф был неполным — на первом реальном crossplay-сервере (`emberbay`, за edge) сид Geyser-конфига ломал старт двумя прод-только багами: (1) файл писался под root, игровой uid 1000 не мог стартовать Geyser; (2) сид не слал PROXY-заголовок на backend за edge → «End of stream». DEV не воспроизвёл ни edge+proxy-protocol, ни существующий (не свежий) сервер. Оба починены в `fix/geyser-seed-owner-haproxy` (chown на game-uid + `advanced.java.use-haproxy-protocol`). Урок в спеке. **Вывод:** crossplay нельзя считать готовым по DEV-заходу — обязателен прод-заход на edge-fronted сервере.
- **Follow-up:** префлайт-валидация плагинов (loader+MC-версия) — отдельной карточкой.
