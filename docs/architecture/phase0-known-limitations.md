# Фаза 0 — известные ограничения и hardening для Фазы 1

Прототип сознательно минимален (см. [спек](../superpowers/specs/2026-06-04-phase0-wake-on-join-design.md)). Зафиксированные по ходу реализации/ревью моменты, которые НЕ блокируют Фазу 0, но требуют внимания в Фазе 1.

## Структурное решение: разрыв импортного цикла

В плане `lifecycle.controller` напрямую импортировал `registry`, а `registry.Backend` встраивает `lifecycle.State` → цикл `lifecycle → registry → lifecycle`. Разорван **dependency inversion**:
- `lifecycle.ServerStore` (интерфейс) + `lifecycle.ServerRecord` (узкий DTO: ID/Container/Addr/State) объявлены в `lifecycle`.
- `registry.Registry` неявно удовлетворяет `ServerStore`; его `Get(id)` возвращает `lifecycle.ServerRecord`, `Resolve(host)` по-прежнему возвращает `registry.Backend`.

Это чистое решение для прототипа. Лёгкая несогласованность (`Resolve→Backend`, `Get→ServerRecord`) и дублирование полей `Backend`↔`ServerRecord` приемлемы сейчас. В Фазе 1 рассмотреть вынос доменных типов (`State`, record) в leaf-пакет `internal/server`, чтобы убрать дублирование.

## Hardening-пункты Фазы 1

| Приоритет | Что | Где |
|---|---|---|
| ~~Important~~ **РЕШЕНО (Фаза 1/A1)** | ~~`Hibernate` не координируется с in-flight `EnsureRunning`~~ → per-server `sync.Mutex` на весь ensure/hibernate; `CanTransition` валидируется. | `internal/lifecycle/controller.go` |
| ~~Minor~~ **РЕШЕНО (Фаза 1/A1)** | ~~`controller.results` растёт без эвикции~~ → map `results`/`inflight` убраны при переходе на per-server lock. | `internal/lifecycle/controller.go` |
| ~~Minor~~ **РЕШЕНО (Фаза 0)** | ~~TCP-only readiness~~ → заменено на `mcStatusProber` (полноценный MC status-ping) после того, как реальный прогон показал ложный positive из-за публикации порта Docker. См. [ADR-0005](../decisions/ADR-0005-phase0-results.md). | `internal/lifecycle/readiness.go` |
| Minor | `proxy.Handle` не ставит `SetReadDeadline` на входящий conn: завис­ший после handshake клиент держит горутину в `ReadPacket` бесконечно. | `internal/proxy/proxy.go` |
| Minor | `registry.Cache.GetServer` делает full `ListServers`-скан (БД) на каждый вызов; API дёргает его дважды на start/stop. Добавить прямой `store.GetServer(id)` в `ServerStore`. | `internal/registry/registry.go` |
| Minor | proxy `Ensure`-замыкание захватывает корневой `context.Background()`: разбудку нельзя прервать при дисконнекте игрока (держит per-server lock до `startTimeout`). | `cmd/controlplane/main.go` |
| Minor | API-ключ сравнивается обычным `!=` (не constant-time). Для статичного internal-ключа ок; для прод-секретов — `hmac.Equal`. | `internal/api/auth.go` |
| Note | Дрейф `state` в БД vs реальное состояние Docker-контейнера (контейнер упал вне нашего ведома) — нужна реконсиляция. | Фаза 1+ |
| Note | Race-детектор на Windows требует CGO/MinGW; в CI гонять на Linux (`-race` без отдельного GCC). | CI |

## Single-flight — подтверждённая корректность

`EnsureRunning` single-flight корректен на success-path: `SetState(RUNNING)` выполняется до `delete(inflight)`, поэтому поздние вызовы видят RUNNING и выходят рано (без второго старта). Failure-path = корректный single-flighted retry новой когортой. Подтверждено ревью и `go test -run EnsureRunning -race`.

## Cold-start (оговорка ADR-0005) — статус A2

Замер A2-спайка ([a2-coldstart-results.md](../research/a2-coldstart-results.md), [ADR-0007](../decisions/ADR-0007-a2-coldstart-spike.md)) показал: **boot-tuning (AppCDS/флаги/чанки) не двигает end-to-end cold-start** (~12 s, узкое место — контейнер/JVM-bootstrap, не Paper-init). A2.2-спайк CRIU на VPS ([a2.2-criu-results.md](../research/a2.2-criu-results.md), [ADR-0008](../decisions/ADR-0008-a2.2-criu-results.md)): CRIU работает (checkpoint create ок), но **`docker checkpoint`-restore сломан** → через Docker no-go; реальный CRIU требует runc/podman (отложено). **~12 s принимаем как «достаточно хорошо»**; следующий рычаг восприятия — **Limbo / лёгкий образ**.
