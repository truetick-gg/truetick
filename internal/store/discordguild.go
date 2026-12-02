package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/store/sqlc"
)

// ErrGuildBindingStale means the bound server changed owner since /setup.
var ErrGuildBindingStale = errors.New("guild binding stale: server changed owner")

// GuildBinding links a Discord guild to one of an account's servers (the
// /setup target): chat-bridge channel, whitelist-sync roles, and a broken
// flag set when the bridge can no longer reach the server (e.g. ownership
// changed underneath it — see ErrGuildBindingStale).
type GuildBinding struct {
	ServerID, GuildID, AccountID, BridgeChannelID, CreatedBy, Hostname string
	WhitelistRoleIDs                                                   []string
	Broken                                                             bool
}

// UpsertGuildBinding creates or replaces the binding for b.ServerID. A
// re-upsert (e.g. re-running /setup) fully repairs a stale binding: it
// re-stamps account_id (ownership may have changed since the original
// setup) and clears any broken_at flag left over from a prior break.
func (s *Store) UpsertGuildBinding(ctx context.Context, b GuildBinding) error {
	roles, err := json.Marshal(b.WhitelistRoleIDs)
	if err != nil {
		return err
	}
	return s.q.UpsertGuildBinding(ctx, sqlc.UpsertGuildBindingParams{
		ServerID:         b.ServerID,
		GuildID:          b.GuildID,
		AccountID:        b.AccountID,
		BridgeChannelID:  b.BridgeChannelID,
		WhitelistRoleIds: roles,
		CreatedBy:        b.CreatedBy,
	})
}

// GetGuildBinding returns the binding for serverID. Returns pgx.ErrNoRows
// when no binding exists, and ErrGuildBindingStale (alongside the binding
// data) when the server's current owner no longer matches the binding's
// account — the server changed hands since /setup ran.
func (s *Store) GetGuildBinding(ctx context.Context, serverID string) (GuildBinding, error) {
	r, err := s.q.GetGuildBinding(ctx, serverID)
	if err != nil {
		return GuildBinding{}, err
	}
	return guildBindingFromRow(r.ServerID, r.GuildID, r.AccountID, r.BridgeChannelID,
		r.WhitelistRoleIds, r.CreatedBy, r.Broken, r.Hostname, r.OwnerAccountID)
}

// ListGuildBindings returns every binding for a guild, ordered by hostname.
// Stale bindings (server owner changed since /setup) are filtered out at the
// query level; GetGuildBinding still surfaces them with ErrGuildBindingStale.
func (s *Store) ListGuildBindings(ctx context.Context, guildID string) ([]GuildBinding, error) {
	rows, err := s.q.ListGuildBindings(ctx, guildID)
	if err != nil {
		return nil, err
	}
	out := make([]GuildBinding, 0, len(rows))
	for _, r := range rows {
		b, err := guildBindingFromRow(r.ServerID, r.GuildID, r.AccountID, r.BridgeChannelID,
			r.WhitelistRoleIds, r.CreatedBy, r.Broken, r.Hostname, r.OwnerAccountID)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// ListBridgeBindings returns every non-broken binding that has a chat-bridge
// channel configured (the set the bridge manager keeps a follower running
// for). Stale bindings are filtered out at the query level: the bridge must
// never run a follower for a server that changed hands.
func (s *Store) ListBridgeBindings(ctx context.Context) ([]GuildBinding, error) {
	rows, err := s.q.ListBridgeBindings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]GuildBinding, 0, len(rows))
	for _, r := range rows {
		b, err := guildBindingFromRow(r.ServerID, r.GuildID, r.AccountID, r.BridgeChannelID,
			r.WhitelistRoleIds, r.CreatedBy, r.Broken, r.Hostname, r.OwnerAccountID)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// DeleteGuildBinding removes the binding for serverID, guarded by accountID
// (account-scoping: a caller can only delete a binding it owns). Returns the
// number of rows deleted (0 or 1).
func (s *Store) DeleteGuildBinding(ctx context.Context, serverID, accountID string) (int64, error) {
	return s.q.DeleteGuildBinding(ctx, sqlc.DeleteGuildBindingParams{
		ServerID: serverID, AccountID: accountID,
	})
}

// MarkGuildBindingBroken stamps broken_at on the binding for serverID.
func (s *Store) MarkGuildBindingBroken(ctx context.Context, serverID string) error {
	return s.q.MarkGuildBindingBroken(ctx, serverID)
}

// CreateGuildLinkCode stores a one-time code (minted by /setup) that, once
// redeemed, binds a guild to serverID under accountID.
func (s *Store) CreateGuildLinkCode(ctx context.Context, code, serverID, accountID string, expires time.Time) error {
	return s.q.CreateGuildLinkCode(ctx, sqlc.CreateGuildLinkCodeParams{
		Code: code, ServerID: serverID, AccountID: accountID,
		ExpiresAt: pgTimestamptz(expires),
	})
}

// RedeemGuildLinkCode validates+consumes code, returning the server/account
// pair it was minted for. ErrInvalidLinkCode for an unknown, expired, or
// already-used code.
func (s *Store) RedeemGuildLinkCode(ctx context.Context, code string) (serverID, accountID string, err error) {
	r, err := s.q.RedeemGuildLinkCode(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrInvalidLinkCode
	}
	if err != nil {
		return "", "", err
	}
	return r.ServerID, r.AccountID, nil
}

// guildBindingFromRow assembles a GuildBinding from the shared row shape
// returned by GetGuildBinding/ListGuildBindings/ListBridgeBindings, unmarshals
// the whitelist role ids, and returns ErrGuildBindingStale (alongside the
// otherwise-populated binding) when the server's current owner no longer
// matches the binding's account.
func guildBindingFromRow(serverID, guildID, accountID, channel string, roles []byte,
	createdBy string, broken bool, hostname, owner string) (GuildBinding, error) {
	var r []string
	if err := json.Unmarshal(roles, &r); err != nil {
		return GuildBinding{}, err
	}
	b := GuildBinding{ServerID: serverID, GuildID: guildID, AccountID: accountID,
		BridgeChannelID: channel, WhitelistRoleIDs: r, CreatedBy: createdBy,
		Broken: broken, Hostname: hostname}
	if owner != accountID {
		return b, ErrGuildBindingStale
	}
	return b, nil
}
