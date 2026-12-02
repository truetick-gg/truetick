# ADR-0058: операторские алерты — только Discord, без почтового рельса

- **Статус:** Accepted
- **Дата:** 2026-07-30
- **Уточняет:** [ADR-0030](ADR-0030-observability-free-tier-stack.md) (free-tier наблюдаемость),
  план [W2 capacity-buffer](../superpowers/plans/2026-07-23-w2-capacity-buffer.md) (там канал был
  «Discord + email fan-out»)

## Контекст

Операторские алерты (никогда не клиентские) сегодня рождаются в трёх местах:

| Рельс | Что шлёт | Куда шло до этого ADR |
|---|---|---|
| `capwatch.NewNotifier` в `cmd/controlplane` | `capwatch` (просадка буфера ёмкости, платный отказ), `memwatch` (мало headroom до OOM), крэш-алерты (свои и от agent-нод) | Discord-вебхук **+ письмо** через SMTP (`ALERT_EMAIL_TO`) |
| `deploy/healthcheck.sh` (cron `*/2`) | смена состояния бокса (down / recovered), порог диска | вебхук из файла `/srv/mchost/alert-webhook` **+ письмо** через Resend API (`ALERT_EMAIL`) |
| `deploy/backup-offsite.sh` (cron 04:30) | провал офсайт-бэкапа, пропущенные из-за размера миры | то же самое |

Почтовый рельс во всех трёх случаях — **тот же аккаунт Resend, что несёт клиентскую почту**:
верификацию адреса, сброс пароля, `low_balance`, `server_stopped_no_balance`,
`free_hours_exhausted`, `spend_cap_reached` (`cmd/controlplane/notify.go`). План бесплатный, квота
на письма общая — операторский алерт, который читает один основатель, тратит её наравне с письмом,
которое ждёт платящий клиент. Алерты при этом уже дублируются в Discord и **всегда** пишутся в лог
процесса (`capwatch ALERT:` / `memwatch ALERT:`), то есть письмо не несло информации, которой нет в
двух других местах.

Замер на NA-боксе (`docker logs --since 24h repo-controlplane-1`, 2026-07-30): 2 алерта за сутки —
`memwatch ALERT: Memory headroom low: firsmp (1100 MB left)` и `capwatch ALERT: capacity buffer
low in eu`. Это не потоп, но это постоянный фон, растущий с числом нод и серверов, и он оплачивается
из квоты клиентской почты.

Отдельная находка при разборе: файла `/srv/mchost/alert-webhook`, который ищут оба cron-скрипта,
**нет ни на одном боксе флота** (проверено на `dedic`, `eu-dedic`, `free-dedic`, `eu2-dedic`,
`dev-dedic`). То есть их алерты фактически были email-only, а «Discord если есть файл» — мёртвая
ветка кода. При этом на NA-боксе давно живёт `ALERT_DISCORD_WEBHOOK` в `.env.prod` (его читает
control-plane).

## Решение

**Discord — единственный канал операторских алертов.** Почтовый рельс убран из всех трёх мест:

- `capwatch.NewNotifier(webhookURL, client, logf)` — параметры `Mailer`/`emailTo` и сам тип
  `capwatch.Mailer` удалены; в `cmd/controlplane/main.go` удалён хелпер `mailerOrNil`, переменная
  `ALERT_EMAIL_TO` больше не читается. Стартовые warning'и («канала нет → алерты только в лог»)
  теперь смотрят ровно на `ALERT_DISCORD_WEBHOOK`.
- `deploy/healthcheck.sh` и `deploy/backup-offsite.sh` — блок `api.resend.com` удалён; вебхук
  берётся из `/srv/mchost/alert-webhook`, а если файла нет (то есть всегда, см. выше) — из
  `ALERT_DISCORD_WEBHOOK` в `.env.prod`. Это чинит мёртвую ветку: скрипты впервые получают рабочий
  Discord-канал вместо письма.

**Клиентская почта не тронута.** `cmd/controlplane/notify.go` (outbox: low_balance,
server_stopped_no_balance, autotopup_link, free_hours_exhausted, spend_cap_reached), верификация
адреса, сброс пароля — всё продолжает ходить по SMTP как раньше. Именно ради них квота и
освобождается.

## Альтернативы

- **Просто снять `ALERT_EMAIL_TO`/`ALERT_EMAIL` в `.env.prod` на боксе.** Отвергнуто: box-local
  правка без записи в коде — ровно тот класс, который в этом проекте уже давал ложь («durable =
  committed»); код и доки продолжали бы утверждать «Discord + email», следующая нода/сессия вернула
  бы почту. Плюс это не чинит мёртвую ветку с несуществующим `alert-webhook`-файлом.
- **Оставить email как fallback, когда Discord-вебхук не ответил.** Отвергнуто на этом шаге: чтобы
  fallback имел смысл, нужен ретрай/очередь (одиночный POST падает и по сетевой мигалке), то есть
  заметная механика ради канала, который мы и хотим не использовать. Провал доставки в Discord
  логируется (`capwatch: discord notify: status %d` / `transport error`), лог остаётся нижним
  рельсом.
- **Перевести операторские алерты на отдельный почтовый аккаунт/провайдера.** Отвергнуто: второй
  аккаунт — второй счёт и второй набор DNS/DKIM ради канала, который дублирует Discord.

## Последствия

- **Плюс:** квота Resend расходуется только клиентской почтой — тем, что реально влияет на клиента
  (деньги, доступ, восстановление аккаунта).
- **Плюс:** `healthcheck.sh` / `backup-offsite.sh` впервые получают работающий Discord-канал (раньше
  их «Discord» зависел от файла, которого нет ни на одном боксе).
- **Минус (честно):** каналов теперь два, а не три, и оба — Discord + лог. Если Discord-вебхук
  отозван или Discord лежит, операторский алерт остаётся только в логах бокса, и никакого пуша не
  будет. Компенсация — внешний слой уптайма (`.github/workflows/uptime.yml`, отдельный вебхук
  `DISCORD_DEPLOY_WEBHOOK`) и [status.truetick.gg](https://status.truetick.gg) (Kuma), которые не
  зависят от этого рельса.
- **Операционно:** `ALERT_EMAIL_TO` и `ALERT_EMAIL` в `.env.prod` становятся мёртвыми переменными —
  их никто не читает; удалить можно при следующей правке файла, отдельного действия на боксе релиз
  не требует. `ALERT_DISCORD_WEBHOOK` печётся в контейнер при **создании** — правка требует
  `up -d controlplane` с `IMAGE_TAG`, не `restart` (deploy.md §4j).
