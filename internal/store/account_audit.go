package store

import (
	"context"
	"time"

	"mchost/internal/store/sqlc"
)

// AccountAuditEntry is one membership change on an account (migration 0086).
// ActorEmail/TargetEmail are filled on read only (joined from users).
type AccountAuditEntry struct {
	ID           string
	AccountID    string
	ActorUserID  string
	ActorEmail   string
	ActorKind    string
	Action       string
	TargetUserID string
	TargetEmail  string
	Detail       string
	CreatedAt    time.Time
}

// InsertAccountAudit writes one row. ActorKind defaults to "user".
func (s *Store) InsertAccountAudit(ctx context.Context, e AccountAuditEntry) error {
	kind := e.ActorKind
	if kind == "" {
		kind = "user"
	}
	return s.q.InsertAccountAudit(ctx, sqlc.InsertAccountAuditParams{
		ID:           e.ID,
		AccountID:    e.AccountID,
		ActorUserID:  e.ActorUserID,
		ActorKind:    kind,
		Action:       e.Action,
		TargetUserID: e.TargetUserID,
		Detail:       e.Detail,
	})
}

// ListAccountAudit returns the account's rows, newest first.
func (s *Store) ListAccountAudit(ctx context.Context, accountID string, limit int) ([]AccountAuditEntry, error) {
	rows, err := s.q.ListAccountAudit(ctx, sqlc.ListAccountAuditParams{AccountID: accountID, Limit: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]AccountAuditEntry, len(rows))
	for i, r := range rows {
		out[i] = AccountAuditEntry{
			ID:           r.ID,
			AccountID:    r.AccountID,
			ActorUserID:  r.ActorUserID,
			ActorEmail:   r.ActorEmail,
			ActorKind:    r.ActorKind,
			Action:       r.Action,
			TargetUserID: r.TargetUserID,
			TargetEmail:  r.TargetEmail,
			Detail:       r.Detail,
			CreatedAt:    r.CreatedAt.Time,
		}
	}
	return out, nil
}
