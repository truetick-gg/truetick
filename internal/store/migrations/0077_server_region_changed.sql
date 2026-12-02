-- +goose Up
-- region_changed_at: когда сервер последний раз менял РЕГИОН (ADR-0079).
-- Отдельная колонка от node_moved_at (0060) намеренно: у той своя политика —
-- ownerMoveCooldown = 1 час, побег с забитой ноды внутри региона. Общий
-- счётчик означал бы, что смена региона запирает спасательный переезд на
-- сутки, а спасательный переезд — смену региона на час.
-- NULL = регион никогда не меняли (это не «менялся в эпоху»).
ALTER TABLE servers ADD COLUMN region_changed_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE servers DROP COLUMN region_changed_at;
