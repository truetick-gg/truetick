-- +goose Up
-- AI-помощник S2 (ADR-0099), expand-only.
--
-- assistant_actions — каждое пишущее действие помощника: и журнал отката
-- («Undo turn»), и ожидающие подтверждения владельца (опасные ключи, рестарт
-- при игроках онлайн). Спека называла таблицу assistant_undo; одна таблица на
-- оба случая, потому что ожидающее действие после Apply становится обычным
-- откатываемым действием с тем же id.
--   status:  pending → applied | dismissed | expired;  applied → undone
--            (failed — запись не удалась; в журнале остаётся для транскрипта)
--   request: что именно выполнить — для pending это ровно то, что выполнит
--            Apply; модель к этой строке доступа не имеет.
--   before:  состояние до записи (NULL — действие не откатывается: power, а
--            также pending, пока его не применили).
--   after:   что записал помощник — откат проверяет, что владелец не поменял
--            это позже, и не затирает его правку.
CREATE TABLE assistant_actions (
    id          TEXT PRIMARY KEY,
    thread_id   TEXT NOT NULL REFERENCES assistant_threads(id) ON DELETE CASCADE,
    turn_id     TEXT NOT NULL,
    server_id   TEXT NOT NULL,
    account_id  TEXT NOT NULL,
    user_id     TEXT NOT NULL,
    tool        TEXT NOT NULL,
    status      TEXT NOT NULL,
    request     JSONB NOT NULL,
    before      JSONB,
    after       JSONB,
    summary     TEXT NOT NULL DEFAULT '',
    diff        TEXT NOT NULL DEFAULT '',
    reason      TEXT NOT NULL DEFAULT '',
    result      TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL,
    resolved_at TIMESTAMPTZ,
    -- reported_at: когда модель последний раз узнала о статусе. Своё действие
    -- она узнаёт из ответа тула (ставится при вставке); Apply/Dismiss/Undo
    -- владельца и истечение карточки сбрасывают в NULL, и следующий ход
    -- начинается с заметки о том, что изменилось вне чата.
    reported_at TIMESTAMPTZ
);
CREATE INDEX assistant_actions_thread_idx ON assistant_actions (thread_id, created_at);

-- Кто нажал: человек в панели ('user', по умолчанию — все существующие строки)
-- или помощник от его имени ('assistant'); user_id в обоих случаях — человек.
ALTER TABLE server_audit ADD COLUMN actor_kind TEXT NOT NULL DEFAULT 'user';

-- +goose Down
ALTER TABLE server_audit DROP COLUMN actor_kind;
DROP TABLE assistant_actions;
