-- +goose Up
-- Выбор версии мода (feat/mod-pin-tails), expand-only.
--
-- version_label — как владелец узнаёт закреплённую сборку: номер версии
-- (Modrinth version_number, например «9.4.1») или название файла CurseForge.
-- version_spec остаётся тем, что уходит в itzg (id сборки / file id); метка —
-- только для показа и пишется в момент закрепления из ответа каталога.
-- '' — метки нет (не закреплено, закреплено до этой миграции или сервер на
-- LATEST/SNAPSHOT, где сборку не с чем сверить) — панель тогда показывает
-- version_spec, как и раньше. Старый код колонку не читает и не пишет.
ALTER TABLE server_mods ADD COLUMN version_label text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE server_mods DROP COLUMN version_label;
