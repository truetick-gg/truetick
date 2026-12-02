-- +goose Up
-- Subusers (ADR-0025): a user's access to an account is a membership row, not the
-- old 1:1 users.account_id assumption. Roles: 'owner' (full) | 'member' (manage
-- servers, no billing/delete/members). Backfill makes every existing user the
-- owner of their home account, so current 1:1 accounts keep working unchanged.
CREATE TABLE account_members (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES users(id)    ON DELETE CASCADE,
    role       TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner','member')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, user_id)
);
CREATE INDEX idx_account_members_user ON account_members (user_id);

CREATE TABLE account_invites (
    token       TEXT PRIMARY KEY,
    account_id  TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    email       TEXT NOT NULL,
    role        TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner','member')),
    invited_by  TEXT NOT NULL REFERENCES users(id),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    accepted_at TIMESTAMPTZ
);
CREATE INDEX idx_account_invites_account ON account_invites (account_id);

INSERT INTO account_members (account_id, user_id, role)
SELECT account_id, id, 'owner' FROM users
ON CONFLICT DO NOTHING;

-- +goose Down
DROP TABLE account_invites;
DROP TABLE account_members;
