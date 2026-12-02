# ADR-0027: Мульти-регион через control/agent split (EU-нода, единая БД)

- **Статус:** Accepted
- **Дата:** 2026-06-18

## Контекст

Единственный прод-бокс — в **Canada / OVH BHS (NA)** ([ADR-0014](ADR-0014-infra-rise-s-start.md)),
а целевой рынок — **global/EN** ([ADR-0010](ADR-0010-gtm-global-mor-payments.md)), где большая
доля казуальных EN-комьюнити в EU/UK. Первый creator-seeding-лид (EU) сорвался из-за ~90-100мс
NA↔EU: сетевой пинг саботировал бы саму демонстрацию «не лагает».

Ключевое: пинг (сетевой RTT) ≠ TPS/MSPT (здоровье тика). Игрок за 100мс чувствует лаг даже при
20 TPS. Наш ров — инвариант честности «активному серверу гарантирован ресурс, метрики видны» —
для EU-аудитории **подрывается удалённостью ноды**. Один бокс физически не закрывает NA и EU
с низким пингом. Значит региональное присутствие — не рост, а **условие выполнения обещания**.

Текущая архитектура — single-node: один Go-процесс совмещает control plane и data plane одной
локальной ноды (direct Docker [ADR-0011](ADR-0011-data-plane-direct-docker.md), per-server
bind-mount [ADR-0013](ADR-0013-persistent-data-volumes.md)). [ADR-0026](ADR-0026-single-box-now-ha-standby-later.md)
уже выделил «multi-node data-plane (размазать серверы по нодам, admission по нодам)» как
**отдельный ADR** — это он.

## Решение

**Расширяемся на EU через control/agent split при единой центральной БД.** Один бинарь, два
режима: **control** (БД, биллинг, auth, admission, money/email/quota-гейты, реестр нод,
оркестрация, API) и **agent** (Docker, proxy, порты, диск/квота, файлы, RCON, backups, stats —
на своей ноде). NA-бокс = control+agent co-located; EU-бокс = agent-only. Control роутит нодовые
операции по `servers.node_id` через интерфейс `NodeClient` (`localNode` in-process / `grpcNode`
по mTLS). Деньги/допуск/state — централизованы; регион — per-server выбор при создании,
неизменен. EU-нода = второй OVH RISE-S (Gravelines). Цены region-flat на старте.

Дизайн целиком: [docs/superpowers/specs/2026-06-17-multi-region-eu-design.md](../superpowers/specs/2026-06-17-multi-region-eu-design.md).

## Альтернативы

- **Remote Docker only** (один процесс, N демонов по `DOCKER_HOST`/TLS). Отвергнуто: proxy
  обязан быть локальным (public IP региона), а file-API/диск/квота/бэкапы/RCON — на локальном FS.
  Всё равно нужен компонент на ноде + FS-операции по сети. Неполно.
- **Независимые полные стеки на регион + синк.** Отвергнуто: отдельные БД фрагментируют
  кошелёк/identity → reconciliation-ад, бьёт в инвариант «единый источник истины по деньгам».
- **Релокация единственного бокса в EU.** Отвергнуто: переносит проблему на NA-аудиторию,
  не решает global/EN. Нужны оба региона.
- **Отпустить EU-аудиторию (остаться NA-only).** Отвергнуто: режет половину целевого рынка
  и противоречит ADR-0010 (global/EN).

## Последствия

**Плюсы:**
- Честное обещание «не лагает» выполнимо для EU/UK (низкий пинг с EU-ноды).
- Максимум переиспользования: нодовый код переезжает «как есть» под `localNode`.
- Деньги/identity 100% централизованы (единый кошелёк через регионы).
- Побочно ослабляет SPOF: падение одной ноды ≠ тотальный даун серверов других нод
  (частичное (б) из [ADR-0026](ADR-0026-single-box-now-ha-standby-later.md); control остаётся SPOF).
- Модель масштабируется на >2 региона без смены архитектуры.

**Минусы / риски:**
- Новый слой: `NodeService`/`ControlService` gRPC, mTLS, реестр нод, per-node admission,
  per-node reconcile — реальная, но ограниченная работа (раскладывается на фазы A→D).
- Control — по-прежнему SPOF (вся БД/панель/auth там); HA control — вне скоупа.
- Cross-region латентность на cold-start authorize (~90мс) — приемлемо поверх ~12с старта.
- Операционно: +1 бокс ($77/мес), mTLS-серты + ротация, ufw-allowlist, DNS per-region wildcard.

**Затрагивает / amends:** [ADR-0011](ADR-0011-data-plane-direct-docker.md) (single-node
data-plane → multi-node), [ADR-0026](ADR-0026-single-box-now-ha-standby-later.md) (реализует
отложенный «multi-node data-plane»), [ADR-0014](ADR-0014-infra-rise-s-start.md) (апгрейд инфры
под спрос), [ADR-0010](ADR-0010-gtm-global-mor-payments.md) (global/EN). Связано с
[ADR-0013](ADR-0013-persistent-data-volumes.md).
