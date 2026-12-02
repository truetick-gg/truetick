-- +goose Up
-- Fleet autoscaling (ADR-0041 / F3): node provenance/cost + an event log.
-- Existing rows default to provider='manual', role='baseline' so the manual
-- NA/EU nodes are never treated as auto-provisioned burst capacity.
ALTER TABLE nodes
  ADD COLUMN provider             TEXT        NOT NULL DEFAULT 'manual',
  ADD COLUMN instance_id          TEXT        NOT NULL DEFAULT '',
  ADD COLUMN role                 TEXT        NOT NULL DEFAULT 'baseline',
  ADD COLUMN cost_per_hour_micros BIGINT      NOT NULL DEFAULT 0,
  ADD COLUMN provisioned_at       TIMESTAMPTZ,
  ADD COLUMN cordoned_at          TIMESTAMPTZ;

CREATE TABLE fleet_events (
  id                   BIGSERIAL PRIMARY KEY,
  node_id              TEXT NOT NULL,
  provider             TEXT NOT NULL DEFAULT '',
  region               TEXT NOT NULL DEFAULT '',
  role                 TEXT NOT NULL DEFAULT '',
  action               TEXT NOT NULL,          -- provisioned|terminated|bootstrap_failed|drain_stalled
  cost_per_hour_micros BIGINT NOT NULL DEFAULT 0,
  started_at           TIMESTAMPTZ,
  ended_at             TIMESTAMPTZ,
  cost_micros          BIGINT NOT NULL DEFAULT 0,
  note                 TEXT NOT NULL DEFAULT '',
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX fleet_events_node ON fleet_events (node_id);

-- +goose Down
DROP TABLE fleet_events;
ALTER TABLE nodes
  DROP COLUMN provider,
  DROP COLUMN instance_id,
  DROP COLUMN role,
  DROP COLUMN cost_per_hour_micros,
  DROP COLUMN provisioned_at,
  DROP COLUMN cordoned_at;
