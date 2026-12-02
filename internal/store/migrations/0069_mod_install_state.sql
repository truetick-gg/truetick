-- +goose Up
-- install_state: результат последней проверки совместимости для ЭТОЙ записи.
-- '' = не проверялась. Пустое значение читается как "ставить" (fail-open):
-- обратный выбор вырубил бы плагины у всего флота одной миграцией, а
-- пропущенная битая запись стоит одному серверу старта с диагнозом, который
-- internal/diag и так печатает. Значения: '', ok, prerelease_only, no_build,
-- wrong_kind, not_found — коды соответствуют sentinel-ошибкам internal/catalog.
ALTER TABLE server_mods ADD COLUMN install_state TEXT NOT NULL DEFAULT '';
-- checked_at: когда вердикт получен. NULL = никогда. Нужен ревалидатору
-- (обход от старейших) и панели — показать возраст проверки, чтобы вердикт
-- не выглядел вечным.
ALTER TABLE server_mods ADD COLUMN checked_at TIMESTAMPTZ NULL;

-- +goose Down
ALTER TABLE server_mods DROP COLUMN checked_at;
ALTER TABLE server_mods DROP COLUMN install_state;
