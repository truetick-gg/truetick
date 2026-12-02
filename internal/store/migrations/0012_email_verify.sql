-- +goose Up
ALTER TABLE users ADD COLUMN email_verified      BOOLEAN     NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN email_verify_token  TEXT;                 -- random, NULL once used
ALTER TABLE users ADD COLUMN email_verify_sent_at TIMESTAMPTZ;
CREATE INDEX idx_users_verify_token ON users (email_verify_token) WHERE email_verify_token IS NOT NULL;

-- +goose Down
DROP INDEX idx_users_verify_token;
ALTER TABLE users DROP COLUMN email_verify_sent_at;
ALTER TABLE users DROP COLUMN email_verify_token;
ALTER TABLE users DROP COLUMN email_verified;
