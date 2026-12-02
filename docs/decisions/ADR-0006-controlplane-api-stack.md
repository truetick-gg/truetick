# ADR-0006: Стек control-plane API и персистентности

- **Статус:** Accepted
- **Дата:** 2026-06-05

## Контекст

Фаза 1 / A1 ([спек](../superpowers/specs/2026-06-05-phase1-controlplane-foundation-design.md)) превращает прототип в сервис: нужен API (его дёргают панель, Telegram, биллинг) и персистентность серверов/состояния в Postgres ([ADR-0004](ADR-0004-tech-stack.md) зафиксировал Postgres, но не уточнял слой доступа и стиль API).

## Решение

- **API: gRPC + grpc-gateway.** Proto-контракты (`proto/controlplane/v1`) → gRPC (:9090) для типизированных internal-вызовов + авто-REST/JSON (:8080) для веб-панели/Telegram. Codegen: `protoc-gen-go`, `protoc-gen-go-grpc`, `protoc-gen-grpc-gateway`.
- **Auth: статический API-ключ** (unary-interceptor, метаданные `x-api-key`), из env. Аккаунты/OAuth — позже (с биллингом/панелью).
- **Доступ к БД: pgx/v5 + sqlc.** Типобезопасный Go из SQL (sqlc), драйвер pgx.
- **Миграции: goose** (встроенные SQL).
- **Локальная БД: docker-compose** (Postgres).

## Альтернативы

- **Чистый REST (net/http/chi) без gRPC.** Проще, но теряем типизированные контракты для service-to-service; выбрали gRPC+gateway за оба мира (решение пользователя).
- **ORM (GORM / ent).** Отвергнуто: sqlc даёт явный SQL + типобезопасность без рантайм-магии ORM.
- **golang-migrate вместо goose.** Эквивалент; goose проще встраивается и поддерживает Go-миграции при необходимости.
- **Postgres enum для state.** Отвергнуто: text + проверка в коде (`lifecycle.CanTransition`) проще для миграций.

## Последствия

- **+** Типизированные контракты + REST из коробки; чистый SQL-слой; durable-состояние.
- **+** Один источник истины (Postgres), кэш в `registry` для hot-path прокси.
- **−** Codegen-tooling (protoc/buf, sqlc) — нужен Makefile/buf и шаги генерации в CI.
- **−** gRPC+gateway тяжелее чистого REST на старте; оправдано ростом числа потребителей API.
- **Открыто:** стратегия тест-БД (testcontainers vs внешняя) — в плане; реконсиляция кэш↔store и Docker-дрейф — Фаза 1+.
