package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// TickMinute is one minute bucket of aggregated tick health for a server
// (migration 0062; written by the Task 6 aggregator, read by the Task 7
// history RPC and the Task 10 24h chart). MSPTp95 is nullable on purpose:
// cores below the tick-command floor (Forge/NeoForge, vanilla/Fabric below
// 1.20.3) never print a percentile, and a fabricated 0.0 there would read as
// a perfectly smooth server instead of "we don't know." Samples records how
// many polls fed the bucket — a minute built from 2 samples and one built
// from 12 are different-strength claims, and the consumer must be able to
// tell them apart.
type TickMinute struct {
	ServerID string
	Minute   time.Time
	TPS      float64
	MSPTMean float64
	MSPTp95  *float64
	Players  int32
	Lagging  bool
	Samples  int32
}

// UpsertTickMinute writes one aggregated minute for a server. The aggregator
// only ever writes CLOSED minutes (serverstats.BucketWriter), so in the steady
// state this is one write per minute — not the "re-flush of the still-open
// minute" this comment used to describe. Idempotence still matters, for a
// different reason: BucketWriter.catchUp re-walks minutes a delayed ticker
// missed, and rests on re-writing an existing row being a harmless no-op.
func (s *Store) UpsertTickMinute(ctx context.Context, in TickMinute) error {
	return s.q.UpsertTickMinute(ctx, sqlc.UpsertTickMinuteParams{
		ServerID: in.ServerID,
		Minute:   pgTimestamptz(in.Minute),
		Tps:      in.TPS,
		MsptMean: in.MSPTMean,
		MsptP95:  float8OrNull(in.MSPTp95),
		Players:  in.Players,
		Lagging:  in.Lagging,
		Samples:  in.Samples,
	})
}

// ListTickMinutesSince returns every bucket for one server at or after the
// window start, oldest first, so callers can plot left-to-right without
// re-sorting. limit caps the rows a single call can return; the caller sizes
// it from the window it asked for (see api.tickHistoryRowCap), where the
// (server_id, minute) primary key makes a larger result impossible — so the
// cap is a bound on the damage a wrong assumption could do, not a truncation
// the caller has to reason about.
func (s *Store) ListTickMinutesSince(ctx context.Context, serverID string, since time.Time, limit int32) ([]TickMinute, error) {
	rows, err := s.q.ListTickMinutesSince(ctx, sqlc.ListTickMinutesSinceParams{
		ServerID: serverID,
		Minute:   pgTimestamptz(since),
		Limit:    limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]TickMinute, 0, len(rows))
	for _, r := range rows {
		out = append(out, TickMinute{
			ServerID: r.ServerID,
			Minute:   r.Minute.Time,
			TPS:      r.Tps,
			MSPTMean: r.MsptMean,
			MSPTp95:  nullFloat8(r.MsptP95),
			Players:  r.Players,
			Lagging:  r.Lagging,
			Samples:  r.Samples,
		})
	}
	return out, nil
}

// PruneTickMinutes deletes buckets older than the retention window (days),
// mirroring PrunePlayerSamples' days-based signature.
func (s *Store) PruneTickMinutes(ctx context.Context, days int32) error {
	return s.q.PruneTickMinutes(ctx, days)
}

// float8OrNull maps a nil domain pointer to an actually-NULL column, mirroring
// textOrNull. nil must never become a stored 0.0: a 0ms p95 is a real (if
// implausible) measurement, and NULL is the honest "no measurement" state.
func float8OrNull(f *float64) pgtype.Float8 {
	if f == nil {
		return pgtype.Float8{}
	}
	return pgtype.Float8{Float64: *f, Valid: true}
}

// nullFloat8 is float8OrNull's inverse: a NULL column round-trips as a nil
// pointer, never as a fabricated 0.0.
func nullFloat8(v pgtype.Float8) *float64 {
	if !v.Valid {
		return nil
	}
	f := v.Float64
	return &f
}
