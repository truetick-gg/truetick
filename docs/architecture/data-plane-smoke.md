# Data-plane smoke (реальный Docker)

> Ручной интеграционный прогон провижининга. Юнит-тесты покрывают логику на фейках; этот smoke проверяет реальный `dockerEngine` (create/start/stop/remove) на хосте с Docker. Дизайн — [../superpowers/specs/2026-06-06-data-plane-provisioning-design.md](../superpowers/specs/2026-06-06-data-plane-provisioning-design.md), [ADR-0011](../decisions/ADR-0011-data-plane-direct-docker.md).

## Подготовка

```bash
docker pull itzg/minecraft-server:latest        # большой образ; один раз
docker compose up -d                            # Postgres
export DATABASE_URL='postgres://mchost:mchost@127.0.0.1:5432/mchost?sslmode=disable'
export MCHOST_API_KEY='dev-key'
cp config.example.yaml config.yaml              # выставить dataPlane.rconPassword; cores/ramMb под хост
go run ./cmd/controlplane config.yaml &
```

## Прогон

```bash
# 1. create -> провижинит РЕАЛЬНЫЙ контейнер (создан, остановлен)
curl -s -X POST -H 'x-api-key: dev-key' \
  -d '{"id":"s1","hostname":"survival","container":"mc_s1","ramMb":2048}' \
  http://127.0.0.1:8080/v1/servers
# ожидаем addr "127.0.0.1:25600" в ответе

# 2. проверить лимиты + порт (honesty в инфре)
docker inspect mc_s1 --format '{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}} {{json .HostConfig.PortBindings}}'
# Memory=2147483648 (2048 MiB), NanoCpus=1000000000 (1.0), 25565/tcp -> 127.0.0.1:25600

# 3. wake -> контейнер стартует, становится ready
curl -s -X POST -H 'x-api-key: dev-key' -d '{}' http://127.0.0.1:8080/v1/servers/s1:start
./mcping 127.0.0.1:25600          # ready (или подключиться MC-клиентом к localhost:25600)

# 4. capacity (опц.): при cores=2/headroom=1 второй активный сервер должен получить отказ
#    (создать s2, попробовать :start -> 500 "node at capacity")

# 5. stop + delete -> контейнер удалён
curl -s -X POST -H 'x-api-key: dev-key' -d '{}' http://127.0.0.1:8080/v1/servers/s1:stop
curl -s -X DELETE -H 'x-api-key: dev-key' http://127.0.0.1:8080/v1/servers/s1
docker ps -a --format '{{.Names}}' | grep -q mc_s1 && echo "STILL THERE (bug)" || echo "removed ✓"
```

## Что проверяем
- Контейнер создан с `--memory`/`--cpus`/портом из конфига (инвариант честности в инфре).
- `addr` указывает на проброшенный порт; wake-on-join сплайсит игрока.
- `EnsureRunning` отказывает при переполнении ёмкости (`ErrNodeAtCapacity`).
- `DeleteServer` удаляет контейнер.
- `ENABLE_RCON=TRUE` (`docker exec mc_s1 env | grep RCON`) — prep для реального TPS (#2).

## Метрики (реальный TPS через RCON, подпроект #2)

```bash
# сервер должен быть RUNNING (после :start)
curl -s -H 'x-api-key: dev-key' http://127.0.0.1:8080/v1/servers/s1/metrics
# ожидаем {"tps":~20,"mspt":~,"players":0,"live":true,"series":[...]}

# RCON опубликован на деривированном порту (game+offset):
docker inspect mc_s1 --format '{{json .HostConfig.PortBindings}}'   # 25575/tcp -> 127.0.0.1:26600
docker exec mc_s1 env | grep RCON                                  # ENABLE_RCON=TRUE

# после :stop (hibernate) — метрики НЕ live (честность, без устаревших чисел):
curl -s -X POST -H 'x-api-key: dev-key' -d '{}' http://127.0.0.1:8080/v1/servers/s1:stop
sleep 16   # > staleness (3 тика)
curl -s -H 'x-api-key: dev-key' http://127.0.0.1:8080/v1/servers/s1/metrics   # "live":false
```
Панель (detail-страница) показывает живой TPS/MSPT/игроков для активного сервера и честный-пустой для спящего.

Очистка: `docker rm -f mc_s1 2>/dev/null; rm config.yaml`.
