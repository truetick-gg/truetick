-- +goose Up
-- Per-server SFTP access (ADR-0031): opt-in flag + argon2id password hash.
-- Pushed to nodes inside ServerSpec; the DB-less agent validates logins locally.
ALTER TABLE servers ADD COLUMN sftp_enabled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE servers ADD COLUMN sftp_password_hash TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE servers DROP COLUMN sftp_password_hash;
ALTER TABLE servers DROP COLUMN sftp_enabled;
