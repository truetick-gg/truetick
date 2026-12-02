package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// AdminAccount is the domain model for one row of the admin accounts overview.
type AdminAccount struct {
	ID            string
	Email         string
	BalanceMicros int64
	ServersCount  int64
	CreatedAt     time.Time
	EmailVerified bool
	FrozenAt      *time.Time // nil = not frozen
	FrozenReason  string     // admin-facing freeze reason; '' when not frozen
}

// CountUsers returns the total number of registered users.
func (s *Store) CountUsers(ctx context.Context) (int64, error) { return s.q.CountUsers(ctx) }

// CountUsersSince returns the number of users registered within the last N days.
func (s *Store) CountUsersSince(ctx context.Context, days int32) (int64, error) {
	return s.q.CountUsersSince(ctx, days)
}

// SumLedgerKindSince sums ledger amounts of the given kind within the last N days (µ$).
func (s *Store) SumLedgerKindSince(ctx context.Context, kind string, days int32) (int64, error) {
	return s.q.SumLedgerKindSince(ctx, sqlc.SumLedgerKindSinceParams{Kind: kind, Days: days})
}

// SumPaddleTopupsSince sums NET real Paddle money within the last N days (µ$):
// paddle-noted topups plus refunds (refunds are negative — no abs()). Unlike
// SumLedgerKindSince(ctx, "topup", days), this excludes promo/signup/referral
// credit that shares kind='topup' but is not real money (see
// AnalyticsRevenueByDay for the same classification rule).
func (s *Store) SumPaddleTopupsSince(ctx context.Context, days int32) (int64, error) {
	return s.q.SumPaddleTopupsSince(ctx, days)
}

// AdminListAccounts returns every account with its owner email, balance and server count.
func (s *Store) AdminListAccounts(ctx context.Context) ([]AdminAccount, error) {
	rows, err := s.q.AdminListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]AdminAccount, 0, len(rows))
	for _, r := range rows {
		acc := AdminAccount{
			ID: r.ID, Email: r.Email, BalanceMicros: r.BalanceMicros,
			ServersCount: r.ServersCount, CreatedAt: r.CreatedAt.Time,
			EmailVerified: r.EmailVerified, FrozenReason: r.FrozenReason,
		}
		if r.FrozenAt.Valid {
			t := r.FrozenAt.Time
			acc.FrozenAt = &t
		}
		out = append(out, acc)
	}
	return out, nil
}

// ListUserEmails returns a map of account_id -> user email.
func (s *Store) ListUserEmails(ctx context.Context) (map[string]string, error) {
	rows, err := s.q.ListUserEmails(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[string]string, len(rows))
	for _, r := range rows {
		m[r.AccountID] = r.Email
	}
	return m, nil
}

// AdjustWallet applies a signed admin credit/debit atomically with its ledger
// trail (kind admin_adjust). Negative balances are allowed — enforcement at <=0
// already stops servers; the admin sees the result immediately.
func (s *Store) AdjustWallet(ctx context.Context, accountID string, micros int64, note string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	w, err := q.CreditWallet(ctx, sqlc.CreditWalletParams{Amount: micros, AccountID: accountID})
	if err != nil {
		return 0, err
	}
	if err := q.AppendLedger(ctx, sqlc.AppendLedgerParams{
		AccountID: accountID,
		Amount:    micros,
		Kind:      "admin_adjust",
		ServerID:  pgtype.Text{},
		Note:      pgtype.Text{String: note, Valid: true},
	}); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return w.BalanceMicros, nil
}
