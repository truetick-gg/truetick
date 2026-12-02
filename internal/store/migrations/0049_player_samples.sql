-- +goose Up
CREATE TABLE server_player_samples (
  server_id  text        NOT NULL,
  players    int         NOT NULL,
  sampled_at timestamptz NOT NULL DEFAULT now()
);
-- No FK on servers (mirror server_events): a sample must survive a delete race
-- and never block deletion. Peak/prune query by (server_id, time).
CREATE INDEX server_player_samples_lookup ON server_player_samples (server_id, sampled_at DESC);

-- +goose Down
DROP TABLE server_player_samples;
