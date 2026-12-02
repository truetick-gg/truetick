-- +goose Up
-- Minute buckets of tick health, so "was it lagging yesterday?" has an answer.
-- Expand-only: a new table, nothing existing is touched.
CREATE TABLE server_tick_minutes (
    -- No FK on servers (mirror server_player_samples/server_events): a bucket
    -- must survive a delete race and never block deletion. The customer most
    -- likely to delete right after this table's whole reason to exist — "a
    -- lagging night" — is exactly the customer a CASCADE would erase the
    -- evidence for.
    server_id  text        NOT NULL,
    minute     timestamptz NOT NULL,
    tps        double precision NOT NULL,
    mspt_mean  double precision NOT NULL,
    -- NULL, not 0: cores below the tick-command floor print no percentile, and
    -- a fabricated 0ms tail would read as a perfectly smooth server.
    mspt_p95   double precision,
    players    integer     NOT NULL,
    lagging    boolean     NOT NULL,
    -- How many polls this bucket aggregates. A minute built from 2 samples is
    -- not the same claim as one built from 12, and the chart has to say so.
    samples    integer     NOT NULL,
    -- PRIMARY KEY already gives a (server_id, minute DESC)-compatible btree;
    -- Postgres reads it backwards for free and ListTickMinutesSince sorts
    -- ascending anyway, so a second index here would just be dead weight.
    PRIMARY KEY (server_id, minute)
);

-- +goose Down
DROP TABLE server_tick_minutes;
