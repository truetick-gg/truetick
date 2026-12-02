package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// Diagnostic is one lag diagnosis of one server at one moment (migration
// 0071). Every measurement pointer below is nil when the collector did NOT
// take that measurement — mirroring TickMinute.MSPTp95 (internal/store/
// tickminutes.go). NULL is not 0: "we did not measure throttling" and "we
// measured it and it was zero" are opposite claims about the platform, and
// only the second one clears it of blame. Nothing on the read/write path may
// default a nil pointer to 0 — that would silently turn "unknown" into
// "clean."
type Diagnostic struct {
	ID, ServerID, NodeID, CoreType, MCVersion, Kind, Depth string
	CreatedAt                                              time.Time

	ThrottledPct, GCWallPct       *float64
	HeapUsedBytes, HeapMaxBytes   *int64
	TickingEntities, LoadedChunks *int32
	// WindowSeconds is how long ThrottledPct/GCWallPct were actually
	// measured over (migration 0072) — nil whenever the platform block
	// itself is absent (PlatformAbsent != ""), same NULL-not-0 reasoning as
	// the fields above: a diagnosis that never measured a window must never
	// read back as "measured over 0 seconds."
	WindowSeconds *float64

	PlatformAbsent, ContentAbsent string
	PlatformDetail, ContentDetail []byte // jsonb; nil = no detail
}

// InsertDiagnostic writes one diagnosis row. Every unmeasured field must
// arrive as a nil pointer on d — see the Diagnostic doc comment.
func (s *Store) InsertDiagnostic(ctx context.Context, d Diagnostic) error {
	return s.q.InsertDiagnostic(ctx, sqlc.InsertDiagnosticParams{
		ID:              d.ID,
		ServerID:        d.ServerID,
		NodeID:          d.NodeID,
		CoreType:        d.CoreType,
		McVersion:       d.MCVersion,
		Kind:            d.Kind,
		Depth:           d.Depth,
		ThrottledPct:    float8OrNull(d.ThrottledPct),
		GcWallPct:       float8OrNull(d.GCWallPct),
		HeapUsedBytes:   int8OrNull(d.HeapUsedBytes),
		HeapMaxBytes:    int8OrNull(d.HeapMaxBytes),
		TickingEntities: int4OrNull(d.TickingEntities),
		LoadedChunks:    int4OrNull(d.LoadedChunks),
		PlatformAbsent:  d.PlatformAbsent,
		ContentAbsent:   d.ContentAbsent,
		PlatformDetail:  d.PlatformDetail,
		ContentDetail:   d.ContentDetail,
		WindowSeconds:   float8OrNull(d.WindowSeconds),
	})
}

// ListDiagnostics returns up to limit diagnoses for a server, newest first —
// what the panel's card renders.
func (s *Store) ListDiagnostics(ctx context.Context, serverID string, limit int32) ([]Diagnostic, error) {
	rows, err := s.q.ListDiagnostics(ctx, sqlc.ListDiagnosticsParams{
		ServerID: serverID,
		Limit:    limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Diagnostic, 0, len(rows))
	for _, r := range rows {
		out = append(out, diagnosticFromRow(r))
	}
	return out, nil
}

// GetDiagnostic returns a single diagnosis by id. ok is false when no row
// matches — callers never see pgx.ErrNoRows.
func (s *Store) GetDiagnostic(ctx context.Context, id string) (Diagnostic, bool, error) {
	r, err := s.q.GetDiagnostic(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Diagnostic{}, false, nil
		}
		return Diagnostic{}, false, err
	}
	return diagnosticFromRow(r), true, nil
}

// LatestDiagnosticAt backs the per-server diagnose cooldown (spec §5). found
// is false when the server has never been diagnosed.
func (s *Store) LatestDiagnosticAt(ctx context.Context, serverID string) (time.Time, bool, error) {
	t, err := s.q.LatestDiagnosticAt(ctx, serverID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, err
	}
	return t.Time, true, nil
}

// PruneDiagnostics deletes diagnoses older than the retention window (days),
// mirroring PruneTickMinutes/PruneServerEvents' days-based signature.
func (s *Store) PruneDiagnostics(ctx context.Context, days int32) error {
	return s.q.PruneDiagnostics(ctx, days)
}

func diagnosticFromRow(r sqlc.ServerDiagnostic) Diagnostic {
	return Diagnostic{
		ID:              r.ID,
		ServerID:        r.ServerID,
		NodeID:          r.NodeID,
		CoreType:        r.CoreType,
		MCVersion:       r.McVersion,
		Kind:            r.Kind,
		Depth:           r.Depth,
		CreatedAt:       r.CreatedAt.Time,
		ThrottledPct:    nullFloat8(r.ThrottledPct),
		GCWallPct:       nullFloat8(r.GcWallPct),
		HeapUsedBytes:   nullInt8(r.HeapUsedBytes),
		HeapMaxBytes:    nullInt8(r.HeapMaxBytes),
		TickingEntities: nullInt4(r.TickingEntities),
		LoadedChunks:    nullInt4(r.LoadedChunks),
		PlatformAbsent:  r.PlatformAbsent,
		ContentAbsent:   r.ContentAbsent,
		PlatformDetail:  r.PlatformDetail,
		ContentDetail:   r.ContentDetail,
		WindowSeconds:   nullFloat8(r.WindowSeconds),
	}
}

// int8OrNull mirrors float8OrNull for bigint columns: nil must never become
// a stored 0 — see the Diagnostic doc comment.
func int8OrNull(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

// nullInt8 is int8OrNull's inverse: a NULL column round-trips as a nil
// pointer, never as a fabricated 0.
func nullInt8(v pgtype.Int8) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// int4OrNull mirrors float8OrNull for integer columns.
func int4OrNull(v *int32) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: *v, Valid: true}
}

// nullInt4 is int4OrNull's inverse.
func nullInt4(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	n := v.Int32
	return &n
}
