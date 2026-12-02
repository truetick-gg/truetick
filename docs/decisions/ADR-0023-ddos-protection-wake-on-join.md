# ADR-0023: DDoS-защита под wake-on-join (MC-aware proxy + PROXY protocol v2)

- **Статус:** Proposed
- **Дата:** 2026-06-15

## Контекст

Один прод-бокс ([ADR-0011](ADR-0011-data-plane-direct-docker.md), [ADR-0014](ADR-0014-infra-rise-s-start.md)),
`network_mode: host`, **нулевая L3/L4-защита**. В Minecraft-нише DDoS — культурная норма
(booter'ы дёшевы и распространены среди игроков). Один объёмный или MC-специфичный флуд
кладёт **весь флот** разом и публично хоронит позиционирование «честный/надёжный»
([ADR-0001](ADR-0001-positioning-honest-host.md)) в первую же неделю. Этот гэп помечен
**T0-блокером промо** в [спеке гэп-закрытия](../superpowers/specs/2026-06-15-competitive-gap-closure.md)
(развилка D1) — самый страшный из всех конкурентных, потому что ров «прозрачный TPS» не
стоит ничего, если сервер недоступен.

Особенность нашей архитектуры усложняет выбор: **scale-to-zero + wake-on-join**. `internal/proxy`
всегда слушает MC-порт, держит TCP игрока пока контейнер грузится (~12с Paper, до 10м modded),
читает hostname из MC-handshake → роутит в нужный контейнер. Любая DDoS-защита должна это
переживать и не ломать ни hold, ни hostname-routing, ни учёт ёмкости.

Требования к решению: **(1)** фильтровать **MC-специфичные** атаки (handshake/login/bot-join
floods), не только объёмные L3/L4; **(2)** сохранять **real player IP** (баны, geoIP, наш
анти-абуз [ADR-0020](ADR-0020-economic-resource-gate.md)); **(3)** дёшево/free на pre-revenue
go-live; **(4)** совместимость с wake-on-join hold и per-server hostnames ([ADR-0019](ADR-0019-apex-domain-layout.md)).

## Решение

Поставить перед нашим wake-proxy **MC-protocol-aware reverse-proxy DDoS-сервис** (класс
**TCPShield / NeoProtect**), а не generic-L4. Real-IP — через **PROXY protocol v2**.
Backend-firewall — **allowlist только на IP-диапазоны провайдера**. Generic-L4 (Cloudflare
Spectrum) как основной отвергнут (см. альтернативы). Конкретный вендор/тариф — **founder-gated**
(рекомендация: стартовать на **free-tier** TCPShield или NeoProtect, апгрейд по факту трафика).

Что это влечёт (импликации в коде и инфре — не «просто DNS»):

1. **`internal/proxy` должен говорить PROXY protocol v2 в обе стороны:** (a) парсить входящий
   PROXY-header от DDoS-edge → восстановить настоящий client IP **перед** чтением MC-handshake;
   (b) при дайле в itzg-контейнер — префиксить свой PROXY v2 header, чтобы Paper
   (`proxy_protocol: true` в `paper-global.yml`, проставляется itzg-env) видел настоящий IP
   для банов/geoIP. Затрагивает `internal/proxy` + `internal/protocol` (handshake-парсер
   теперь идёт после PROXY-header).
2. **Firewall обязателен:** на одном боксе (`network_mode: host`) публичный MC-портовый
   диапазон принимает соединения **только** с IP-диапазонов провайдера. PROXY v2 не имеет
   подписи (в отличие от старого TCPShield-плагина) → без allowlist source-IP спуфается и
   защита обходится. iptables/ufw — в deploy-runbook ([docs/ops/deploy.md](../ops/deploy.md)).
3. **Hostname-routing:** наш proxy уже роутит по handshake server-address, поэтому провайдеру
   нужен **один backend** (наш wake-proxy:port), а не per-server backend set. Вэнити-сабдомены
   (`*.truetick.gg`, [ADR-0019](ADR-0019-apex-domain-layout.md)) → либо wildcard-hostname у
   провайдера (часто платная фича), либо единый shared connect-host + наш proxy роутит по
   handshake. Развилка — open question.
4. **Scale-to-zero совместим:** наш proxy всегда up → health-check провайдера всегда зелёный;
   cold-start hold живёт между proxy и игроком, DDoS-edge просто пайпит байты. Binding-таймауты
   — **не** edge, а (a) MC-client login timeout (~30с ваниль) и (b) modded boot ~10м; оба —
   уже известный wake-узел (`startTimeout`), не новый риск от DDoS. Idle-таймаут выбранного
   edge всё равно **замерить эмпирически** против нашего cold-start до промо (остаток D1).

## Статус реализации

Прокси-сторона PROXY v2 **реализована и config-gated** (branch `feat/proxy-protocol-ddos`):
- `internal/proxyproto` — парсер/эмиттер PROXY v2 заголовка (ReadHeader / WriteHeader).
- `internal/proxy` — strip входящего PROXY-заголовка от edge (восстановление real IP), emit исходящего PROXY-заголовка в itzg-контейнер; CIDR-гейт на доверие источнику.
- `internal/provision` — `PATCH_DEFINITIONS` в itzg-env включает `proxies.proxy-protocol: true` в `paper-global.yml` при `toBackend: true`.
- Конфиг: `dataPlane.proxyProtocol.{fromEdge,toBackend,trustedEdgeCIDRs}` — по умолчанию всё `false`/`[]`, флипается без пересборки.

**Статус остаётся Proposed** до: выбора и подключения вендора (TCPShield/NeoProtect), настройки firewall-allowlist, направления DNS на edge и эмпирической проверки cold-start hold.

**Обновление 2026-06-23 (вариант B):** половина `toBackend` (форвард реального client IP на backend через PROXY v2) развязана с DDoS-edge и включается самостоятельно — в нашей топологии edge-прокси видит реальный IP напрямую. Валидация `toBackend requires fromEdge` снята. Readiness-проба теперь префиксит PROXY v2 заголовок для proxy-protocol-серверов (иначе wake уходит в crash-loop — это и держало фичу выключенной). Раскатка — разовый drain работающих Paper-серверов. `fromEdge` остаётся Proposed до выбора вендора. Спека/план: docs/superpowers/{specs,plans}/2026-06-23-proxy-real-ip-forward*.

**Обновление 2026-08-26 (версионный пол 1.19).** `toBackend` теперь гейтится не только
семейством ядра, но и версией: `proxies.proxy-protocol` живёт в `config/paper-global.yml`,
а этого файла **до Paper 1.19 не существует**. На старых сборках itzg на каждом бутe пишет
`/data/config/paper-global.yml is not an existing file`, патч молча не применяется — и
бэкенд PROXY-заголовок не понимает, хотя readiness-проба и edge его шлют. Отказ при этом
**полный, а не деградация**: 1.8.8 отвечает на голый status-ping целиком и рвёт любое
PROXY-префиксованное соединение, поэтому 4-минутный readiness-гейт не проходит никогда.
Поймано на `tealsmp` (PAPER 1.8.8, flat-план, na-3): сервер стартовал за 1.0 с, RCON
поднимался, и контроллер глушил его своим же RCON после каждого гейта — ~3 ч подряд.
Предикат сведён в один экспортированный `provision.ProxyProtoCapable(type, modpack, version)`,
через который ходят обе стороны (запись патча и emit/проба), а версия резолвится одинаково
(`srv.Version`, пустая → `dataPlane.defaultVersion`). На <1.19 бэкенд просто не получает
заголовок: реальный client IP там недоступен в принципе, и это честная цена против
неработающего сервера. Тот же гейт автоматически убирает `use-haproxy-protocol` из сида
Geyser (`geyserSeedContent`) — иначе Bedrock-мост слал бы заголовок в то же глухое ядро.

## Альтернативы

- **Cloudflare Spectrum (generic L4-прокси).** Отвергнут как основной: (1) **не MC-aware** —
  не фильтрует handshake/bot-join floods (главный вектор в нише), только объёмные L3/L4;
  (2) **Java-only**, Bedrock не поддержан — а Bedrock/Geyser наша T2-ставка; (3) **per-GB
  биллинг** после free-cap (Pro 5ГБ / Biz 10ГБ/мес) + нужен платный CF-план → MC-трафик
  рискует выйти дорого; (4) real-IP у Spectrum тоже через PROXY v2 — та же работа в нашем
  proxy, но без выгод MC-awareness. Допустим как L3/L4-подложка в гибриде позже, не первый шаг.
- **Self-hosted scrubbing** (свой фильтр/scrubbing-нода перед боксом). Отвергнут сейчас:
  дорого, нужна вторая нода/аплинк, операционно тяжело для соло pre-revenue. Вернуться при
  переходе на мультиноду (развилка D3 в гэп-спеке).
- **Ничего — положиться на анти-DDoS хостинг-аплинка.** Отвергнут: бюджетные дедики дают в
  лучшем случае объёмную L3/L4-«подушку» без MC-awareness и без сохранения real-IP; T0-блокер
  доверия остаётся открытым.

## Последствия

**Плюсы:**
- Закрывает T0-блокер №1; бренд «надёжный» перестаёт быть голословным (соответствие [ADR-0001](ADR-0001-positioning-honest-host.md)).
- MC-aware фильтр бьёт по реальному вектору (bot/handshake floods), не только по объёму.
- Free-tier → нулевой денежный риск на go-live, платный апгрейд по факту трафика.
- PROXY v2 сохраняет real-IP → анти-абуз ([ADR-0020](ADR-0020-economic-resource-gate.md)),
  баны и geoIP работают честно.
- PROXY protocol — открытый стандарт → смена провайдера дешева (низкий vendor lock-in).

**Минусы / риски:**
- Код-работа в `internal/proxy`/`internal/protocol` (PROXY v2 in/out) + itzg `proxy_protocol`
  + `paper-global.yml` — не конфиг-онли.
- Firewall-allowlist обязателен (иначе PROXY v2 source-spoofing форжит IP и обходит защиту) —
  новый шаг в deploy-runbook + завязка на актуальные IP-диапазоны провайдера.
- Зависимость от стороннего edge (его аптайм, PoP-латентность к боксу, ToS) — single-vendor
  риск; митигируется стандартностью PROXY v2.
- Вэнити-сабдомены × hostname-лимиты провайдера — возможен UX-компромисс (shared connect-host)
  либо платный wildcard.
- Идемпотентный idle-таймаут edge против modded 10м boot — **замерить до промо**; если рвёт —
  keep-alive в proxy или ограничить modded cold-hold.

## Open questions

- **Вендор:** TCPShield vs NeoProtect (оба MC-aware, оба с free-tier) — выбрать по покрытию
  PoP/латентности к нашему боксу и лимитам free-tier.
  **Ресёрч 2026-07-03:** [сравнение вендоров](../research/ddos-edge-vendor-comparison-2026-07.md) —
  free-tier обоих непригоден (у NeoProtect кап 20 игроков, у TCPShield 1 ТБ/3 домена/без API);
  рекомендация — платный пилот NeoProtect (15–30 €/мес), TCPShield Premium как fallback.
- **Per-server hostnames:** wildcard у провайдера (платно?) vs shared connect-host +
  handshake-routing нашим proxy.
- **Эмпирика:** замерить idle-таймаут edge против cold-start (особенно modded ~10м) до промо.
