package store

import (
	"context"

	"mchost/internal/store/sqlc"
)

// SpendCap returns the account's monthly metered-spend ceiling in µ$ (0 = disabled).
func (s *Store) SpendCap(ctx context.Context, accountID string) (int64, error) {
	return s.q.SpendCap(ctx, accountID)
}

// SetSpendCap sets the ceiling (0 disables). Validation lives at the API layer.
func (s *Store) SetSpendCap(ctx context.Context, accountID string, capMicros int64) error {
	return s.q.SetSpendCap(ctx, sqlc.SetSpendCapParams{ID: accountID, SpendCapMicros: capMicros})
}

// MonthSpend is the account's metered accrual spend since the start of the
// current UTC calendar month, as a POSITIVE µ$ figure. Flat charges (kind='flat')
// are excluded — the cap covers metered spend only (spec §1.3/§7).
func (s *Store) MonthSpend(ctx context.Context, accountID string) (int64, error) {
	return s.q.MonthSpend(ctx, accountID)
}
