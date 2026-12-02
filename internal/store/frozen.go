package store

import (
	"context"

	"mchost/internal/store/sqlc"
)

// SetAccountFrozen freezes (with reason) or unfreezes an account. Enforcement
// lives at the control-side start gates (lifecycle admit, AuthorizeWake,
// CreateServer) — this is just the flag; login/topup/delete stay allowed.
func (s *Store) SetAccountFrozen(ctx context.Context, accountID, reason string, frozen bool) error {
	return s.q.SetAccountFrozen(ctx, sqlc.SetAccountFrozenParams{ID: accountID, Frozen: frozen, Reason: reason})
}

// AccountFrozen reports whether the account is frozen and the admin-facing reason.
func (s *Store) AccountFrozen(ctx context.Context, accountID string) (bool, string, error) {
	r, err := s.q.AccountFrozen(ctx, accountID)
	if err != nil {
		return false, "", err
	}
	return r.FrozenAt.Valid, r.FrozenReason, nil
}
