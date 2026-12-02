# ADR-0041: Fleet autoscaling — авто-провижининг burst-нод

> Номер сменён 0034→0041 при мерже 2026-07: 0034 в main занят CLI-онбордингом (резервация 2026-07-06).

- **Статус:** Accepted
- **Дата:** 2026-06-30

## Контекст

[ADR-0027](ADR-0027-multi-region-control-agent-split.md) дал control/agent split: control оркеструет, agent-ноды держат data-plane. Но добавление ноды — **полностью ручной operator-флоу** (`eu-box-setup-guide`: заказ бокса, генерация сертов CLI, правка конфига, **рестарт control**, SQL-INSERT в `nodes`, DNS). Ёмкость статична: под пик надо держать месячные боксы, которые простаивают.

Ниша проекта — **ивенты/временные серверы** (предсказуемые спайки) — требует эластичной ёмкости. Cloud-провайдеры с **почасовым billing** дают её, но наивный автоскейл (AWS-style) ломается о наш инвариант честности: shared/burstable vCPU оверселлены провайдером → саботируют гарантию TPS. Нужен авто-скейл **только на dedicated-CPU**, плюс решение проблемы stateful-данных (миры прибиты к диску бокса — [ADR-0013](ADR-0013-persistent-data-volumes.md)).

## Решение

**Строим Fleet Manager (`internal/fleet`): control-plane сам провиженит/гасит burst-ноды у облачных провайдеров.** Реактивно (provision по capacity-pressure), guardrails (budget cap, max-nodes/регион, dedup). Дизайн целиком: [spec 2026-06-30](../superpowers/specs/2026-06-30-fleet-autoscaling-design.md).

Ключевые решения:
- **Провайдеры:** оба — DO CPU-Optimized (быстрый VM, казуал) + Vultr bare-metal (высокий single-core, modded). **Только dedicated-CPU** (allowlist типов) — инвариант честности кодом.
- **Адресация:** per-region **фронт-прокси** (расширяем существующий `edge`-режим); DNS указывает на прокси, боксы за ним эфемерны, адрес игрока не меняется при переезде.
- **Bootstrap:** новая нода генерит keypair локально → CSR + single-use join-token (из cloud-init) → `BootstrapService` подписывает **online intermediate-CA** → **hot-registration без рестарта control**.
- **Drain:** stop → бэкап мира в R2 → reassign `node_id` на другую ноду **в том же регионе** → rehydrate-on-wake из R2 → destroy. Baseline-ноды авто-destroy никогда.
- **Rollout:** `fleet.enabled=false` по умолчанию (dormant, как `cluster`-блок до EU) → фазы мержатся в прод без риска.

## Альтернативы

- **Гиперскейлеры (AWS/GCP/Azure) + autoscaling.** Отвергнуто: лучшая автоматизация, но dedicated-CPU = премиум + **egress $0.05–0.09/ГБ** (убийца для game-трафика) + vCPU=hyperthread (ниже single-core). Экономика в 5–10× хуже budget-провайдеров.
- **Shared/burstable дешёвые VPS.** Отвергнуто: провайдер сам оверселлит ядра → нарушает инвариант честности (наш единственный ров).
- **DNS-per-box с авто-обновлением** (вместо фронт-прокси). Отвергнуто: адрес сервера меняется при переезде + лаг DNS-пропагации.
- **Только месячные dedicated, ручное масштабирование.** Отвергнуто: over-provisioning под пик = простой ёмкости; не закрывает ивент-нишу эластично.
- **Network-storage (Ceph/NFS) чтобы миры не были box-pinned.** Отвергнуто: сетевой I/O бьёт в MSPT → риск инварианта честности; R2-rehydrate проще и переиспользует backup.

## Последствия

**Плюсы:**
- Эластичная ёмкость pay-per-hour: платим за burst только под спрос (ивент-спайк ~$66 vs over-provision $308/мес).
- Прямое подкрепление позиционирования: «honest burst capacity для ивентов» — хуже всего закрыто конкурентами.
- Hot-registration убирает рестарт control при добавлении ноды (улучшает и ручной флоу сегодня).
- Per-world R2 offsite (побочно закрывает best-effort-бэкап миров на агентах).
- Закрывает M-11 (cert rotation) через online intermediate + ротацию.

**Минусы / риски:**
- **Online intermediate-CA** на control — смена security-постуры (митигация: root offline, scoped intermediate, short-TTL, ротация).
- **Edge-proxy = per-region data-path SPOF** (митигация: multi-edge RR позже) + прокси→бокс хоп (~5–20мс intra-region; честно документируем).
- Новый слой: provider-адаптеры, FSM, drain, reconcile-reap — реальная работа (раскладывается на фазы F1–F7).
- Control остаётся SPOF (как в ADR-0027; HA — вне скоупа).

**Затрагивает / amends:** [ADR-0027](ADR-0027-multi-region-control-agent-split.md) (статичный флот → динамический), [ADR-0013](ADR-0013-persistent-data-volumes.md) (box-pinned миры → R2-rehydrate при переезде), [ADR-0020](ADR-0020-economic-resource-gate.md) (анти-абуз: budget-cap как guardrail). Связано с [ADR-0011](ADR-0011-data-plane-direct-docker.md), [ADR-0022](ADR-0022-right-sized-cpu-per-ram-tier.md).
