-- +goose Up
-- Вид бэкапа (R-N4 B1, ADR-0089 D05, ADR-0102), expand-only.
--
-- kind — каким путём снят бэкап: панель подписывает им строку, а корзины
-- ретенции по виду (ADR-0102, батч B3) заменят им один общий пул из 7 (почасовое
-- расписание стирает неделю истории за 7 часов); до B3 ретенция вид не читает.
-- Строки до этой миграции — 'legacy'.
-- reason уточняет вид, где у него несколько причин: у 'preop' — перед какой
-- операцией снят снимок ('version-change' …); иначе ''.
-- expires_at (TTL снимка перед операцией) и pinned_at («Keep» владельца)
-- добавлены сейчас, чтобы следующие батчи не ждали миграции; до них NULL и
-- никем не читаются. Старый код новые колонки не пишет: вставка без kind
-- получает 'legacy' по умолчанию.
ALTER TABLE backups
  ADD COLUMN kind text NOT NULL DEFAULT 'legacy'
    CHECK (kind IN ('legacy', 'auto', 'manual', 'scheduled', 'preop', 'reaped', 'adopted')),
  ADD COLUMN reason text NOT NULL DEFAULT '',
  ADD COLUMN expires_at timestamptz,
  ADD COLUMN pinned_at timestamptz;

-- +goose Down
ALTER TABLE backups
  DROP COLUMN pinned_at,
  DROP COLUMN expires_at,
  DROP COLUMN reason,
  DROP COLUMN kind;
