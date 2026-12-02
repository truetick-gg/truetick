package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

var (
	ErrPromoNotFound       = errors.New("promo code not found or expired")
	ErrPromoExhausted      = errors.New("promo code has no uses left")
	ErrPromoAlreadyUsed    = errors.New("promo code already used by this account")
	ErrPromoCodeExists     = errors.New("promo code already exists")
	ErrPromoHasRedemptions = errors.New("promo code has redemptions; disable it instead of deleting")
)

// PromoSummary is the domain model for a promo code with its redemption count.
type PromoSummary struct {
	Code         string
	AmountMicros int64
	Source       string
	MaxUses      int32
	Used         int64
	ExpiresAt    *time.Time
	CreatedAt    time.Time
	Disabled     bool
}

// RedeemPromo atomically redeems code for accountID (single-use per account, global
// max_uses cap, expiry), credits the wallet via the shared idempotent top-up path
// (eventID promo:<code>:<account>), and sets the account's referral source if empty.
func (s *Store) RedeemPromo(ctx context.Context, accountID, code string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	p, err := q.GetPromoForUpdate(ctx, code)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrPromoNotFound
		}
		return 0, err
	}
	used, err := q.CountPromoRedemptions(ctx, code)
	if err != nil {
		return 0, err
	}
	if used >= int64(p.MaxUses) {
		return 0, ErrPromoExhausted
	}
	n, err := q.InsertPromoRedemption(ctx, sqlc.InsertPromoRedemptionParams{Code: code, AccountID: accountID})
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, ErrPromoAlreadyUsed
	}
	credited, err := creditTopUpTx(ctx, q, "promo:"+code+":"+accountID, accountID, p.AmountMicros)
	if err != nil {
		return 0, err
	}
	if !credited {
		return 0, fmt.Errorf("promo %s/%s: top-up event already processed", code, accountID)
	}
	if err := q.SetReferralIfEmpty(ctx, sqlc.SetReferralIfEmptyParams{
		ID:             accountID,
		ReferralSource: pgtype.Text{String: p.Source, Valid: true},
	}); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return p.AmountMicros, nil
}

// CreatePromo inserts a new promo code. expiresAt nil = no expiry.
func (s *Store) CreatePromo(ctx context.Context, code string, amountMicros int64, source string, maxUses int32, expiresAt *time.Time) error {
	exp := pgtype.Timestamptz{}
	if expiresAt != nil {
		exp = pgtype.Timestamptz{Time: *expiresAt, Valid: true}
	}
	err := s.q.InsertPromo(ctx, sqlc.InsertPromoParams{
		Code: code, AmountMicros: amountMicros, Source: source, MaxUses: maxUses, ExpiresAt: exp,
	})
	if err != nil {
		// 23505 = unique_violation (duplicate code PK)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrPromoCodeExists
		}
		return err
	}
	return nil
}

// DisablePromo marks a code as disabled so it can no longer be redeemed, keeping
// the code and its redemption history intact. Idempotent: disabling an already-
// disabled code is a no-op success. An unknown code returns ErrPromoNotFound.
func (s *Store) DisablePromo(ctx context.Context, code string) error {
	n, err := s.q.DisablePromo(ctx, code)
	if err != nil {
		return err
	}
	if n == 0 {
		// No row updated: either the code doesn't exist, or it was already disabled.
		exists, err := s.q.PromoExists(ctx, code)
		if err != nil {
			return err
		}
		if !exists {
			return ErrPromoNotFound
		}
		// Already disabled — treat as success (idempotent).
	}
	return nil
}

// DeletePromo hard-deletes a promo code that has never been redeemed. A code that
// has redemptions is preserved (audit trail) and returns ErrPromoHasRedemptions —
// use DisablePromo for those. An unknown code returns ErrPromoNotFound. The delete
// is a single atomic statement, so a concurrent redemption cannot race it.
func (s *Store) DeletePromo(ctx context.Context, code string) error {
	n, err := s.q.DeletePromoIfUnused(ctx, code)
	if err != nil {
		return err
	}
	if n == 0 {
		exists, err := s.q.PromoExists(ctx, code)
		if err != nil {
			return err
		}
		if !exists {
			return ErrPromoNotFound
		}
		return ErrPromoHasRedemptions
	}
	return nil
}

// ListPromos returns all promo codes with their redemption counts, newest first.
func (s *Store) ListPromos(ctx context.Context) ([]PromoSummary, error) {
	rows, err := s.q.ListPromosWithUsage(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PromoSummary, 0, len(rows))
	for _, r := range rows {
		ps := PromoSummary{
			Code: r.Code, AmountMicros: r.AmountMicros, Source: r.Source,
			MaxUses: r.MaxUses, Used: r.Used, CreatedAt: r.CreatedAt.Time,
			Disabled: r.DisabledAt.Valid,
		}
		if r.ExpiresAt.Valid {
			t := r.ExpiresAt.Time
			ps.ExpiresAt = &t
		}
		out = append(out, ps)
	}
	return out, nil
}
