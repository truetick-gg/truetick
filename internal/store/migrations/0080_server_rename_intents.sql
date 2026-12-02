-- +goose Up
-- server_rename_intents: намерение ренейма (ADR-0083, Task 16b). Пишется ДО шага
-- ноды и удаляется на определённом исходе; «удержанный» ренейм (нода и БД могут
-- расходиться) оставляет строку. При старте control-plane все строки берутся под
-- защёлку до первого reconcile и до приёма join'ов, а settler доводит или
-- откатывает их сам. Без FK: old_id перестаёт существовать в servers в момент
-- коммита, а намерение живёт до урегулирования. node_id и account_id — чьё и
-- где это намерение: settler сверяет их со строкой сервера и НЕ трогает ноду,
-- если намерение устарело (сервер удалён, имя занял чужой сервер на той же
-- ноде, сервер переехал или сменил аккаунт). Expand-only.
CREATE TABLE server_rename_intents (
    old_id     TEXT PRIMARY KEY,
    new_id     TEXT NOT NULL UNIQUE,
    node_id    TEXT NOT NULL,
    account_id TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE server_rename_intents;
