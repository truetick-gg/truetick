# TrueTick — Design System

Тёмный технический дашборд × играбельная воксельная эстетика Minecraft. Зелёная палитра.
Принцип продукта — «честный хостинг»; дизайн обязан выглядеть так же: **показывай данные, а не маркетинг**.

> **Источник правды — `styles.css` (`:root`).** Эта система зеркалит `web/app/globals.css` из
> репозитория `truetick-gg/truetick`. Меняешь стиль → правишь `styles.css`, затем витрину.
> Никогда не наоборот. Никогда не выдумывай значения — бери токен. Радиусов нет: углы всегда `0`.

## Файлы

| Файл | Что это |
|---|---|
| `styles.css` | **Все токены (`:root`) + классы компонентов.** Подключай первым на любой странице. |
| `ds-icons.js` | Канонический пиксельный набор иконок + бренд-знак. `window.TTIcons`, авто-гидрация `[data-icon]`. |
| `Design System.html` | Живая витрина — 29 разделов (открой и смотри готовые паттерны перед вёрсткой). |
| `ds-doc.css` | Хром только для витрины. **В прод не тащить.** |

Минимальный старт новой страницы:
```html
<link rel="stylesheet" href="styles.css">
<script src="ds-icons.js"></script>
<!-- иконка: <span data-icon="server" data-icon-size="24"></span> -->
```

## Цвет — точные имена токенов

```
База:      --bg #0b110d · --bg-2 #0e1611 · --surface #121c15 · --surface-2 #16221a · --surface-3 #1c2c22
Линии:     --line #25382c · --line-soft #1a2a20
Зелёные:   --grass #6cc24a · --grass-bright #8fe35c · --grass-deep #46962d · --emerald #2fd27a · --good #54e088
Земля:     --dirt #7c5331 · --dirt-dark #553720
Сигналы:   --warn #f4b14a · --bad #f2585d
Текст:     --text #eaf3ec · --text-dim #9fb2a6 · --text-mute #7e948a · --on-grass #08130b
```
Смысл цвета: **зелёный = здорово/действие**, янтарь = внимание/переход, красный = ложь/сбой, mute = спит/неактивно.

```css
/* ✅ */ color: var(--grass); border: 2px solid var(--line); box-shadow: var(--pix);
/* ❌ */ color: #6dc24b; border-radius: 8px;   /* выдуманный цвет + радиус — запрещено */
```

## Типографика — три гарнитуры по ролям (все с кириллицей)

| Токен | Гарнитура | Роль |
|---|---|---|
| `--f-display` / `--f-pixel` | VT323 | Заголовки, крупные цифры, бренд |
| `--f-mono` | JetBrains Mono | Данные, метки, кнопки, код, чипы |
| `--f-body` | Manrope | Параграфы, описания (body 17px / 1.55) |

Хелперы: `.h-display`, `.section-title`, `.eyebrow`, `.mono`, `.text-grass`, `.text-emerald`.

## Форма, тени, отступы

- **`border-radius: 0` везде.** Бордеры `2px solid var(--line)` (корпус телефона/акценты — 3px).
- Тени-смещение (не блюр): `--pix` (5/5), `--pix-sm` (3/3). Зелёный ореол `--glow` — только для live/приоритета.
- Кнопка primary: «3D»-кромка `0 4px 0 var(--grass-deep)`.
- Сетка: контент `--maxw 1200px`, поля `.wrap` 28px (моб 18px), секции `.sec` 100px (моб 70px), базовый `gap` 18px.
- Брейкпоинты: ≤980px (2-кол → 1, сетки 3→2, меню прячется) · ≤600px (всё в 1 колонку).

## Иконки (`ds-icons.js`)

Единый набор 24×24, `shape-rendering: crispEdges`, наследуют `currentColor`. Авто-гидрация:
```html
<span data-icon="zap" data-icon-size="20" style="color:var(--grass)"></span>
```
Имена: `server command folder archive box coin clock users` (объекты) · `play pause reload trash download upload check close` (действия) · `zap alert trendingUp sliders pulse` (сигналы) · `brand brandSimplified grassBlock` (бренд).
Размеры 16/20/24 (default 20). **Не подмешивай сторонние иконки и эмодзи в прод.** Бренд-знак — TPS-pulse (≥17px канон с рамкой, ≤16px — `brandSimplified`).

## Компоненты — классы (полные примеры в `Design System.html`)

- **Кнопки:** `.btn` · `.btn-primary` · `.btn-ghost` · `.btn-tg` (Telegram) · `.btn-lg` · `:disabled`.
- **Чипы/статусы:** `.chip` + `.dot-good/.dot-warn/.dot-bad` · `.live-dot` (пульс, только real-time) · `.eyebrow` · `.pop-flag` · `.save-badge`.
- **Статусы сервера** (`StatusChip`): Running(good) · Starting/Stopping(warn,glow) · **Sleeping(mute,без glow)** · Preparing world / Installing(warn) · Install failed(bad). Никогда не сворачивай переходное состояние в «Sleeping».
- **Навигация:** `.nav` (sticky+blur) · `.nav-links` · `.lang` (переключатель) · `.brand` (со знаком).
- **Вкладки** (`Tabs`): на тех же `.btn` (активная = `.btn-primary`); панели не размонтируются.
- **Формы:** `input[type=range]` (квадратный травяной ползунок) · `.ctrl`/`.ctrl-top .val`.
- **Дашборд:** `.dash` → `.dash-head`/`.dash-body` · `.stat-row`/`.stat` (`.k/.v/.u/.sub`) · `.graph-wrap` (canvas TPS) · `Sparkline` (220×48 SVG, <2 точек = не рисуем) · `Console` (`<pre>` лог + автодополнение + Run) · `.compare-card.them/.us` + `.alloc`.
- **Карточка сервера** (`ServerCard`): весь `.block` — кликабельная `<a>`; грасс-блок + имя хоста + `StatusChip` + copy-чип адреса.
- **Блоки лендинга:** `.feat` · `.price`/`.price.pop` · `.calc` · `.mig-step`/`.mig-visual` · `.phone`/`.tg-msg` · `.sla` · `.faq-item` · `.cta-band` · `.foot-*`.

## Мотивы

- `.grass-cube` (CSS-блок, размер через `--s`) или `data-icon="grassBlock"`. **1–2 воксельных акцента на экран**, не стены.
- Фон страницы несёт еле заметную пиксельную сетку 28×28 (уже в `body`).

## Движение

Ступенчатые transition `steps(2)` (пиксельный «клик»), `pulse` (live-dot), `bob` (`.cube-float`), `max-height` (FAQ). На проде уважать `prefers-reduced-motion`.

## Формы продукта (`CreateServerForm` · `ServerProperties` · `ModpackPicker`)

Общий примитив поля — класс `.field` (фон `--well #0a100c`, 2px бордер, моноширинный). Не инлайнь стили — используй классы:

```html
<label class="field-label">Hostname
  <input class="field" name="hostname" placeholder="survival">
  <span class="field-hint ok">address: <b>survival.truetick.gg</b></span>
</label>
```

- **`.field`** — input/select/textarea (block, width 100%, margin-top 8, padding 12). `.field--sm` — компактный для сеток (padding 10, без margin).
- **`.field-label`** — обёртка-лейбл (mono 14px). **`.field-hint`** — подсказка снизу; `.ok` (валидно, grass-bright) / `.bad` (ошибка).
- **`.prop-group` + `.prop-grid`** (`ServerProperties`) — сгруппированные настройки, auto-fill `minmax(220px,1fr)`; каждое поле — `.prop-field` (label-колонка). bool/enum → `select` с пунктом «default», int → number, text → input. Пустое = «default» (не пишется).
- **`.pick-list` + `.picked`** (`ModpackPicker`) — список результатов поиска (бордер между `li`, иконка+имя+`.desc`) и карточка выбранного (зелёный бордер + glow).

**Честность в формах — это часть системы, не опция:**
- Исчерпана ёмкость → «At capacity — we don't oversell», кнопка `disabled`. Никогда не показывай фейковый свободный слот.
- Версия модпака **закреплена** («pinned — upgrades only when you choose») — анти-lock-in.
- Лимит серверов аккаунта и нехватка RAM гейтятся в UI (`disabled` + текст), а не только на бэке.
- Состояния кнопки: `disabled` при невалидности/в процессе, текст меняется на «Creating…» / «Saving…».

## Расширение системы

Не хватает токена/компонента → добавь в `:root` `styles.css` (не инлайном), задокументируй секцией в `Design System.html`. Тогда он переиспользуемый, а не разовый хак.
