-- +goose Up
CREATE TABLE server_schedules (
    id           TEXT PRIMARY KEY,
    server_id    TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    kind         TEXT NOT NULL,
    cron_expr    TEXT NOT NULL,
    command      TEXT NOT NULL DEFAULT '',
    enabled      BOOLEAN NOT NULL DEFAULT true,
    next_run_at  TIMESTAMPTZ NOT NULL,
    last_run_at  TIMESTAMPTZ,
    last_status  TEXT NOT NULL DEFAULT '',
    last_error   TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_server_schedules_due ON server_schedules (enabled, next_run_at);
CREATE INDEX idx_server_schedules_server ON server_schedules (server_id);

-- +goose Down
DROP TABLE server_schedules;
