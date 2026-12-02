# Дизайн-система TrueTick

> Канон визуального языка. Значения токенов живут в `web/app/globals.css` —
> этот док объясняет роли и правила применения. Спека-происхождение:
> [2026-06-12-design-system-icons](../superpowers/specs/2026-06-12-design-system-icons-design.md).

## Характер

**Voxel dark-green.** Пиксельная эстетика Minecraft, прочитанная как
«терминал честного инженера»: жёсткие края, моноширинные данные, живые
метрики. Не ретро-игрушка — рабочий инструмент с пиксельным акцентом.

## Бренд

- **Знак — TPS-pulse**: пиксельная линия пульса (12×12 грид). Канонический
  вариант (рамка `--line`, фон `--bg`) — от 32px; упрощённый (без рамки,
  блоки 2×2) — 16px (favicon). Источники: `web/public/brand/mark.svg`,
  `mark-16.svg`; React — `web/components/BrandMark.tsx`.
- **Вордмарк**: «TrueTick» в VT323, цвет `--text`. Лого = знак + вордмарк
  (класс `.brand`).
- **Грасс-куб** (`.grass-cube`) — декоративный элемент (hero, CTA), НЕ бренд-знак.
- **Don'ts**: не скруглять, не перекрашивать, не наклонять, не ставить на
  пёстрый фон, не анимировать в UI-хроме.

## Палитра (роли)

| Токены | Роль |
|---|---|
| `--bg`, `--bg-2` | фон страницы / чередование секций |
| `--surface`, `--surface-2`, `--surface-3` | слои карточек и контролов |
| `--surface-sunken`, `--surface-sunken-2` | утопленная поверхность панелей / ступени градиентов |
| `--well` | recessed-фон инпутов/треков/графиков (темнее `--bg`) |
| `--surface-bad`, `--surface-bad-2`, `--line-bad` | красно-тонированные поверхности «них» (oversell-сравнение, flat-бар калькулятора) |
| `--well-green`, `--well-green-2` | градиент CTA-band |
| `--wrap-doc` | ширина longform-колонки (760px) |
| `--line`, `--line-soft` | бордеры 2px |
| `--grass` | действие, акцент, активные ссылки |
| `--grass-bright` | hover, пики графиков |
| `--grass-deep` | бордер/нижняя тень primary-кнопки |
| `--emerald` | вторичный акцент (деньги, экономия) |
| `--good` / `--warn` / `--bad` | **только реальные состояния** (статусы, метрики) |
| `--dirt`, `--dirt-dark` | декор «земля» (грасс-куб, грасс-блок) |
| `--text` / `--text-dim` / `--text-mute` | иерархия текста |
| `--on-grass` | текст на зелёном |

**Инвариант честности в цвете:** сигнальный цвет = фактическое состояние
системы. `--good` не используется в маркетинге «для красоты»; нет данных —
честный-пустой, не зелёный.

## Типографика

| Шрифт | Токен | Роль |
|---|---|---|
| VT323 | `--f-display` | заголовки, цифры-герои; всегда weight 400 |
| JetBrains Mono | `--f-mono` | данные: метрики, лейблы, кнопки, чипы, консоль |
| Manrope | `--f-body` | основной текст (body 17px / 1.55) |

Правило: **данные и управление — mono, повествование — body, крик — display.**

## Форма

- `border-radius: 0` — всегда. Скругление = чужой стиль. Единственное
  санкционированное исключение — `.live-dot` (круглый live-индикатор).
- Бордеры 2px `--line`; тени `--pix` (5px) / `--pix-sm` (3px) — жёсткие
  смещённые, без blur. Свечение `--glow` — только акцентные блоки.
- Исключение из «без blur»: сигнальные точки `.dot-good`/`.dot-warn`/`.dot-bad`
  и `.live-dot` несут мягкий `box-shadow: 0 0 8px` — это санкционированный
  сигнальный glow (статус виден), не декоративная тень.
- Фон — пиксель-грид 28px (см. `body`).

## Motion

- Переходы кнопок/карточек — `steps(2)`: пиксельный «щелчок», не плавность.
- Hover: сдвиг на −1/−2px + рост тени; active: вдавливание (+2px, тень 1px).
- `bob` — парение декора; `pulse` — live-индикатор.

## Компоненты (инвентарь globals.css)

`.btn` (+`-primary`/`-ghost`/`-lg`), `.chip` + `.dot-*`, `.block`/`.block-2`,
`.stat`, `.dash`, `.feat`, `.price`, `.faq-item`, `.cta-band`, `.eyebrow`,
`.section-title`, `.h-sub` (sized display-подзаголовок, VT323 400, 20px),
`.field` (инпут/селект/textarea: фон `--well`, 2px `--line`, без радиуса),
`.grass-cube`, range-инпуты, `.sec-alt` (чередующаяся секция: фон `--bg-2` +
верх/низ бордеры), `.console-box` (+`-title` — терминал-панель: 2px `--line`,
фон `--well`), `.blog-prose` (longform-типографика: display-h2, mono-h3/h4, 
полноценные pre/blockquote/img/hr-элементы, таблицы), `.doc-table` (standalone
таблицы данных: заголовки в `--f-mono`, чередование фона). Новые компоненты собирать из
этих примитивов; новый CSS-класс — только если примитива нет.

## Иконография

- **Набор**: субсет [Pixelarticons](https://pixelarticons.com) (MIT,
  генерится `web/scripts/gen-pixel-icons.mjs` → `web/components/icons/pixel.tsx`)
  + кастомные в том же 24×24 гриде (`custom.tsx`: GrassBlock, Pulse, Box).
- **Контракт**: `fill="currentColor"` (искл. GrassBlock — фикс-палитра),
  `shape-rendering="crispEdges"`, `aria-hidden`, размеры 16/20/24
  (не масштабировать в нецелые — ломает пиксели).
- **Цвет**: иконка наследует цвет текста; `--good/--warn/--bad` — только статусы.
- Эмодзи в UI запрещены (исключение — пользовательский/чатовый контент).

## Favicon / ассеты

`web/app/icon.svg` + `favicon.ico` (16 упрощённый + 32 канонический) +
`apple-icon.png` (180) + manifest-иконки 192/512. Регенерация:
`node scripts/gen-brand-assets.mjs` (из `web/`).

## Голос

EN для клиента. Честно и конкретно: числа с источником, «честный-пустой»
вместо выдуманных метрик, никаких фейковых рейтингов (в т.ч. в JSON-LD).
Цены — estimate, не quote.

---

## Дизайн-система в коде

> Спека происхождения: [2026-06-16-panel-redesign-design-system](../superpowers/specs/2026-06-16-panel-redesign-design-system.md).

### CSS-слои (`web/app/styles/`)

Слои объявлены в `web/app/globals.css` (он же только загрузчик через `@import`) в следующем порядке:

```
@layer tokens, base, primitives, components, landing, utilities
```

| Файл | Слой | Ответственность |
|---|---|---|
| `tokens.css` | `tokens` | `:root` — единственный источник истины для всех CSS-переменных (`--bg`, `--grass`, `--f-mono` и т.д.) |
| `base.css` | `base` | Сброс браузерных умолчаний, базовая типографика (`body`, `p`, `a`), типо-хелперы (`.mono`, `.wrap`, `.eyebrow`, `.h-display`, `.section-title`, `.section-sub`, `.h-sub`, `.text-grass`/`.text-emerald`) |
| `primitives.css` | `primitives` | `.btn` (+`-primary`/`-ghost`/`-danger`/`-lg`), `.field` (+`--block`/`--sm`), `.chip` (+`.dot-*`), `.block`/`.block-2`, `.grass-cube` |
| `components.css` | `components` | Составные компоненты панели: `.nav`, `.rail`, `.rail-layout`, `.dash`, `.kv`/`.kv-row`, `.tgl`, `.pgroup`/`.prow`, `.savebar`, `.modal`/`.modal-back`, `.empty`, `.run-banner`, `.stat`/`.stat-row`, `.idhead`, `.search`, `.tabbar`, `.section-card`/`.section-stack`, `.auth-wrap`/`.auth-card` (`components/AuthShell.tsx` — общая карточка auth/404/error) и пр. |
| `landing.css` | `landing` | Секции лендинга: `.hero`, `.feat`, `.price`, `.calc`, `.mig`, `.faq-item`, `.cta-band`, `.foot` — не используются в панели |
| `utilities.css` | `utilities` | Одноцелевые помощники: `.center`, `.mt-s` |

`globals.css` — только `@import` каждого файла в правильном порядке; никакого CSS в нём самом.

### Библиотека примитивов (`web/components/ui/`)

Все компоненты экспортируются через barrel `web/components/ui/index.ts`.
`ConfirmProvider`/`useConfirm` монтируются единожды в `web/app/dashboard/layout.tsx` через `<ConfirmRoot>` — все страницы панели под `/dashboard` получают доступ к `useConfirm()` без дополнительных обёрток.

| Примитив | Назначение |
|---|---|
| `cx` | Утилита склейки className (falsy-значения отбрасываются) |
| `Button` | `.btn` + варианты (`default`/`primary`/`ghost`/`danger`) + размер (`md`/`lg`) + `busy`/`busyLabel` |
| `Field` / `FieldLabel` / `FieldHint` | `input`/`select`/`textarea` с классом `.field`; `FieldLabel` — обёртка `<label>`; `FieldHint` — подсказка с тоном `ok`/`bad` |
| `Chip` | `.chip` с опциональной dot-точкой (`good`/`warn`/`bad`/`mute`) |
| `Card` | `.block` (variant=«1») или `.block-2` (variant=«2») + опциональный `glow` |
| `IconButton` | `<button aria-label>` с классом `icon-btn` (или `ico-sq` при `square`) |
| `GrassCube` | Декоративный грасс-куб через CSS (`--s` переменная) |
| `StatusChip` | `Chip` с честным маппингом lifecycle-состояний (running/starting/stopping/hibernated/installing/install_failed) |
| `CopyChip` | Кнопка-чип «скопировать адрес» с анимацией ✔ |
| `Tabs` | Клиентские вкладки; все панели остаются смонтированными (hidden через CSS) |
| `Sparkline` | SVG-спарклайн без зависимостей; ничего не рендерит при < 2 точках (честный-пустой) |
| `ConfirmProvider` / `useConfirm` | Контекст модального подтверждения; поддерживает `tone`/`requireText`/`run` (async с busy-state) |
| `Rail` / `RailItem` / `RailSep` / `RailLayout` | Боковая навигация настроек: контейнер, кнопка-пункт (active/danger), разделитель, макет-обёртка |
| `Toggle` | Переключатель on/off с ARIA `role="switch"` |
| `StatRow` / `Stat` | Горизонтальная строка метрик; `Stat` принимает `k`/`v`/`u`/`sub`/`tone` |
| `KV` / `KVRow` | Таблица ключ–значение с опциональной кнопкой copy |
| `Empty` | Заглушка «нет данных» с грасс-кубом, заголовком, телом и actions |
| `RunBanner` | Горизонтальный баннер-уведомление (тон `warn`) |
| `SaveBar` | Прилипающий бар несохранённых изменений (dirty-count + discard/save) |
| `PropGroup` / `PropRow` | Раскрывающаяся группа настроек (`<details>`) + строка поля с changed-dot и reset |
| `SearchBox` | Поиск с иконкой `IconSearch` слева |
| `Identity` | Шапка профиля: аватар-инициал, email, chips, memberSince |
| `SectionCard` | Титулованная `.block`-секция страницы (`.section-card`): заголовок `.card-h`, подпись `.card-sub`, слот `actions`; соседей разделяет `.section-stack`. Единственная обёртка для секций панели вместо голого `h2` на сетке (Members, API keys, Wallet, админ-таблицы) |

### Правила

- **Композь экраны из примитивов**: новый экран = набор компонентов из `@/components/ui`, не новый CSS-класс.
- **Никаких инлайн-стилей** для значений, покрытых DS — исключение только проброс CSS-переменной (например, `style={{ "--s": "44px" }}` для GrassCube).
- **Новое визуальное значение → токен**: добавь переменную в `tokens.css` и строку в эту таблицу. Разовый хардкод — не допускается.
- **Радиус 0 везде** (`.live-dot` — единственное санкционированное исключение).
- **Только токен-цвета**: никаких `#hex`/`rgb()` вне `tokens.css`.
