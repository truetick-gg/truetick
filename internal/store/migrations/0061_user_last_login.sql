-- +goose Up
-- last_login_at: когда владелец последний раз входил в панель. Ребаланс
-- читает это как признак «аккаунт живой» — сервер такого владельца считается
-- вероятным кандидатом на скорое пробуждение. NULL = не входил ни разу с
-- момента появления колонки (честное «не знаем», признак просто не срабатывает).
ALTER TABLE users ADD COLUMN last_login_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE users DROP COLUMN last_login_at;
