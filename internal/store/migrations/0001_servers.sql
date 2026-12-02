-- +goose Up
CREATE TABLE servers (
    id             TEXT PRIMARY KEY,
    hostname       TEXT NOT NULL UNIQUE,
    container      TEXT NOT NULL,
    addr           TEXT NOT NULL,
    state          TEXT NOT NULL DEFAULT 'hibernated',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_active_at TIMESTAMPTZ
);

-- +goose Down
DROP TABLE servers;
