-- +goose Up
-- node_moved_at: когда сервер последний раз переезжал между нодами.
-- Читает анти-пинг-понг ребаланса (serverCooldown): сервер, переехавший
-- недавно, не выбирается кандидатом снова. NULL = никогда не переезжал.
ALTER TABLE servers ADD COLUMN node_moved_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE servers DROP COLUMN node_moved_at;
