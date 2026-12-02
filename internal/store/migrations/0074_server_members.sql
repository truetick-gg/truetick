-- +goose Up
-- Per-server member scope (ADR-0077, extends ADR-0025). Third role 'limited'
-- plus an ACL table that answers one question: which of the account's servers
-- can this member reach.
--
-- The CHECK in 0021 was declared inline on the column, unnamed, so Postgres
-- generated its name. Guessing that name is not safe: a wrong name paired
-- with DROP CONSTRAINT IF EXISTS would be a silent no-op — the old CHECK
-- would stay in place, and inserting role 'limited' would start failing only
-- once this ships to prod. The name is looked up from the catalog instead;
-- not finding it is a loud error (RAISE EXCEPTION), not a silent skip.
-- +goose StatementBegin
DO $$
DECLARE t text; c text;
BEGIN
  FOREACH t IN ARRAY ARRAY['account_members','account_invites'] LOOP
    SELECT conname INTO c FROM pg_constraint
     WHERE conrelid = t::regclass AND contype = 'c'
       AND pg_get_constraintdef(oid) ILIKE '%role%';
    IF c IS NULL THEN
      RAISE EXCEPTION 'role CHECK not found on %', t;
    END IF;
    EXECUTE format('ALTER TABLE %I DROP CONSTRAINT %I', t, c);
    EXECUTE format(
      'ALTER TABLE %I ADD CONSTRAINT %I CHECK (role IN (''owner'',''member'',''limited''))',
      t, t || '_role_check');
  END LOOP;
END $$;
-- +goose StatementEnd

-- account_id is denormalized: RemoveMember drops every scope row of a member
-- with a single DELETE, and ListServers can filter without a join to servers.
CREATE TABLE server_members (
    server_id  TEXT NOT NULL REFERENCES servers(id)  ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES users(id)    ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (server_id, user_id)
);
CREATE INDEX idx_server_members_user ON server_members (user_id, account_id);

-- Snapshot of the scope chosen at invite time (a one-shot payload that is
-- never queried by itself — hence an array column, not a join table).
ALTER TABLE account_invites ADD COLUMN scoped_server_ids TEXT[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE account_invites DROP COLUMN scoped_server_ids;
DROP TABLE server_members;
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['account_members','account_invites'] LOOP
    EXECUTE format('ALTER TABLE %I DROP CONSTRAINT %I', t, t || '_role_check');
    EXECUTE format(
      'ALTER TABLE %I ADD CONSTRAINT %I CHECK (role IN (''owner'',''member''))',
      t, t || '_role_check');
  END LOOP;
END $$;
-- +goose StatementEnd
