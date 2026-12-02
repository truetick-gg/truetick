# ADR-0012: Тарифы USD — premium-honest (metered $0.012/ГБ-час, flat $3/ГБ/мес)

- **Статус:** Accepted
- **Дата:** 2026-06-06
- **Уточнён:** [ADR-0088](ADR-0088-flat-day-unit-zero-balance-autopay.md) (2026-09-23) — ставка Flat прежняя, единица списания — сутки работы

## Контекст

Цены были модельными в ₽ ([unit-economics.md](../research/unit-economics.md)) и помечены «provisional» после pivot на USD/global ([ADR-0010](ADR-0010-gtm-global-mor-payments.md)). MVP 1 ([mvp1-scope.md](../product/mvp1-scope.md)) требует реальных тарифов (первый подпроект M1). Стратегия — **premium-honest** на **dedicated** инфре. Research 2026 — [pricing-usd-economics design](../superpowers/specs/2026-06-06-pricing-usd-economics-design.md).

## Решение

Зафиксированы тарифы (USD, base-валюта µ$ из [ADR-0009](ADR-0009-base-currency-usd.md)):

1. **Metered — $0.012 / ГБ-час** (активного). ≈ паритет с Exaroton ($0.0116, единственный metered-конкурент) + наш edge: USD, без лимита 10 ГБ RAM/хранилища, **живой TPS**, **гарантия ядра**. Это **rate** биллинг-метра (`ratePerGbHourUsd`).
2. **Flat (always-on) — $3 / ГБ / мес** (2/4/8 ГБ = $6/$12/$24). ≈ уровень no-oversell premium (Bloom ~$2.25/ГБ) и дорогих (Apex/Shockbyte $3.5–4). Тонкая маржа на честном гарантированном ядре → **trust/онбординг-тариф**; прибыль/ров — в metered.
3. **Crossover ≈ 8 ч/день** (4 ГБ flat $12 = metered при 250 ч/мес). Меньше — metered дешевле, всегда-он — flat.
4. **Мин. пополнение — $5**; пакеты **$5/$10/$20** (амортизируют Paddle $0.50).
5. **Event** — «On request».

Инфра-базис: **OVH Rise-L** (Ryzen 9 9950X, 16c/128GB) ≈ $157/мес или **Hetzner AX102** ≈ $160; сырая себестоимость ≈ **$0.002/ГБ-час**, загруженная ≈ $0.0035. Маржа metered ~70% на ставке, нелинейный рост с утилизацией, **breakeven ~11% утилизации** (устойчиво; flat-маржа тонкая, breakeven ~75% заполнения).

## Альтернативы

- **Чуть ниже Exaroton ($0.011) / value ($2/ГБ flat).** Отвергнуто: premium-honest не демпингует; metered уже делает лёгких пользователей дешёвыми, ров — честность, не цена.
- **Aggressive-undercut.** Отвергнуто: подрывает честную маржу на гарантированных ядрах.
- **Cloud-инфра.** Отвергнуто: хуже $/ядро, ест маржу (ADR-выбор — dedicated).

## Последствия

- **+** Связная модель; metered конкурентен с Exaroton + дифференцирован; flat — доверие.
- **−** Flat — **core-bound** (1 ядро/сервер): мелкий flat (2–4 ГБ) тонок/убыточен (2 ГБ @ $6 = −90% маржа), здоров от 8 ГБ. Metered-breakeven 16–33% утилизации (зависит от средней RAM). См. [unit-economics.md](../research/unit-economics.md).
- **Инсайт/fast-follow:** `cpusPerServer=1.0` дорог для мелких серверов → **пересмотреть ([ADR-0011](ADR-0011-data-plane-direct-docker.md)) масштабирование гарантии по RAM-тиру** (`cpus=ramGB/4`: 2 ГБ→0.5 ядра) — всё ещё честно, но мелкие тарифы экономичны. Либо мин. размер сервера. Текущие тарифы здоровы для 4 ГБ+ metered / 8 ГБ flat.
- **Чинит баг:** `config.example.yaml` `ratePerGbHourUsd: 1.20` (старое ₽, 100× завышение) → **0.012**.
- **Затрагивает:** конфиг, [unit-economics.md](../research/unit-economics.md) (+model.js, USD), лендинг (снять «provisional»), [gtm-economics.md](../research/gtm-economics.md).
- **Модельность:** ставка — оценка до живых счетов; калибровка после первых реальных клиентов (M4/прод). Динамическое/региональное ценообразование, промо, годовые скидки — позже.
