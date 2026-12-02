package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"mchost/internal/store/sqlc"
)

// ActionNetworkDetachOnMove is recorded whenever a node move detaches a
// server from its network because the move cannot carry membership along:
// the network's proxy is node-local and the (node_id, network_port) unique
// index (task 11) means a still-attached member's port can collide with a
// backend that already exists on the target node (task 14, ADR-0050). Two
// independent call sites write this exact action — cmd/controlplane's
// servermove.Deps.DetachNetworkMember binding (admin MigrateServer path) and
// its fleetStoreAdapter.DetachNetworkMember binding (autoscaler node-drain
// path) — and internal/api's ownerAuditDetails keys its owner-facing
// redaction off this same constant, so all three must agree on the literal
// string. Exported from here, the one package every one of those imports
// anyway, instead of letting it drift as a copy-pasted literal in each.
const ActionNetworkDetachOnMove = "network.detach_on_move"

// AuditEntry is a single server audit log record.
type AuditEntry struct {
	ID        string
	ServerID  string
	AccountID string
	UserID    string
	Action    string
	Detail    string
	// ActorKind is who pressed the button: "user" (a person in the panel —
	// the default, also for an empty value) or "assistant" (the AI assistant
	// acting for UserID, ADR-0099). UserID is the person either way.
	ActorKind string
	CreatedAt time.Time
}

func newAuditID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// InsertAudit persists an audit log entry, generating the ID when the caller
// left it empty (mirrors RecordServerEvent's ID-autogen). internal/api's own
// recordAuditFor always supplies one already (its newAuditID predates this
// one); this fallback exists for callers outside internal/api — cmd/
// controlplane's node-move bindings (task 14) have no access to that
// unexported helper and have no reason to duplicate it.
func (s *Store) InsertAudit(ctx context.Context, e AuditEntry) error {
	if e.ID == "" {
		e.ID = newAuditID()
	}
	if e.ActorKind == "" {
		e.ActorKind = "user"
	}
	return s.q.InsertAudit(ctx, sqlc.InsertAuditParams{
		ID:        e.ID,
		ServerID:  e.ServerID,
		AccountID: e.AccountID,
		UserID:    e.UserID,
		Action:    e.Action,
		Detail:    e.Detail,
		ActorKind: e.ActorKind,
	})
}

// ListAudit returns audit entries for a server, newest-first, up to limit rows.
func (s *Store) ListAudit(ctx context.Context, serverID string, limit int) ([]AuditEntry, error) {
	rows, err := s.q.ListAudit(ctx, sqlc.ListAuditParams{
		ServerID: serverID,
		Lim:      int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]AuditEntry, len(rows))
	for i, r := range rows {
		out[i] = toAudit(r)
	}
	return out, nil
}

// ListAuditSince is ListAudit for rows written for accountID at or after
// since — the owner's view, bounded to the server that now holds the id (pass
// its AccountID and CreatedAt). A deleted server's rows outlive it, its name is
// free for anyone the moment it is gone, and a server moved to another account
// keeps the rows written while it was the other's.
func (s *Store) ListAuditSince(ctx context.Context, serverID, accountID string, since time.Time, limit int) ([]AuditEntry, error) {
	rows, err := s.q.ListAuditSince(ctx, sqlc.ListAuditSinceParams{
		ServerID:  serverID,
		AccountID: accountID,
		Since:     pgTimestamptz(since),
		Lim:       int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]AuditEntry, len(rows))
	for i, r := range rows {
		out[i] = toAudit(r)
	}
	return out, nil
}

func toAudit(r sqlc.ServerAudit) AuditEntry {
	return AuditEntry{
		ID:        r.ID,
		ServerID:  r.ServerID,
		AccountID: r.AccountID,
		UserID:    r.UserID,
		Action:    r.Action,
		Detail:    r.Detail,
		ActorKind: r.ActorKind,
		CreatedAt: r.CreatedAt.Time,
	}
}
