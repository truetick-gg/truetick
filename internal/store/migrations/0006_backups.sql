-- +goose Up
CREATE TABLE backups (
    id         TEXT PRIMARY KEY,
    server_id  TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    size_bytes BIGINT NOT NULL,
    path       TEXT NOT NULL
);
CREATE INDEX backups_server_idx ON backups (server_id, created_at DESC);

-- +goose Down
DROP TABLE backups;
