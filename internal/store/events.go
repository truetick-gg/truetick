package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"mchost/internal/store/sqlc"
)

// ServerEvent is one forensic timeline row (admin-only surface). Recorded
// best-effort at control-node choke points; history survives server deletion
// (no FK by design).
type ServerEvent struct {
	ID        string
	ServerID  string
	AccountID string
	Kind      string
	Detail    string
	Region    string
	CreatedAt time.Time
}

func newEventID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "evt_" + hex.EncodeToString(b)
}

// RecordServerEvent inserts one event; generates the ID when empty. Callers
// treat failures as best-effort (log and continue) — never block lifecycle.
func (s *Store) RecordServerEvent(ctx context.Context, e ServerEvent) error {
	if e.ID == "" {
		e.ID = newEventID()
	}
	return s.q.InsertServerEvent(ctx, sqlc.InsertServerEventParams{
		ID:        e.ID,
		ServerID:  e.ServerID,
		AccountID: e.AccountID,
		Kind:      e.Kind,
		Detail:    e.Detail,
		Region:    e.Region,
	})
}

// ListServerEvents returns forensic events for a server, newest-first, up to
// limit rows.
func (s *Store) ListServerEvents(ctx context.Context, serverID string, limit int) ([]ServerEvent, error) {
	rows, err := s.q.ListServerEvents(ctx, sqlc.ListServerEventsParams{ServerID: serverID, Limit: int32(limit)})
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

// PruneServerEvents deletes events older than the given number of days and
// returns how many rows were removed.
func (s *Store) PruneServerEvents(ctx context.Context, days int) (int64, error) {
	return s.q.PruneServerEvents(ctx, int32(days))
}
