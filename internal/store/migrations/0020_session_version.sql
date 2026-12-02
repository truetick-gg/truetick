-- +goose Up
-- Monotonic session epoch: a plain integer that increments on every password
-- change. Replaces the time-based password_changed_at epoch, which had second
-- granularity — two password changes (or a login + change) within the same wall
-- clock second produced the SAME epoch, leaving a sub-second window where a cookie
-- minted just before a change was NOT invalidated. An integer counter advances on
-- every change with no granularity gap. The panel bakes session_version into the
-- cookie at login and rejects it on sensitive ops once the DB value moves on.
-- password_changed_at is retained (audit / "last changed" display); the epoch the
-- panel compares is now session_version.
ALTER TABLE users ADD COLUMN session_version INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE users DROP COLUMN session_version;
