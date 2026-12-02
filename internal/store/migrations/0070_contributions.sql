-- +goose Up
-- Contribution rewards: user submits a link (post/video/modpack), a human
-- reviews it, approve credits the wallet. reward_micros is written at INSERT
-- (the kind's tariff) so the monthly caps can be enforced on submission with
-- pending rows counted — accepting work and then refusing to pay would be
-- dishonest, so the ceiling guards the door, not the payout.
CREATE TABLE contributions (
    id             TEXT PRIMARY KEY,
    account_id     TEXT NOT NULL REFERENCES accounts(id),
    kind           TEXT NOT NULL,
    url            TEXT NOT NULL,
    url_norm       TEXT NOT NULL,
    note           TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'pending'
                   CHECK (status IN ('pending', 'approved', 'rejected')),
    reward_micros  BIGINT NOT NULL DEFAULT 0,
    reject_reason  TEXT NULL,
    reviewed_by    TEXT NULL,
    reviewed_at    TIMESTAMPTZ NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- GLOBAL, not per-account: the same video must not be claimed twice. Partial
-- on status: a REJECTED link must stay resubmittable, because the usual
-- rejection ("no disclosure in the content") is fixed on that very URL. A
-- fully global index would make every rejection permanent.
CREATE UNIQUE INDEX contributions_url_norm_idx ON contributions (url_norm) WHERE status <> 'rejected';
CREATE INDEX contributions_account_idx ON contributions (account_id, created_at DESC);
CREATE INDEX contributions_pending_idx ON contributions (created_at) WHERE status = 'pending';

-- +goose Down
DROP TABLE contributions;
