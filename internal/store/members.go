package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/store/sqlc"
)

// isNoRows reports whether err is a "no rows" sentinel from pgx.
func isNoRows(err error) bool {
	return errors.Is(err, pgx.ErrNoRows)
}

// Membership is one user's role in an account (ADR-0025 subusers).
type Membership struct {
	UserID    string
	Email     string
	Role      string // "owner" | "member"
	CreatedAt time.Time
}

// AccountMembership is one account a user belongs to (for the switcher).
type AccountMembership struct {
	AccountID string
	Name      string
	Role      string
}

// Invite is a pending/accepted membership invite.
type Invite struct {
	Token      string
	AccountID  string
	Email      string
	Role       string
	InvitedBy  string
	CreatedAt  time.Time
	AcceptedAt *time.Time
	// ScopedServerIDs is the snapshot of the server scope chosen at invite time;
	// empty for whole-account invites (roles owner/member).
	ScopedServerIDs []string
}

// AddMember inserts or updates a membership row (idempotent on role).
func (s *Store) AddMember(ctx context.Context, accountID, userID, role string) error {
	return s.q.AddMember(ctx, sqlc.AddMemberParams{AccountID: accountID, UserID: userID, Role: role})
}

// Membership returns the caller's role in an account, or ("", nil) if not a member.
func (s *Store) Membership(ctx context.Context, accountID, userID string) (string, error) {
	role, err := s.q.GetMembership(ctx, sqlc.GetMembershipParams{AccountID: accountID, UserID: userID})
	if err != nil {
		if isNoRows(err) {
			return "", nil
		}
		return "", err
	}
	return role, nil
}

// ListMembers returns every member of an account.
func (s *Store) ListMembers(ctx context.Context, accountID string) ([]Membership, error) {
	rows, err := s.q.ListMembersByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]Membership, 0, len(rows))
	for _, r := range rows {
		out = append(out, Membership{UserID: r.UserID, Email: r.Email, Role: r.Role, CreatedAt: r.CreatedAt.Time})
	}
	return out, nil
}

// AccountsForUser returns every account the user is a member of (for the switcher).
func (s *Store) AccountsForUser(ctx context.Context, userID string) ([]AccountMembership, error) {
	rows, err := s.q.ListAccountsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]AccountMembership, 0, len(rows))
	for _, r := range rows {
		out = append(out, AccountMembership{AccountID: r.AccountID, Name: r.Name, Role: r.Role})
	}
	return out, nil
}

// RemoveMember deletes a membership and returns the role it had, or ("", nil)
// when there was no such membership (nothing deleted).
func (s *Store) RemoveMember(ctx context.Context, accountID, userID string) (string, error) {
	role, err := s.q.RemoveMember(ctx, sqlc.RemoveMemberParams{AccountID: accountID, UserID: userID})
	if isNoRows(err) {
		return "", nil
	}
	return role, err
}

// SetMemberRole changes a member's role and returns the role it replaced, or
// ("", nil) when the user is not a member (nothing updated).
func (s *Store) SetMemberRole(ctx context.Context, accountID, userID, role string) (string, error) {
	old, err := s.q.SetMemberRole(ctx, sqlc.SetMemberRoleParams{AccountID: accountID, UserID: userID, Role: role})
	if isNoRows(err) {
		return "", nil
	}
	return old, err
}

// CountOwners returns how many owners an account has (guard last-owner removal).
func (s *Store) CountOwners(ctx context.Context, accountID string) (int64, error) {
	return s.q.CountOwners(ctx, accountID)
}

// CountMembers returns the member count (anti-abuse cap).
func (s *Store) CountMembers(ctx context.Context, accountID string) (int64, error) {
	return s.q.CountMembersByAccount(ctx, accountID)
}

// CreateInvite stores a pending invite. scopedServerIDs is the snapshot of
// the server scope chosen at invite time; pass nil for whole-account invites
// (roles owner/member) — ADR-0077. A nil slice is normalized to empty here:
// pgx encodes a nil []string as SQL NULL for a TEXT[] parameter, which the
// scoped_server_ids NOT NULL column rejects (its DEFAULT '{}' only applies
// when the column is omitted from the INSERT, not when NULL is passed).
func (s *Store) CreateInvite(ctx context.Context, token, accountID, email, role, invitedBy string, scopedServerIDs []string) error {
	if scopedServerIDs == nil {
		scopedServerIDs = []string{}
	}
	return s.q.InsertInvite(ctx, sqlc.InsertInviteParams{
		Token: token, AccountID: accountID, Email: email, Role: role, InvitedBy: invitedBy,
		ScopedServerIds: scopedServerIDs,
	})
}

// GetInvite fetches an invite by token, or (nil, nil) if absent.
func (s *Store) GetInvite(ctx context.Context, token string) (*Invite, error) {
	r, err := s.q.GetInvite(ctx, token)
	if err != nil {
		if isNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	scoped := r.ScopedServerIds
	if scoped == nil {
		scoped = []string{}
	}
	inv := &Invite{
		Token: r.Token, AccountID: r.AccountID, Email: r.Email, Role: r.Role,
		InvitedBy: r.InvitedBy, CreatedAt: r.CreatedAt.Time, ScopedServerIDs: scoped,
	}
	if r.AcceptedAt.Valid {
		t := r.AcceptedAt.Time
		inv.AcceptedAt = &t
	}
	return inv, nil
}

// ListInvites returns pending (unaccepted) invites for an account.
func (s *Store) ListInvites(ctx context.Context, accountID string) ([]Invite, error) {
	rows, err := s.q.ListInvitesByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]Invite, 0, len(rows))
	for _, r := range rows {
		scoped := r.ScopedServerIds
		if scoped == nil {
			scoped = []string{}
		}
		inv := Invite{Token: r.Token, AccountID: accountID, Email: r.Email, Role: r.Role, CreatedAt: r.CreatedAt.Time, ScopedServerIDs: scoped}
		if r.AcceptedAt.Valid {
			t := r.AcceptedAt.Time
			inv.AcceptedAt = &t
		}
		out = append(out, inv)
	}
	return out, nil
}

// MarkInviteAccepted flips accepted_at (one-time; no-op if already accepted).
func (s *Store) MarkInviteAccepted(ctx context.Context, token string) error {
	return s.q.MarkInviteAccepted(ctx, token)
}

// RevokeInvite deletes an invite.
func (s *Store) RevokeInvite(ctx context.Context, token string) error {
	return s.q.RevokeInvite(ctx, token)
}

// GetUserByID returns a user by their id (Phase 2 resolves the acting user).
// Returns a zero User (ID == "") when the id is not found, mirroring the
// nil/empty-string convention used by Membership and GetInvite.
func (s *Store) GetUserByID(ctx context.Context, id string) (User, error) {
	r, err := s.q.GetUserByID(ctx, id)
	if err != nil {
		if isNoRows(err) {
			return User{}, nil
		}
		return User{}, err
	}
	return User{ID: r.ID, Email: r.Email, PasswordHash: r.PasswordHash, AccountID: r.AccountID, Role: r.Role, EmailVerified: r.EmailVerified}, nil
}

// UserSecurity returns a user's role + session epoch keyed by user_id.
// UserEmailVerified reports the user's own live email_verified flag.
func (s *Store) UserEmailVerified(ctx context.Context, userID string) (bool, error) {
	return s.q.UserEmailVerified(ctx, userID)
}

func (s *Store) UserSecurity(ctx context.Context, userID string) (role string, epoch int64, err error) {
	r, err := s.q.UserSecurity(ctx, userID)
	if err != nil {
		return "", 0, err
	}
	return r.Role, r.SessionEpoch, nil
}
