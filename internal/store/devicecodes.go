package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

var ErrDeviceCodeNotFound = errors.New("device code not found")

// DeviceCode is the domain model for an OAuth device-grant code.
type DeviceCode struct {
	DeviceCode string
	UserCode   string
	AccountID  string
	Secret     string
	Status     string
	ExpiresAt  time.Time
}

// CreateDeviceCode inserts a new pending device code with the given TTL.
func (s *Store) CreateDeviceCode(ctx context.Context, deviceCode, userCode string, ttl time.Duration) error {
	return s.q.InsertDeviceCode(ctx, sqlc.InsertDeviceCodeParams{
		DeviceCode: deviceCode,
		UserCode:   userCode,
		ExpiresAt:  pgtype.Timestamptz{Time: time.Now().Add(ttl), Valid: true},
	})
}

// HasPendingDeviceCode reports whether a pending, non-expired grant exists for
// user_code. The approver checks this before minting so a typo/guess can't leave
// an orphan full-scope key (the durable approve still re-guards under status).
func (s *Store) HasPendingDeviceCode(ctx context.Context, userCode string) (bool, error) {
	return s.q.DeviceCodePendingExists(ctx, userCode)
}

// ApproveDeviceCode transitions a pending, non-expired user_code to approved,
// recording the account and the minted secret. Returns ErrDeviceCodeNotFound
// if no matching pending/live row exists (unknown code, already approved, or expired).
func (s *Store) ApproveDeviceCode(ctx context.Context, userCode, accountID, secret string) error {
	n, err := s.q.ApproveDeviceCode(ctx, sqlc.ApproveDeviceCodeParams{
		UserCode:  userCode,
		AccountID: pgtype.Text{String: accountID, Valid: true},
		Secret:    pgtype.Text{String: secret, Valid: true},
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrDeviceCodeNotFound
	}
	return nil
}

// PollDeviceCode tries to atomically claim an approved grant first (the claim is
// the single-use guard); only if nothing was claimed does it report the current
// status. Returns the minted secret exactly once, on the claiming call.
func (s *Store) PollDeviceCode(ctx context.Context, deviceCode string) (status, secret string, err error) {
	sec, err := s.q.ConsumeDeviceCode(ctx, deviceCode)
	if err == nil {
		// Claimed an 'approved' grant — an approved row always carries a non-NULL secret.
		// Null the plaintext immediately (best-effort) so a consumed credential isn't
		// retained at rest until the expiry sweep; the status flip already guards reuse.
		_ = s.q.ClearDeviceCodeSecret(ctx, deviceCode)
		return "approved", sec.String, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	// Nothing to claim — report pending / consumed / expired / unknown.
	row, err := s.q.GetDeviceCodeStatus(ctx, deviceCode)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", ErrDeviceCodeNotFound
		}
		return "", "", err
	}
	if !row.Live {
		return "expired", "", nil
	}
	return row.Status, "", nil
}

// DeleteExpiredDeviceCodes removes all rows past their expires_at.
func (s *Store) DeleteExpiredDeviceCodes(ctx context.Context) error {
	return s.q.DeleteExpiredDeviceCodes(ctx)
}
