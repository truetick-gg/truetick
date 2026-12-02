-- +goose Up
-- users.role is granted by hand-typed SQL on prod (runbook §9) and has had no
-- CHECK since 0009 added the column. A typo ('staf') would create a ghost role
-- that platformRank ranks 0 — denied, but silently, with no error at grant
-- time. Named explicitly so the Down can drop it without guessing.
ALTER TABLE users ADD CONSTRAINT users_role_check CHECK (role IN ('user','admin','staff'));

-- +goose Down
ALTER TABLE users DROP CONSTRAINT users_role_check;
