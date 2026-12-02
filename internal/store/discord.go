package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// ErrInvalidLinkCode is returned when a link code is unknown, expired or used.
var ErrInvalidLinkCode = errors.New("invalid or expired link code")

// ErrAccountLinkedElsewhere is returned when redeeming would bind an account
// that is already linked to a different Discord user (UNIQUE on account_id).
var ErrAccountLinkedElsewhere = errors.New("account already linked to another Discord user")

// DiscordLink is the domain model for a Discord<->account binding.
type DiscordLink struct {
	DiscordUserID string
	AccountID     string
	CreatedAt     time.Time
}

// pgTimestamptz wraps a time.Time as a valid pgtype.Timestamptz.
func pgTimestamptz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// CreateDiscordLinkCode stores a one-time link code for the account.
func (s *Store) CreateDiscordLinkCode(ctx context.Context, code, accountID string, expiresAt time.Time) error {
	return s.q.CreateDiscordLinkCode(ctx, sqlc.CreateDiscordLinkCodeParams{
		Code: code, AccountID: accountID, ExpiresAt: pgTimestamptz(expiresAt),
	})
}

// RedeemDiscordLinkCode validates+consumes a code and binds discordUserID to the
// code's account, returning the account id. ErrInvalidLinkCode for a bad/used/
// expired code; ErrAccountLinkedElsewhere when the account is taken.
func (s *Store) RedeemDiscordLinkCode(ctx context.Context, discordUserID, code string) (string, error) {
	acc, err := s.q.RedeemDiscordLinkCode(ctx, sqlc.RedeemDiscordLinkCodeParams{
		Code: code, DiscordUserID: discordUserID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidLinkCode
	}
	if isUniqueViolation(err) {
		return "", ErrAccountLinkedElsewhere
	}
	if err != nil {
		return "", err
	}
	return acc, nil
}

// ResolveDiscordAccount returns the account bound to discordUserID (pgx.ErrNoRows
// if not linked — callers map that to a "please link" response).
func (s *Store) ResolveDiscordAccount(ctx context.Context, discordUserID string) (string, error) {
	return s.q.ResolveDiscordAccount(ctx, discordUserID)
}

// GetDiscordLinkByAccount returns the link for an account (for the panel's status).
func (s *Store) GetDiscordLinkByAccount(ctx context.Context, accountID string) (DiscordLink, error) {
	r, err := s.q.GetDiscordLinkByAccount(ctx, accountID)
	if err != nil {
		return DiscordLink{}, err
	}
	return DiscordLink{DiscordUserID: r.DiscordUserID, AccountID: accountID, CreatedAt: r.CreatedAt.Time}, nil
}

// DeleteDiscordLink removes the account's Discord binding; returns rows deleted.
func (s *Store) DeleteDiscordLink(ctx context.Context, accountID string) (int64, error) {
	return s.q.DeleteDiscordLink(ctx, accountID)
}

// DeleteExpiredLinkCodes prunes expired, never-redeemed codes.
func (s *Store) DeleteExpiredLinkCodes(ctx context.Context) error {
	return s.q.DeleteExpiredLinkCodes(ctx)
}
