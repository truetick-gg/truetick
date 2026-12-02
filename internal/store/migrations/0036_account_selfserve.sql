-- +goose Up
ALTER TABLE users ADD COLUMN reset_token TEXT;
ALTER TABLE users ADD COLUMN reset_token_expires TIMESTAMPTZ;
ALTER TABLE users ADD COLUMN pending_email TEXT;
ALTER TABLE users ADD COLUMN email_change_token TEXT;
ALTER TABLE users ADD COLUMN email_change_expires TIMESTAMPTZ;
-- Partial indexes for token lookups (mirrors 0012_email_verify's idx on email_verify_token):
-- token columns are NULL for the vast majority of rows, so a partial index keeps the
-- GetUserByResetToken / GetUserByEmailChangeToken lookups off a full users scan.
CREATE INDEX idx_users_reset_token ON users (reset_token) WHERE reset_token IS NOT NULL;
CREATE INDEX idx_users_email_change_token ON users (email_change_token) WHERE email_change_token IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_users_email_change_token;
DROP INDEX IF EXISTS idx_users_reset_token;
ALTER TABLE users DROP COLUMN email_change_expires;
ALTER TABLE users DROP COLUMN email_change_token;
ALTER TABLE users DROP COLUMN pending_email;
ALTER TABLE users DROP COLUMN reset_token_expires;
ALTER TABLE users DROP COLUMN reset_token;
