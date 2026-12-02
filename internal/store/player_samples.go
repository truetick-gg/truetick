package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/store/sqlc"
)

// InsertPlayerSample records one player-count observation for a running
// server (public-status peak-players history, SEO Phase 1b sampler). Takes
// plain args rather than a Params struct so *Store satisfies the sampler's
// SampleWriter interface structurally, without an adapter shim.
func (s *Store) InsertPlayerSample(ctx context.Context, serverID string, players int32) error {
	return s.q.InsertPlayerSample(ctx, sqlc.InsertPlayerSampleParams{ServerID: serverID, Players: players})
}

// PeakPlayersSince returns the max player count sampled for serverID at or
// after the window start (0 when no samples exist — no data is not an
// error; the caller renders an honest empty state, not a fabricated number).
func (s *Store) PeakPlayersSince(ctx context.Context, serverID string, since time.Time) (int32, error) {
	return s.q.PeakPlayersSince(ctx, sqlc.PeakPlayersSinceParams{
		ServerID:  serverID,
		SampledAt: pgTimestamptz(since),
	})
}

// PrunePlayerSamples deletes samples older than the given retention window
// (days). Mirrors PruneServerEvents' days-based signature.
func (s *Store) PrunePlayerSamples(ctx context.Context, days int32) error {
	return s.q.PrunePlayerSamples(ctx, days)
}

// ListServerEventsSince returns server_events for serverID at or after the
// window start, oldest first — uptime-% derivation (internal/api) walks the
// window forward from a known start-state.
func (s *Store) ListServerEventsSince(ctx context.Context, serverID string, since time.Time) ([]ServerEvent, error) {
	rows, err := s.q.ListServerEventsSince(ctx, sqlc.ListServerEventsSinceParams{
		ServerID:  serverID,
		CreatedAt: pgTimestamptz(since),
	})
	if err != nil {
		return nil, err
	}
	out := make([]ServerEvent, 0, len(rows))
	for _, r := range rows {
		out = append(out, ServerEvent{
			ID:        r.ID,
			ServerID:  r.ServerID,
			AccountID: r.AccountID,
			Kind:      r.Kind,
			Detail:    r.Detail,
			Region:    r.Region,
			CreatedAt: r.CreatedAt.Time,
		})
	}
	return out, nil
}

// LastEventBefore returns the most recent server_events row strictly before
// the cutoff — seeds the running/hibernated state a window starts in.
// found is false when the server has no history before the cutoff (caller
// falls back to the server's current state); callers never see pgx.ErrNoRows.
func (s *Store) LastEventBefore(ctx context.Context, serverID string, before time.Time) (ServerEvent, bool, error) {
	r, err := s.q.LastEventBefore(ctx, sqlc.LastEventBeforeParams{
		ServerID:  serverID,
		CreatedAt: pgTimestamptz(before),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ServerEvent{}, false, nil
		}
		return ServerEvent{}, false, err
	}
	return ServerEvent{
		ID:        r.ID,
		ServerID:  r.ServerID,
		AccountID: r.AccountID,
		Kind:      r.Kind,
		Detail:    r.Detail,
		Region:    r.Region,
		CreatedAt: r.CreatedAt.Time,
	}, true, nil
}
