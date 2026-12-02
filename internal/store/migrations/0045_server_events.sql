-- +goose Up
-- Forensic event log (admin-only surface). server_id has NO foreign key on
-- purpose: history must survive server deletion (support forensics after
-- "delete and run"). Same reason the server_audit FK is dropped below.
CREATE TABLE server_events (
    id         TEXT PRIMARY KEY,
    server_id  TEXT NOT NULL,
    account_id TEXT NOT NULL,
    kind       TEXT NOT NULL,
    detail     TEXT NOT NULL DEFAULT '',
    region     TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX server_events_server_idx ON server_events (server_id, created_at DESC);

-- server_audit history must also survive deletion; additionally the CASCADE
-- made the server.delete audit row itself impossible (parent gone → FK 23503,
-- silently swallowed by recordAudit's log-and-continue).
ALTER TABLE server_audit DROP CONSTRAINT server_audit_server_id_fkey;

-- +goose Down
ALTER TABLE server_audit ADD CONSTRAINT server_audit_server_id_fkey
    FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;
DROP TABLE server_events;
