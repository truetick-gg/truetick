package store

import (
	"context"

	"mchost/internal/store/sqlc"
)

// ServerMemberExists reports whether userID has been granted access to this
// specific server. This is the ACL half of the "limited" role: the membership
// row says WHICH account, this says WHICH servers inside it (ADR-0077).
func (s *Store) ServerMemberExists(ctx context.Context, serverID, userID string) (bool, error) {
	return s.q.ServerMemberExists(ctx, sqlc.ServerMemberExistsParams{ServerID: serverID, UserID: userID})
}

// ListServerIDsForMember returns the server ids a user is scoped to inside one
// account (empty slice = access to nothing, a valid state).
func (s *Store) ListServerIDsForMember(ctx context.Context, accountID, userID string) ([]string, error) {
	ids, err := s.q.ListServerIDsForMember(ctx, sqlc.ListServerIDsForMemberParams{AccountID: accountID, UserID: userID})
	if err != nil {
		return nil, err
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, nil
}

// ServerScopesByAccount returns userID -> serverIDs for the whole account, for
// the owner's "who can reach what" matrix. One query, not one per member.
func (s *Store) ServerScopesByAccount(ctx context.Context, accountID string) (map[string][]string, error) {
	rows, err := s.q.ListServerScopesByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(rows))
	for _, r := range rows {
		out[r.UserID] = append(out[r.UserID], r.ServerID)
	}
	return out, nil
}

// ReplaceServerMembers sets the FULL scope of one user inside one account:
// whatever was granted before and is not in serverIDs is revoked. Atomic —
// a half-applied ACL would either leak a server or lock someone out of one.
// Callers must have already verified every id belongs to accountID (the
// cross-table invariant is enforced in the API layer, not by a CHECK).
func (s *Store) ReplaceServerMembers(ctx context.Context, accountID, userID string, serverIDs []string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	if err := q.DeleteServerMembersForUser(ctx, sqlc.DeleteServerMembersForUserParams{AccountID: accountID, UserID: userID}); err != nil {
		return err
	}
	for _, id := range serverIDs {
		if err := q.AddServerMember(ctx, sqlc.AddServerMemberParams{ServerID: id, AccountID: accountID, UserID: userID}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ClearServerMembers drops every scope row of one user in one account. Called
// when the member is removed or their role changes away from "limited".
func (s *Store) ClearServerMembers(ctx context.Context, accountID, userID string) error {
	return s.q.DeleteServerMembersForUser(ctx, sqlc.DeleteServerMembersForUserParams{AccountID: accountID, UserID: userID})
}
