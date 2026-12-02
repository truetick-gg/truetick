package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"mchost/internal/store/sqlc"
)

// ErrDuplicateContribURL is returned when the normalized URL was already
// submitted — by ANY account. The index is global on purpose.
var ErrDuplicateContribURL = errors.New("contribution url already submitted")

type Contribution struct {
	ID           string
	AccountID    string
	Kind         string
	URL          string
	URLNorm      string
	Note         string
	Status       string
	RewardMicros int64
	RejectReason string
	ReviewedBy   string
	ReviewedAt   time.Time
	CreatedAt    time.Time
}

func newContributionID() string { return "ctr_" + randID() }

func toContribution(r sqlc.Contribution) Contribution {
	c := Contribution{
		ID: r.ID, AccountID: r.AccountID, Kind: r.Kind, URL: r.Url, URLNorm: r.UrlNorm,
		Note: r.Note, Status: r.Status, RewardMicros: r.RewardMicros,
	}
	if r.RejectReason.Valid {
		c.RejectReason = r.RejectReason.String
	}
	if r.ReviewedBy.Valid {
		c.ReviewedBy = r.ReviewedBy.String
	}
	if r.ReviewedAt.Valid {
		c.ReviewedAt = r.ReviewedAt.Time
	}
	if r.CreatedAt.Valid {
		c.CreatedAt = r.CreatedAt.Time
	}
	return c
}

func (s *Store) CreateContribution(ctx context.Context, c Contribution) (Contribution, error) {
	if c.ID == "" {
		c.ID = newContributionID()
	}
	row, err := s.q.InsertContribution(ctx, sqlc.InsertContributionParams{
		ID: c.ID, AccountID: c.AccountID, Kind: c.Kind, Url: c.URL, UrlNorm: c.URLNorm,
		Note: c.Note, RewardMicros: c.RewardMicros,
	})
	if err != nil {
		// Name the constraint: this table carries two UNIQUE guards, and a
		// primary-key collision must not be reported to the user as "you already
		// submitted this link".
		if isUniqueViolationOn(err, "contributions_url_norm_idx") {
			return Contribution{}, ErrDuplicateContribURL
		}
		return Contribution{}, err
	}
	return toContribution(row), nil
}

func (s *Store) ListContributionsByAccount(ctx context.Context, accountID string, limit int32) ([]Contribution, error) {
	rows, err := s.q.ListContributionsByAccount(ctx, sqlc.ListContributionsByAccountParams{AccountID: accountID, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]Contribution, 0, len(rows))
	for _, r := range rows {
		out = append(out, toContribution(r))
	}
	return out, nil
}

func (s *Store) ListPendingContributions(ctx context.Context, limit int32) ([]Contribution, error) {
	rows, err := s.q.ListPendingContributions(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Contribution, 0, len(rows))
	for _, r := range rows {
		out = append(out, toContribution(r))
	}
	return out, nil
}

// ContributionMonthTotals returns (this account's, the whole program's)
// committed micros for the current UTC month — pending rows included.
//
// An EMPTY accountID is the admin queue's "program total only" read
// (internal/api/contribution_admin.go). No account owns the empty id, so the
// per-account sum is a guaranteed zero — skipped rather than spent as a query
// on every load of the review queue.
func (s *Store) ContributionMonthTotals(ctx context.Context, accountID string) (int64, int64, error) {
	var acc int64
	if accountID != "" {
		var err error
		acc, err = s.q.SumContributionMicrosByAccountThisMonth(ctx, accountID)
		if err != nil {
			return 0, 0, err
		}
	}
	prog, err := s.q.SumContributionMicrosThisMonth(ctx)
	if err != nil {
		return 0, 0, err
	}
	return acc, prog, nil
}

func (s *Store) CountContributionsThisMonth(ctx context.Context, accountID string) (int64, error) {
	return s.q.CountContributionsThisMonth(ctx, accountID)
}

func (s *Store) GetContribution(ctx context.Context, id string) (Contribution, error) {
	row, err := s.q.GetContribution(ctx, id)
	if err != nil {
		return Contribution{}, err
	}
	return toContribution(row), nil
}

// ApproveContributionAndCredit flips pending -> approved and credits the wallet
// in ONE transaction. Two guards make a double approve harmless: the UPDATE is
// keyed on status='pending' (second call touches 0 rows), and the ledger event
// id "contribution:<id>" is deduped by creditLedgerTx. Returns false when the
// row was not pending — that is a no-op, not an error.
func (s *Store) ApproveContributionAndCredit(ctx context.Context, id string, rewardMicros int64, reviewedBy string) (bool, error) {
	if rewardMicros <= 0 {
		return false, errors.New("reward must be > 0")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	row, err := q.GetContribution(ctx, id)
	if err != nil {
		return false, err
	}
	n, err := q.ApproveContribution(ctx, sqlc.ApproveContributionParams{
		ID: id, RewardMicros: rewardMicros,
		ReviewedBy: pgtype.Text{String: reviewedBy, Valid: reviewedBy != ""},
	})
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil // already reviewed
	}
	credited, err := creditLedgerTx(ctx, q, "contribution:"+id, row.AccountID, rewardMicros, "contribution_reward", row.Kind+" "+row.UrlNorm)
	if err != nil {
		return false, err
	}
	if !credited {
		// The ledger event id already exists, so this contribution was paid once
		// before and something reset it to pending. Crediting again would double
		// pay; committing the status flip would mark it approved with no money
		// moved. Roll back and say so out loud — a money mover must never report
		// a payout it did not make.
		return false, fmt.Errorf("contribution %s: ledger event already recorded, refusing to re-approve", id)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) RejectContribution(ctx context.Context, id, reason, reviewedBy string) (bool, error) {
	n, err := s.q.RejectContribution(ctx, sqlc.RejectContributionParams{
		ID:           id,
		RejectReason: pgtype.Text{String: reason, Valid: reason != ""},
		ReviewedBy:   pgtype.Text{String: reviewedBy, Valid: reviewedBy != ""},
	})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}
