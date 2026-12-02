-- +goose Up
-- Email identity is case-insensitive.
--
-- users.email shipped as a plain UNIQUE TEXT (0004_users.sql) and every lookup
-- was an exact match, so "Alex@example.com" and "alex@example.com" were two
-- separate identities. Reported 2026-07-27 by a paying customer: he signed up
-- mixed-case, later typed his address in lowercase, and got a second, empty
-- account (fresh wallet + signup credit) instead of his own — from the panel it
-- looked like his server had vanished.
--
-- Three steps, in order. Every one is idempotent-safe on a DB that already
-- satisfies it, and none of them can fail on live data — a migration that
-- aborts here would keep the control-plane from starting.

-- 1. Park the losing row of any case-duplicate group so step 3 can build a
--    unique index. Winner = verified first, then oldest, then id (deterministic,
--    no ORDER BY on a mutable column). Nothing is deleted: the parked address
--    keeps the original inside it and is trivially reversible by hand, whereas
--    a DELETE in a forward-only migration is not. Parked rows cannot be logged
--    into (nobody types that address), which is the point — the duplicate they
--    came from is the account the user is NOT using.
UPDATE users u
SET email = 'dup.' || u.id || '.' || u.email
FROM (
    SELECT id,
           row_number() OVER (
               PARTITION BY lower(email)
               ORDER BY email_verified DESC, created_at ASC, id ASC
           ) AS rn
    FROM users
) r
WHERE r.id = u.id AND r.rn > 1;

-- 2. Canonicalize every surviving address (and any staged email change) to
--    lowercase, so what the panel, the admin table and the notifier read back is
--    exactly what the user types at login.
UPDATE users SET email = lower(email) WHERE email <> lower(email);
UPDATE users SET pending_email = lower(pending_email)
WHERE pending_email IS NOT NULL AND pending_email <> lower(pending_email);

-- 3. Enforce it in the DB, not just in Go: any path that writes a user row — a
--    future RPC, a manual fix on the box — is now unable to mint a case
--    duplicate. This index also backs the case-insensitive login lookup.
CREATE UNIQUE INDEX IF NOT EXISTS users_email_lower_key ON users (lower(email));

-- +goose Down
-- Only the index is reversible. Steps 1 and 2 rewrote data; the parked rows keep
-- their original address embedded ('dup.<user-id>.<email>') for manual recovery.
DROP INDEX IF EXISTS users_email_lower_key;
