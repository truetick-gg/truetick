-- +goose Up
-- ADR-0082: 'reviewer' — a role OUTSIDE the platformRank ladder that reviews
-- the earn queue (AdminListContributions / AdminReviewContribution) and
-- reaches nothing else. The CHECK is widened rather than dropped: the typo
-- guard 0075 added is the only thing between hand-typed runbook SQL and a
-- ghost role that ranks 0 and silently grants nothing.
ALTER TABLE users DROP CONSTRAINT users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check CHECK (role IN ('user','admin','staff','reviewer'));

-- +goose Down
-- Demote live reviewers first: without this the rollback fails on any row
-- holding the value the narrower CHECK no longer admits.
UPDATE users SET role = 'user' WHERE role = 'reviewer';
ALTER TABLE users DROP CONSTRAINT users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check CHECK (role IN ('user','admin','staff'));
