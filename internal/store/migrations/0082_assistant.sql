-- +goose Up
-- AI-помощник (ADR-0099), expand-only. raw — сообщение провайдера как есть,
-- TEXT, а не JSONB: JSONB переупорядочивает ключи, а история треда обязана
-- уходить обратно в API неизменной (thinking-блоки Opus 5.5 привязаны к
-- префиксу). display — события, которые видел клиент, для перерисовки треда.
CREATE TABLE assistant_threads (
    id           TEXT PRIMARY KEY,
    server_id    TEXT NOT NULL,
    account_id   TEXT NOT NULL,
    user_id      TEXT NOT NULL,
    provider     TEXT NOT NULL,
    model        TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at    TIMESTAMPTZ,
    escalated_at TIMESTAMPTZ,
    solved       BOOLEAN
);
CREATE INDEX assistant_threads_open_idx ON assistant_threads (server_id, user_id, last_at DESC) WHERE closed_at IS NULL;
CREATE INDEX assistant_threads_last_idx ON assistant_threads (last_at);

CREATE TABLE assistant_messages (
    thread_id          TEXT NOT NULL REFERENCES assistant_threads(id) ON DELETE CASCADE,
    seq                INT  NOT NULL,
    role               TEXT NOT NULL,
    raw                TEXT NOT NULL,
    display            JSONB NOT NULL DEFAULT '[]',
    input_tokens       BIGINT NOT NULL DEFAULT 0,
    output_tokens      BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
    cost_micros        BIGINT NOT NULL DEFAULT 0,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, seq)
);

-- Месячный расход помощника на аккаунт; month_key — 'YYYY-MM' UTC, как у
-- free_awake_usage (billing.monthKeyUTC).
CREATE TABLE assistant_usage (
    account_id         TEXT NOT NULL,
    month_key          TEXT NOT NULL,
    input_tokens       BIGINT NOT NULL DEFAULT 0,
    output_tokens      BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
    cost_micros        BIGINT NOT NULL DEFAULT 0,
    turns              INT NOT NULL DEFAULT 0,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, month_key)
);

-- +goose Down
DROP TABLE assistant_usage;
DROP TABLE assistant_messages;
DROP TABLE assistant_threads;
