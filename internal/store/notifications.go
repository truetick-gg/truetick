package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// Notification is one outbox row to be delivered to a linked Discord user.
type Notification struct {
	ID        int64
	AccountID string
	Kind      string            // server_woke | server_slept | low_balance
	ServerID  string            // "" = account-level
	Payload   map[string]string // hostname, balanceUsd, etc.
	DedupKey  string            // "" = no dedup
}

// PendingNotification is a Notification joined with the linked Discord user id.
type PendingNotification struct {
	Notification
	DiscordUserID string
}

// InsertNotification appends an outbox row. A non-empty DedupKey makes the insert
// idempotent (ON CONFLICT DO NOTHING) — a second producer for the same key no-ops.
func (s *Store) InsertNotification(ctx context.Context, n Notification) error {
	payload := []byte("{}")
	if n.Payload != nil {
		b, err := json.Marshal(n.Payload)
		if err != nil {
			return err
		}
		payload = b
	}
	return s.q.InsertNotification(ctx, sqlc.InsertNotificationParams{
		AccountID: n.AccountID,
		Kind:      n.Kind,
		ServerID:  textOrNull(n.ServerID),
		Payload:   payload,
		DedupKey:  textOrNull(n.DedupKey),
	})
}

// ListPendingNotifications returns undelivered rows for LINKED accounts only
// (rows for unlinked accounts stay pending and are pruned by age).
func (s *Store) ListPendingNotifications(ctx context.Context, limit int32) ([]PendingNotification, error) {
	rows, err := s.q.ListPendingNotifications(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]PendingNotification, 0, len(rows))
	for _, r := range rows {
		p := map[string]string{}
		_ = json.Unmarshal(r.Payload, &p)
		out = append(out, PendingNotification{
			Notification: Notification{
				ID: r.ID, AccountID: r.AccountID, Kind: r.Kind,
				ServerID: r.ServerID, Payload: p,
			},
			DiscordUserID: r.DiscordUserID,
		})
	}
	return out, nil
}

// PendingDelivery is an undelivered notification joined to the account's
// email (always present) and its Discord link, if any (DiscordUserID == ""
// when unlinked). Unlike PendingNotification (Discord-only, linked accounts),
// this covers ALL pending rows so a caller can route each one to Discord
// and/or email as appropriate.
type PendingDelivery struct {
	ID            int64
	AccountID     string
	Kind          string
	ServerID      string
	Payload       map[string]string
	Email         string
	DiscordUserID string
}

// ListPendingDeliveries returns ALL undelivered rows (linked or not), joined
// to the account's email and left-joined to the Discord link.
func (s *Store) ListPendingDeliveries(ctx context.Context, limit int32) ([]PendingDelivery, error) {
	rows, err := s.q.ListPendingDeliveries(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]PendingDelivery, 0, len(rows))
	for _, r := range rows {
		p := map[string]string{}
		_ = json.Unmarshal(r.Payload, &p)
		out = append(out, PendingDelivery{
			ID:            r.ID,
			AccountID:     r.AccountID,
			Kind:          r.Kind,
			ServerID:      r.ServerID,
			Payload:       p,
			Email:         r.Email,
			DiscordUserID: r.DiscordUserID,
		})
	}
	return out, nil
}

// MarkNotificationsDelivered stamps delivered_at on the given ids.
func (s *Store) MarkNotificationsDelivered(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	return s.q.MarkNotificationsDelivered(ctx, ids)
}

// NoticeRecipient is a user a notice goes to, with the account the outbox row
// names (the user's own).
type NoticeRecipient struct {
	UserID, Email, AccountID string
}

// ListVerifiedServerOwnersForNotice returns every user with a verified email
// whose own account has a server, with that account — the Terms §8 notice's
// recipients (announce-terms).
func (s *Store) ListVerifiedServerOwnersForNotice(ctx context.Context) ([]NoticeRecipient, error) {
	rows, err := s.q.ListVerifiedServerOwnersForNotice(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]NoticeRecipient, 0, len(rows))
	for _, r := range rows {
		out = append(out, NoticeRecipient{UserID: r.ID, Email: r.Email, AccountID: r.AccountID})
	}
	return out, nil
}

// NotificationDedupKeysWithPrefix returns the dedup keys of outbox rows that
// start with prefix — which users a notice was already queued for.
func (s *Store) NotificationDedupKeysWithPrefix(ctx context.Context, prefix string) (map[string]bool, error) {
	keys, err := s.q.ListNotificationDedupKeysWithPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out, nil
}

// DeleteOldNotifications prunes rows older than the given number of days
// (delivered or not) so unlinked-account rows don't accumulate forever.
func (s *Store) DeleteOldNotifications(ctx context.Context, days int32) error {
	return s.q.DeleteOldNotifications(ctx, days)
}

// textOrNull maps "" to a NULL pgtype.Text, else a valid one.
func textOrNull(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

// ListVerifiedUsersForNotice returns the users with these ids that have a
// verified email, with their account (announce-reopen: the shutdown notice's
// recipients, servers or not).
func (s *Store) ListVerifiedUsersForNotice(ctx context.Context, ids []string) ([]NoticeRecipient, error) {
	rows, err := s.q.ListVerifiedUsersForNotice(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]NoticeRecipient, 0, len(rows))
	for _, r := range rows {
		out = append(out, NoticeRecipient{UserID: r.ID, Email: r.Email, AccountID: r.AccountID})
	}
	return out, nil
}

// CountServersByPlan returns how many servers are on plan.
func (s *Store) CountServersByPlan(ctx context.Context, plan string) (int64, error) {
	return s.q.CountServersByPlan(ctx, plan)
}
