package store

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"mchost/internal/store/sqlc"
)

// referralAlphabet omits look-alikes (0/O/1/I/L).
const referralAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

func newReferralCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 8)
	for i, x := range b {
		out[i] = referralAlphabet[int(x)%len(referralAlphabet)]
	}
	return string(out), nil
}

// EnsureReferralCode returns the account's stable referral code, generating and
// persisting one on first use. Retries on the (rare) UNIQUE collision.
func (s *Store) EnsureReferralCode(ctx context.Context, accountID string) (string, error) {
	existing, err := s.q.GetReferralCode(ctx, accountID)
	if err != nil {
		return "", err
	}
	if existing.Valid && existing.String != "" {
		return existing.String, nil
	}
	for attempt := 0; attempt < 5; attempt++ {
		code, err := newReferralCode()
		if err != nil {
			return "", err
		}
		n, err := s.q.SetReferralCodeIfNull(ctx, sqlc.SetReferralCodeIfNullParams{
			ID: accountID, ReferralCode: pgtype.Text{String: code, Valid: true},
		})
		if err != nil {
			if isUniqueViolation(err) {
				continue // code collided with another account; retry
			}
			return "", err
		}
		if n == 0 {
			// Another writer set it first; read it back.
			cur, err := s.q.GetReferralCode(ctx, accountID)
			if err != nil {
				return "", err
			}
			return cur.String, nil
		}
		return code, nil
	}
	return "", errors.New("could not allocate referral code after retries")
}

// AttachReferral records a pending referral for refereeAccount if referrerCode
// resolves to a different account under its per-referrer cap. Invalid/self/
// over-cap/duplicate are silent no-ops (nil) — signup must never fail on this.
func (s *Store) AttachReferral(ctx context.Context, referrerCode, refereeAccount string, maxPerReferrer int) error {
	if referrerCode == "" {
		return nil
	}
	referrer, err := s.q.GetAccountByReferralCode(ctx, pgtype.Text{String: referrerCode, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // unknown code
	}
	if err != nil {
		return err
	}
	if referrer == refereeAccount {
		return nil // self-referral
	}
	cnt, err := s.q.CountCompletedReferralsByReferrer(ctx, referrer)
	if err != nil {
		return err
	}
	if int(cnt) >= maxPerReferrer {
		return nil // referrer at cap
	}
	_, err = s.q.InsertReferral(ctx, sqlc.InsertReferralParams{
		ReferrerAccount: referrer, RefereeAccount: refereeAccount, CodeUsed: referrerCode,
	})
	return err // ON CONFLICT DO NOTHING → duplicate referee is a no-op, not an error
}

// GetReferralInfo is the referrer-facing read model: their stable referral
// code, how many referrals have completed (Gate 2 reward paid), and how much
// they've earned in total from the referral_reward ledger kind.
func (s *Store) GetReferralInfo(ctx context.Context, accountID string) (string, int, int64, error) {
	code, err := s.EnsureReferralCode(ctx, accountID)
	if err != nil {
		return "", 0, 0, err
	}
	cnt, err := s.q.CountCompletedReferralsByReferrer(ctx, accountID)
	if err != nil {
		return "", 0, 0, err
	}
	earned, err := s.q.SumLedgerKindForAccount(ctx, sqlc.SumLedgerKindForAccountParams{AccountID: accountID, Kind: "referral_reward"})
	if err != nil {
		return "", 0, 0, err
	}
	return code, int(cnt), earned, nil
}
