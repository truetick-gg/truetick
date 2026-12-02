package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/store/sqlc"
)

// WaitlistEntry is the domain model for a free_waitlist row (spec 2026-07-08 §8).
type WaitlistEntry struct {
	ID         int64
	AccountID  string
	Region     string
	CreatedAt  time.Time
	NotifiedAt *time.Time
	ClaimedAt  *time.Time
}

func waitlistEntryFromRow(r sqlc.FreeWaitlist) *WaitlistEntry {
	e := &WaitlistEntry{
		ID:        r.ID,
		AccountID: r.AccountID,
		Region:    r.Region,
		CreatedAt: r.CreatedAt.Time,
	}
	if r.NotifiedAt.Valid {
		t := r.NotifiedAt.Time
		e.NotifiedAt = &t
	}
	if r.ClaimedAt.Valid {
		t := r.ClaimedAt.Time
		e.ClaimedAt = &t
	}
	return e
}

// InsertWaitlist idempotently adds accountID to region's waitlist (UNIQUE
// account_id — one entry per account across all regions). inserted reports
// whether a new row was created (false = the account was already on a list).
func (s *Store) InsertWaitlist(ctx context.Context, accountID, region string) (bool, error) {
	n, err := s.q.InsertWaitlist(ctx, sqlc.InsertWaitlistParams{AccountID: accountID, Region: region})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// GetWaitlistByAccount returns accountID's waitlist entry, or nil if it isn't on a list.
func (s *Store) GetWaitlistByAccount(ctx context.Context, accountID string) (*WaitlistEntry, error) {
	row, err := s.q.GetWaitlistByAccount(ctx, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return waitlistEntryFromRow(row), nil
}

// WaitlistPosition is accountID's 1-based GLOBAL FIFO position among
// unclaimed entries across all regions, ordered by created_at; 0 if not on
// any list. Global on purpose: it must match the notify order, which is one
// global FIFO (OldestUnnotifiedWaitlist, scale-up spec §3.3) — a per-region
// position would display a number diverging from the order actually enforced.
func (s *Store) WaitlistPosition(ctx context.Context, accountID string) (int, error) {
	entry, err := s.GetWaitlistByAccount(ctx, accountID)
	if err != nil {
		return 0, err
	}
	if entry == nil {
		return 0, nil
	}
	pos, err := s.q.WaitlistPosition(ctx, accountID)
	if err != nil {
		return 0, err
	}
	return int(pos), nil
}

// OldestUnnotifiedWaitlist returns the oldest entry ACROSS ALL REGIONS that
// hasn't been notified or claimed yet, or nil if none (used by the slot-free
// notifier). Selection is a single global FIFO (scale-up spec §3.3): a slot
// opening in any free region notifies the oldest waiter regardless of the
// region they joined for; the row's Region field remains requested-region
// telemetry only.
func (s *Store) OldestUnnotifiedWaitlist(ctx context.Context) (*WaitlistEntry, error) {
	row, err := s.q.OldestUnnotifiedWaitlist(ctx)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return waitlistEntryFromRow(row), nil
}

// MarkWaitlistNotified stamps notified_at = now() on the row with this id.
func (s *Store) MarkWaitlistNotified(ctx context.Context, id int64) error {
	return s.q.MarkWaitlistNotified(ctx, id)
}

// MarkWaitlistClaimed stamps claimed_at = now() on a successful free create.
// The row is kept (not deleted) for analytics — see DeleteWaitlist for the
// explicit-Leave hard delete.
func (s *Store) MarkWaitlistClaimed(ctx context.Context, accountID string) error {
	return s.q.MarkWaitlistClaimed(ctx, accountID)
}

// DeleteWaitlist hard-removes accountID's waitlist entry (explicit Leave).
func (s *Store) DeleteWaitlist(ctx context.Context, accountID string) error {
	return s.q.DeleteWaitlist(ctx, accountID)
}
