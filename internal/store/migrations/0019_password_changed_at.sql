-- +goose Up
-- Per-user session epoch: changes whenever the password changes, so the panel can
-- reject signed cookies minted before the change (invalidates stolen/old sessions).
-- Existing rows default to now(); cookies minted at the next login carry the same
-- value, so one forced re-login (>=24h TTL) is the worst case for current sessions.
ALTER TABLE users ADD COLUMN password_changed_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE users DROP COLUMN password_changed_at;
