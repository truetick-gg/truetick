# ADR-0052: External backend — детерминированный публичный порт вместо hostname-алиаса

- **Статус:** Accepted
- **Дата:** 2026-07-21
- **Уточняет:** [ADR-0050](ADR-0050-server-networks-velocity-private-backends.md) (порт-роутинг backend'ов, `RunNetworkPorts`/`HandleFixed`), [ADR-0039](ADR-0039-extra-ports-derived-flat-only.md) (доп-порты, flat-only, pre-open ufw)

## Контекст

Платящий клиент (EU, flat) хочет быть backend'ом в сети, где Velocity-прокси крутится
**на чужом хосте** (`alyrixcloud`, друг клиента) — не на truetick. Наш edge на публичном `:25565`
маршрутизирует по **hostname из handshake**. Живой замер 2026-07-21 подтвердил: Velocity
форвардит backend'у **virtual host игрока** (адрес, которым игрок зашёл на прокси, например
`pl1.alyrixcloud.org`), а не адрес из своего `[servers] main`. Edge не знает такого имени и рвёт
соединение (`proxy.go:246`, лог `proxy: no server for hostname "pl1.alyrixcloud.org"`).

Это не косметика — это ломает контроль оператора внешнего прокси: правка `main`/`try` в его
`velocity.toml` ничего не меняет, потому что destination выбирает **наш** edge из vhost, а не его
конфиг. Живой симптом друга: «changed the ip/port and try, kept sending to the same place».

Временный обход — хардкод-алиас `pl1.alyrixcloud.org → play` в `hostname_aliases` + рестарт
control-plane — снял симптом точечно, но не масштабируется: привязан к одному vhost, ломается при
смене адреса прокси другом, и допускает коллизию между клиентами (два клиента заявляют один
external hostname → неоднозначный роутинг + приватностная дыра).

## Решение

Дать серверу **детерминированный публичный TCP-порт** (`servers.external_backend_port`,
миграция 0056), который edge пайпит прямо в контейнер backend'а — минуя hostname-роутинг. Внешний
прокси прописывает `main = "<box-ip>:<port>"`; порт однозначно задаёт destination, handshake-hostname
игнорируется полностью.

Механизм — переиспользование уже отгруженного порт-роутинг пути ADR-0050 phase 1b
(`internal/proxy`: `RunNetworkPorts` + `HandleFixed → serve()`, raw-pipe up-path), а не новый
форвардинг-код: `PortBinding` получил поле `Public bool` — при `true` `openPort` биндит на
`0.0.0.0` вместо `127.0.0.1`+`docker0`. Все существующие защиты edge (PROXY-proto, slowloris-timeout,
cold-wake throttle, connection tracking) остаются в силе без изменений, потому что путь ниже
биндинга не менялся ни строкой.

Диапазон — отдельный от network-port: `dataPlane.externalPortRange`, дефолт `33000–33511` (512
портов), не пересекается с game-range, rcon-range, extra-ports envelope и `networkPortRange`
(`32300–32767`) — валидируется на старте (`validateExternalPortRange`). Гейт функциональности:
**только flat-план + Paper/Purpur** (`SetExternalBackend` RPC проверяет оба на сервере;
`provision.PaperFamilyPlain` — та же проверка, что и non-modpack-исключение). Секрет форвардинга —
это `forwarding.secret` **внешнего** прокси, который клиент сам копирует в
`config/paper-global.yml` backend'а через **Files** (авто-сидинг конфига backend'а — фаза 2,
ниже).

## Альтернативы

- **A. Сырой `docker -p` publish контейнера.** Публикует `25565` контейнера напрямую в обход
  edge. Проще всего по форвардингу (Velocity → Paper напрямую, никакого port-pipe), но выбрасывает
  весь value-add edge: нет DDoS-фронта, нет wake-on-join, нет connection-tracking, требует
  recreate контейнера ради статического порта, работает только flat. **Отвергнуто** — теряем ров
  (честная защита + метрики), не только удобство.
- **B. Продуктизировать hostname-алиас** (панель-поле «external hostnames», честный cache-through
  RPC без рестарта control-plane). Минимум нового кода — но **сохраняет сломанную vhost-модель**:
  живой спайк 2026-07-21 подтвердил, что внешний Velocity форвардит vhost **игрока**, не адрес из
  своего `[servers]`, так что у оператора внешнего прокси остаётся **ноль контроля** над
  маршрутизацией — тот самый провал друга («changed main, still wrong server»). Плюс риск
  коллизии hostname между разными клиентами (два клиента заявляют одно external-имя →
  неоднозначный роутинг и приватностная дыра). **Отвергнуто.**
- **Выбран A из дизайн-доки** (публичный forward-порт через edge) — единственный вариант, где
  оператор внешнего прокси управляет маршрутизацией через свой же конфиг (`[servers]`/`try`), а
  не через угадывание нашего резолва.

## Последствия

- **Публичная экспозиция backend'а гейтится ТОЛЬКО forwarding-секретом.** Порт открыт всему
  интернету (`ufw allow 33000:33511/tcp`, без source-restriction — динамический IP внешних
  прокси делает pin по IP нецелесообразным на MVP, задача в backlog). Сканер без секрета получает
  честный Paper-отказ «This server requires you to connect with Velocity» — та же экспозиция, что
  у любого backend'а за Velocity; секрет — единственная дверь, панель и гайд говорят это прямо
  (rule #5, без выдуманных гарантий приватности сверх секрета).
- **Диапазон `33000–33511` лежит ВЫШЕ дефолтного Linux ephemeral floor (32768)** — в отличие от
  `networkPortRange` (`32300–32767`, ниже floor'а намеренно). Свободного диапазона ниже 32768
  под фиксированные листенеры уже не осталось (extra-ports + network-range его исчерпали), поэтому
  риск коллизии с исходящими эфемерными сокетами снимается **операционно**: каждый бокс, хостящий
  external-backend серверы, поднимает свой ephemeral floor до `33512`
  (`net.ipv4.ip_local_port_range = 33512 60999`). Без этого шага бокс рискует перемежающимися
  bind-failure на `33000–33511`, когда исходящее соединение транзитно займёт нужный порт — фикс
  задокументирован как обязательный шаг runbook'а ([docs/ops/deploy.md](../ops/deploy.md)), не
  опция.
- **Flat-only на MVP.** Wake-on-join сквозь внешний прокси, которым мы не управляем, отложен —
  технически возможно (наш limbo уже умеет modern forwarding с тем же секретом), но вкладывает два
  прокси друг в друга; отдельный follow-up при спросе на metered external-backend.
- **Авто-конфиг backend'а (server.properties + paper-global.yml без ручной правки клиентом) —
  фаза 2, отложена.** Фаза 1 (этот ADR) даёт только детерминированный порт; клиент донастраивает
  backend сам через Files по [гайду](../../web/content/guides/external-velocity-proxy.md). Это
  убирает главный риск фазы 1 (сломанная маршрутизация) ценой одного шага ручной настройки,
  который фаза 2 позже уберёт.
- **Хардкод-алиас `pl1.alyrixcloud.org` на `play` — снять при промоуте**, как только друг
  переключит свой `velocity.toml` на `<box-ip>:<port>`. Не входит в эту задачу (см. чеклист
  `landing-a-change`); проверка состояния алиаса — read-only SQL, без мутации на проде.
