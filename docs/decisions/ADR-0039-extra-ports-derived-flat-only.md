# ADR-0039: Доп-порты на сервер — производная схема, flat-only, pre-open ufw

- **Статус:** Accepted (раздел 6 изменён — см. ниже)
- **Дата:** 2026-06-21
- **Изменён:** [ADR-0055](ADR-0055-extra-ports-on-metered.md) (2026-07-28) — flat-only снят для обычных доп-портов; Bedrock crossplay и external backend port остаются flat-only

## Контекст

Партнёр (StaryLiqht / ELM SMP, 2026-06-21) прямо спросил «how do i add a new port» — хочет
поднять **Geyser** (Bedrock-кроссплей, UDP 19132). Это самый частый запрос, закрытый нулём
конкурентов в «честном» сегменте. Аналогичный спрос есть на **simple-voice-chat** (UDP 24454)
и **BlueMap/dynmap** (веб-карта, TCP). Беклог-идея: [extra-ports-idea](../../product/extra-ports-idea.md).

Контейнер сейчас получает **один игровой порт + RCON**, больше никаких bindings. Для доп-портов
нужно решить: аллокацию host-портов, хранение, Docker-bindings (включая UDP), firewall,
применение изменений (drift), ограничения на flat/metered и мульти-регион.

Ключевые системные ограничения, действовавшие при проектировании:

- **RCON-порт** уже производится без аллокатора: `gamePort + rconPortOffset`. Паттерн
  проверен и не требует round-trip через БД на агенте.
- **EU-агент** — DB-less, аллоцировать порты и возвращать результат в control он не может без
  изменения протокола `cluster.proto`.
- **Wake/idle** — только TCP+MC; UDP/web-map трафик сервер не будит и idle-монитором не
  замечается. На scale-to-zero UDP-порт спящего сервера молча мёртв.
- **Firewall** — ручной ufw; автоматизации нет; открывать портам нужно заранее полосой.

Дизайн целиком: [docs/superpowers/specs/2026-06-21-extra-ports-design.md](../superpowers/specs/2026-06-21-extra-ports-design.md).

## Решение

**Производные host-порты + таблица намерений + pre-open ufw bands + flat-only + NA-only (v1).**

### 1. Производный host-порт (без аллокатора)

Host-порт доп-порта в слоте `i` вычисляется детерминированно — ровно как RCON:

```
hostPort(slot i) = gameHostPort + extraPortBaseOffset + i × extraPortStride
```

Конфиг (новые поля `dataPlane`):
- `extraPortBaseOffset` (деф. **2000**) — смещение band слота 0.
- `extraPortStride` (деф. **500**) — шаг между band-ами слотов.
- `maxExtraPortsPerServer` (деф. **10**) — лимит доп-портов на сервер.

При game-диапазоне 25600–25699 и дефолтных оффсетах (band слота i = gamePort+2000+i*500):
- slot 0 → band **27600–27699**
- slot 9 → band **32100–32199**
- общий открываемый диапазон ufw: **27600–32199** (верх < 32768 ephemeral ✓)

Хелпер: `provision.ExtraHostPort(gamePort, slot, baseOffset, stride int) int`. Host-порт
вычисляется одинаково на control, agent и в панели — через уже-известный game-порт из `addr`.

### 2. Хранение — таблица `server_ports`

```sql
CREATE TABLE server_ports (
  server_id      TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  slot           INT  NOT NULL,
  proto          TEXT NOT NULL,  -- 'tcp' | 'udp'
  container_port INT  NOT NULL,  -- порт внутри контейнера (напр. 19132 для Geyser)
  label          TEXT NOT NULL,  -- заметка юзера ("Geyser", "voice")
  PRIMARY KEY (server_id, slot)
);
```

**Host-порт не хранится** — только намерение юзера. `slot` определяет производный host-порт.
`ON DELETE CASCADE` снимает порты при удалении сервера. Миграция goose `0025_server_ports.sql`.

### 3. Data-plane: 0.0.0.0 bindings + UDP

`provision.Spec` заполняет `ContainerSpec.ExtraPorts` (`[]lifecycle.PortMapping`):
- `HostIP = "0.0.0.0"` — игроки коннектятся напрямую к боксу (не через wake-прокси).
- `HostPort` = производный.
- `Proto`/`ContainerPort` из БД.

`dockerEngine.Create` строит `ExposedPorts + PortBindings` по каждому `ExtraPort`,
формат `nat.Port(fmt.Sprintf("%d/%s", containerPort, proto))` — **UDP корректно поддержан**.

### 4. Применение изменений через sentinel-env и EnsureCurrent

`provision.Spec` также эмитит managed sentinel-env `MCHOST_EXTRA_PORTS` (канонная строка набора
портов, сорт. по slot) в `BuildEnv` + `managedEnvKeys`. Существующий `envDrift` детектирует
add/remove/change портов; `EnsureCurrent` на локальной PreStart пересоздаёт контейнер с новыми
bindings. **Применение без рестарта не делаем** — Docker не добавляет port-binding в живой
контейнер. Для flat 24/7 панель показывает подсказку «restart to apply».

### 5. Firewall: pre-open ufw bands

Bands открываются **заранее** на NA-боксе (см. `docs/ops/deploy.md` §3):

```bash
ufw allow 27600:32199/tcp
ufw allow 27600:32199/udp
```

Контейнер биндит `0.0.0.0:<hostPort>` — трафик идёт **напрямую к боксу**, минуя DDoS-edge.
Bands открываются глобально (не ограничиваются CIDR DDoS-провайдера), т.к. это по природе
прямой доступ, а не backend-трафик через edge.

### 6. Flat-only + NA-only (v1)

- **Flat-only (изменено [ADR-0055](ADR-0055-extra-ports-on-metered.md), 2026-07-28):** в v1 API
  блокировал `AddServerPort` для metered-серверов (`FailedPrecondition` «extra ports require a flat
  plan»). Обоснование — metered сервер спит, UDP-порт спящего контейнера молча мёртв, а Bedrock-игрок
  получил бы сломанный опыт без видимой причины ([ADR-0001](ADR-0001-positioning-honest-host.md)).
  ADR-0055 сохранил это рассуждение для **wake-зависимых** путей (Bedrock crossplay, external backend
  port — оба остаются flat-only) и снял запрет для обычных доп-портов: они спутники игровой сессии,
  сервер будит обычный Java-джоин, а UI показывает состояние порта (`open` / `closed · server asleep`)
  вместо обещания доступности.
- **NA-only (v1, снято):** В v1 API блокировал `AddServerPort` для remote-нод. EU follow-up выполнен
  (см. ниже, раздел 7).
- **Guard на смену плана:** `SetServerPlan` flat→metered отклоняется, если у сервера есть
  доп-порты («remove extra ports first»).

### 7. Деferred: web-map через Caddy, EU/multi-region

- **Web-map (BlueMap/dynmap):** сырой TCP-порт работает, но правильнее — сабдомен через Caddy
  reverse-proxy (`map.<srv>.truetick.gg`). Это убирает firewall-дыру и даёт TLS. Отложено — нет
  спроса на данный момент.
- **EU/multi-region доп-порты: ✅ RESOLVED** (ветка `feat/eu-extra-ports`, 2026-06-21).
  Полный drift-fix реализован в `docs/superpowers/specs/2026-06-21-eu-extra-ports-design.md`:
  порты и моды перенесены в `ServerSpec` (`PortSpec`/`ModSpec`), `EnsureCurrent` подключён в
  EU-агентский PreStart (compose с `authorizeWakeGate`, fail-closed), гейт `nodeIsLocal` в
  `AddServerPort` снят, EU ufw открыт (27600–32199 tcp+udp). Доп-порты работают на EU наравне
  с NA; как следствие — drift version/MOTD/managed-mods на EU тоже применяется.
- **Shared Bedrock-порт 19132** (один IP, несколько серверов) — через SRV/Cloudflare Spectrum
  UDP, enterprise-tier. Пока: каждый сервер получает свой host-порт в band, игроки вводят порт
  явно; Geyser `broadcast-port` = назначенный host-порт (панель показывает подсказку).

## Альтернативы

- **Расширить PortAllocator.** Аллокатор выдаёт N доп-портов за вызов, хранит mapping в БД.
  Отвергнуто: EU-агент DB-less — аллоцированный порт надо вернуть в control (round-trip, добавляет
  состояние в `ServerSpec`). Производный паттерн (как RCON) обходит проблему полностью.
- **Один per-server диапазон вместо fixed-bands.** Каждый сервер имеет свой мини-диапазон.
  Отвергнуто: неудобно для ufw (диапазоны динамические); fixed-bands легко документируются и
  открываются один раз.
- **Автоматизировать ufw через API.** При добавлении порта — вызывать `ufw allow`.
  Отвергнуто: требует `sudo`-доступа из контейнера (security-sensitive); pre-open bands проще
  и безопаснее.
- **Только TCP.** Отвергнуто: Geyser — UDP 19132, voice-chat — UDP 24454. TCP-only закрывает
  половину use-case.

## Последствия

**Плюсы:**
- Схема симметрична RCON — host-порт производный, не требует хранения и round-trip на агенте.
- UDP поддержан из коробки (Docker `nat.Port` + `proto` поле).
- Drift-механизм переиспользуется без изменения интерфейса `Engine`.
- Honest-инвариант сохранён: metered-серверы не получают порты, которые молчали бы на sleep.

**Минусы / риски:**
- **Прямая UDP-экспозиция.** Bands 27600–32199 открыты к боксу напрямую, минуя DDoS-edge.
  Geyser-UDP атаку (amplification / flood) ничем не фильтруем. Принято: Spectrum UDP без
  enterprise-плана нет; риск ограничен flat-серверами (малый объём в v1).
- **Restart-to-apply.** Добавление/удаление порта применяется на следующем start/restart —
  не мгновенно. Для flat 24/7 это означает явный restart; панель об этом предупреждает.
- **Shared Geyser-порт 19132.** Стандартный Bedrock-порт 19132 могут занять только один сервер
  на IP (slot 0 каждого сервера получает разный host-порт в band 27600–27699); остальным нужно
  явно ввести порт. Подсказка про `broadcast-port` в панели снижает трение.
- **NA-only в v1 (снято).** EU follow-up выполнен (см. раздел 7 выше) — EU-пользователи могут добавлять доп-порты (Geyser и др.) наравне с NA.

**Затрагивает:** [ADR-0011](ADR-0011-data-plane-direct-docker.md) (расширяет PortBindings),
[ADR-0027](ADR-0027-multi-region-control-agent-split.md) (EU-ограничение),
[ADR-0002](ADR-0002-c-core-metered-from-day-1.md) (flat-only gating),
[ADR-0001](ADR-0001-positioning-honest-host.md) (honest-инвариант).
