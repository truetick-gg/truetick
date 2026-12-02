package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/backup"
	"mchost/internal/store/sqlc"
)

// InsertBackup persists a backup metadata row. A backup without a Kind is
// recorded as backup.KindLegacy, not refused: every live path names its kind
// (api.CreateAndRecordBackup's callers, the adoption sweep), and the one that
// does not — backup.Manager.Create, test-only — would otherwise lose the row
// to the table's CHECK while its archive stays on disk.
func (s *Store) InsertBackup(ctx context.Context, b backup.Backup) error {
	kind := b.Kind
	if kind == "" {
		kind = backup.KindLegacy
	}
	return s.q.InsertBackup(ctx, sqlc.InsertBackupParams{
		ID:        b.ID,
		ServerID:  b.ServerID,
		CreatedAt: pgtype.Timestamptz{Time: b.CreatedAt, Valid: true},
		SizeBytes: b.SizeBytes,
		Path:      b.Path,
		Kind:      kind,
		Reason:    b.Reason,
		ExpiresAt: optTimestamptz(b.ExpiresAt),
	})
}

// ListExpiredSnapshots returns the snapshots taken before an operation whose
// 72-hour TTL has run out at now, oldest first (at most 500 a call): the TTL
// janitor's work list (ADR-0102 §5).
func (s *Store) ListExpiredSnapshots(ctx context.Context, now time.Time) ([]backup.Backup, error) {
	rows, err := s.q.ListExpiredSnapshots(ctx, sqlc.ListExpiredSnapshotsParams{
		Now:           pgtype.Timestamptz{Time: now, Valid: true},
		CreatedBefore: pgtype.Timestamptz{Time: now.Add(-backup.PreopTTL), Valid: true},
	})
	if err != nil {
		return nil, err
	}
	out := make([]backup.Backup, len(rows))
	for i, r := range rows {
		out[i] = toBackup(r)
	}
	return out, nil
}

// optTimestamptz is t as a nullable timestamptz: nil is NULL.
func optTimestamptz(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

// ListBackups returns the backups for a server, newest-first.
func (s *Store) ListBackups(ctx context.Context, serverID string) ([]backup.Backup, error) {
	rows, err := s.q.ListBackups(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]backup.Backup, len(rows))
	for i, r := range rows {
		out[i] = toBackup(r)
	}
	return out, nil
}

// GetBackup returns a single backup by id, or backup.ErrNotFound.
func (s *Store) GetBackup(ctx context.Context, id string) (backup.Backup, error) {
	r, err := s.q.GetBackup(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return backup.Backup{}, backup.ErrNotFound
	}
	if err != nil {
		return backup.Backup{}, err
	}
	return toBackup(r), nil
}

// DeleteBackup removes a backup metadata row.
func (s *Store) DeleteBackup(ctx context.Context, id string) error {
	return s.q.DeleteBackupRow(ctx, id)
}

// SetBackupPinned keeps serverID's backup id (at is when) or, with a nil at,
// unkeeps it (Keep, R-N4 B9). A backup that is not serverID's — gone, or
// another server's — is backup.ErrNotFound, and nothing changes.
func (s *Store) SetBackupPinned(ctx context.Context, serverID, id string, at *time.Time) error {
	n, err := s.q.SetBackupPinned(ctx, sqlc.SetBackupPinnedParams{PinnedAt: optTimestamptz(at), ID: id, ServerID: serverID})
	if err != nil {
		return err
	}
	if n == 0 {
		return backup.ErrNotFound
	}
	return nil
}

func toBackup(r sqlc.Backup) backup.Backup {
	b := backup.Backup{ID: r.ID, ServerID: r.ServerID, CreatedAt: r.CreatedAt.Time, SizeBytes: r.SizeBytes, Path: r.Path, Kind: r.Kind, Reason: r.Reason}
	if r.ExpiresAt.Valid {
		t := r.ExpiresAt.Time
		b.ExpiresAt = &t
	}
	if r.PinnedAt.Valid {
		t := r.PinnedAt.Time
		b.PinnedAt = &t
	}
	return b
}
