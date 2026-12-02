package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// ErrUnknownAccount is returned by ProcessTopUp when the credited account has no
// wallet row (e.g. a Paddle webhook whose custom_data.account_id doesn't match any
// account). The webhook handler treats this as a terminal condition and acks the
// delivery (HTTP 200) so the payment provider stops retrying forever — a retry of
// the same payload can never make progress. No dedup row is persisted, so a later
// corrected delivery with the same event id can still credit.
var ErrUnknownAccount = errors.New("unknown account")

// Wallet is the domain model for an account wallet.
type Wallet struct {
	AccountID     string
	BalanceMicros int64
}

// LedgerEntry is the domain model for a single ledger row.
type LedgerEntry struct {
	ID           int64
	AccountID    string
	TS           time.Time
	AmountMicros int64
	Kind         string
	ServerID     string // "" if null
	Note         string // "" if null
	// ListAmountMicros is the price-formula amount before any partner
	// discount (ADR-0076), same sign as AmountMicros. nil for rows written
	// before migration 0073 and for non-price kinds.
	ListAmountMicros *int64
}

// GetWallet returns the wallet for the given account, or ErrUnknownAccount if no
// wallet row exists (so the API can map it to NotFound rather than a 500).
func (s *Store) GetWallet(ctx context.Context, accountID string) (Wallet, error) {
	r, err := s.q.GetWallet(ctx, accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Wallet{}, ErrUnknownAccount
	}
	if err != nil {
		return Wallet{}, err
	}
	return Wallet{AccountID: r.AccountID, BalanceMicros: r.BalanceMicros}, nil
}

// WalletPositive reports whether the account's balance is strictly > 0. Used by
// the start/bake gates (ADR-0020) — cheaper than fetching the full wallet.
func (s *Store) WalletPositive(ctx context.Context, accountID string) (bool, error) {
	return s.q.WalletPositive(ctx, accountID)
}

// TopUp credits the wallet and appends a ledger entry atomically.
func (s *Store) TopUp(ctx context.Context, accountID string, amountMicros int64) (Wallet, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Wallet{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	r, err := q.CreditWallet(ctx, sqlc.CreditWalletParams{Amount: amountMicros, AccountID: accountID})
	if err != nil {
		return Wallet{}, err
	}
	if err := q.AppendLedger(ctx, sqlc.AppendLedgerParams{
		AccountID: accountID,
		Amount:    amountMicros,
		Kind:      "topup",
		ServerID:  pgtype.Text{},
		Note:      pgtype.Text{},
	}); err != nil {
		return Wallet{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Wallet{}, err
	}
	return Wallet{AccountID: r.AccountID, BalanceMicros: r.BalanceMicros}, nil
}

// DebitAndLog debits the wallet by amountMicros (the charged, possibly
// discounted amount) and rolls it into the per-(account, server, UTC day)
// accrual row together with listMicros, the same charge at list price. Both
// sums accumulate independently across the day (ADR-0076, spec §4.1). The
// meter ticks every minute, so a per-tick row would flood the ledger — the
// wallet debit is still per-tick, so the balance stays exact. Returns the new
// balance (may be <= 0).
func (s *Store) DebitAndLog(ctx context.Context, accountID, serverID string, amountMicros, listMicros int64) (int64, error) {
	return s.debitAndLogAt(ctx, accountID, serverID, amountMicros, listMicros, time.Now().UTC())
}

// debitAndLogAt is DebitAndLog with an injectable timestamp for the day key
// (tests pass a fixed day; production passes time.Now().UTC()).
func (s *Store) debitAndLogAt(ctx context.Context, accountID, serverID string, amountMicros, listMicros int64, now time.Time) (int64, error) {
	if amountMicros <= 0 {
		return 0, fmt.Errorf("debit amount must be > 0, got %d", amountMicros)
	}
	if listMicros < amountMicros {
		return 0, fmt.Errorf("list amount %d must be >= charged amount %d", listMicros, amountMicros)
	}
	note := fmt.Sprintf("accrual-day:%s:%s", serverID, now.UTC().Format("2006-01-02"))
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	r, err := q.DebitWallet(ctx, sqlc.DebitWalletParams{Amount: amountMicros, AccountID: accountID})
	if err != nil {
		return 0, err
	}
	if err := q.UpsertAccrualDay(ctx, sqlc.UpsertAccrualDayParams{
		AccountID:  accountID,
		Amount:     -amountMicros,
		ServerID:   pgtype.Text{String: serverID, Valid: serverID != ""},
		Note:       pgtype.Text{String: note, Valid: true},
		ListAmount: pgtype.Int8{Int64: -listMicros, Valid: true},
	}); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return r.BalanceMicros, nil
}

// ListLedger returns up to limit ledger entries for the account, newest first.
func (s *Store) ListLedger(ctx context.Context, accountID string, limit int32) ([]LedgerEntry, error) {
	rows, err := s.q.ListLedger(ctx, sqlc.ListLedgerParams{AccountID: accountID, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]LedgerEntry, len(rows))
	for i, r := range rows {
		e := LedgerEntry{
			ID:           r.ID,
			AccountID:    r.AccountID,
			TS:           r.Ts.Time,
			AmountMicros: r.AmountMicros,
			Kind:         r.Kind,
		}
		if r.ServerID.Valid {
			e.ServerID = r.ServerID.String
		}
		if r.Note.Valid {
			e.Note = r.Note.String
		}
		if r.ListAmountMicros.Valid {
			v := r.ListAmountMicros.Int64
			e.ListAmountMicros = &v
		}
		out[i] = e
	}
	return out, nil
}

// ListRunningServers returns all servers currently in state "running".
func (s *Store) ListRunningServers(ctx context.Context) ([]Server, error) {
	rows, err := s.q.ListRunningServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Server, len(rows))
	for i, r := range rows {
		out[i] = toServer(r)
	}
	return out, nil
}

// ProcessFlatCharge atomically applies the daily flat-plan charge exactly once
// per eventID (e.g. "flat-day:<serverID>:<YYYY-MM-DD>"). Regardless of whether
// the charge was a duplicate, it returns the current balance so the caller can
// enforce at <=0 (a flat server woken with an empty wallet must not run free).
func (s *Store) ProcessFlatCharge(ctx context.Context, eventID, accountID, serverID string, micros, listMicros int64) (charged bool, balance int64, err error) {
	if micros <= 0 {
		return false, 0, fmt.Errorf("flat charge micros must be > 0, got %d", micros)
	}
	if listMicros < micros {
		return false, 0, fmt.Errorf("flat list amount %d must be >= charged %d", listMicros, micros)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	n, err := q.InsertWebhookEvent(ctx, eventID)
	if err != nil {
		return false, 0, err
	}
	if n == 0 { // already charged today — read balance for enforcement, write nothing
		w, err := q.GetWallet(ctx, accountID)
		if err != nil {
			return false, 0, err
		}
		return false, w.BalanceMicros, nil
	}
	w, err := q.CreditWallet(ctx, sqlc.CreditWalletParams{Amount: -micros, AccountID: accountID})
	if err != nil {
		return false, 0, err
	}
	if err := q.AppendLedger(ctx, sqlc.AppendLedgerParams{
		AccountID:  accountID,
		Amount:     -micros,
		Kind:       "flat",
		ServerID:   pgtype.Text{String: serverID, Valid: serverID != ""},
		Note:       pgtype.Text{String: eventID, Valid: true},
		ListAmount: pgtype.Int8{Int64: -listMicros, Valid: true},
	}); err != nil {
		return false, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, err
	}
	return true, w.BalanceMicros, nil
}

// ErrInsufficientBalance is returned by ResizeServerWithCharge when the
// wallet cannot cover the prorated resize charge. The whole transaction is
// rolled back — no ram change, no ledger entry, and the eventID is NOT
// burned (a retry after top-up reuses it).
var ErrInsufficientBalance = errors.New("insufficient balance")

// WebhookEventExists reports whether an idempotency event id has been
// processed (e.g. "flat-day:<srv>:<day>" — used by the resize path to detect
// whether today's flat charge was already taken; ADR-0045).
func (s *Store) WebhookEventExists(ctx context.Context, eventID string) (bool, error) {
	return s.q.WebhookEventExists(ctx, eventID)
}

// ResizeServerWithCharge atomically applies an optional prorated flat-upsize
// charge (ADR-0045) and the new ram_mb in ONE transaction: both happen or
// neither. micros <= 0 skips the money block entirely (metered / downsize /
// not-charged-today resizes). A duplicate eventID (webhook_events dedup, the
// ProcessFlatCharge pattern) skips the charge but still applies the resize —
// the earlier attempt already paid for this day. The wallet must cover the
// charge: no negative balances from self-service resize. This is enforced
// debit-then-check (not check-then-act): CreditWallet(-micros) runs
// unconditionally and we refuse if the RETURNED balance is negative. The
// UPDATE's row lock serializes concurrent debits against the same wallet
// (e.g. this resize racing the hourly flat-day charge), so two different
// eventIDs can never both pass a stale read and drive the balance negative
// under READ COMMITTED — a plain SELECT-then-UPDATE could. On refusal the
// whole tx rolls back, undoing the debit and the webhook-event insert, so
// the eventID is not burned.
// listMicros is the same proration at list price (ADR-0076).
func (s *Store) ResizeServerWithCharge(ctx context.Context, eventID, note, accountID, serverID string, micros, listMicros int64, ramMb int) (Server, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Server{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	if micros > 0 {
		n, err := q.InsertWebhookEvent(ctx, eventID)
		if err != nil {
			return Server{}, err
		}
		if n > 0 { // fresh event — charge; a duplicate skips straight to the resize
			w, err := q.CreditWallet(ctx, sqlc.CreditWalletParams{Amount: -micros, AccountID: accountID})
			if err != nil {
				return Server{}, err
			}
			if w.BalanceMicros < 0 {
				return Server{}, ErrInsufficientBalance
			}
			if err := q.AppendLedger(ctx, sqlc.AppendLedgerParams{
				AccountID:  accountID,
				Amount:     -micros,
				Kind:       "flat",
				ServerID:   pgtype.Text{String: serverID, Valid: true},
				Note:       pgtype.Text{String: note, Valid: note != ""},
				ListAmount: pgtype.Int8{Int64: -listMicros, Valid: true},
			}); err != nil {
				return Server{}, err
			}
		}
	}
	r, err := q.SetServerRam(ctx, sqlc.SetServerRamParams{ID: serverID, RamMb: int32(ramMb)})
	if err != nil {
		return Server{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// creditLedgerTx dedups by eventID (webhook_events) and, if new, credits the wallet
// and appends a `kind` ledger entry — all inside the caller's transaction q. Returns
// (false,nil) on a duplicate eventID and (false, ErrUnknownAccount) for a missing account.
// creditLedgerTx credits accountID and appends a ledger row.
//
// eventID and note are separate on purpose. eventID is the idempotency key and
// may name OTHER entities; note is customer-facing. Passing the key as the note
// leaked one account id onto another account's statement: a referral reward
// belongs to the REFERRER but is keyed "referral_reward:<referee account>", so
// the referrer's ledger displayed the invitee's account id (audit 2026-08-27).
// Pass note="" when the kind already describes the row.
func creditLedgerTx(ctx context.Context, q *sqlc.Queries, eventID, accountID string, micros int64, kind, note string) (bool, error) {
	if micros <= 0 {
		return false, fmt.Errorf("credit micros must be > 0, got %d", micros)
	}
	n, err := q.InsertWebhookEvent(ctx, eventID)
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil // duplicate
	}
	if _, err := q.CreditWallet(ctx, sqlc.CreditWalletParams{Amount: micros, AccountID: accountID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// No wallet for this account_id — terminal, not transient. Roll back
			// (incl. the dedup insert above) and signal the handler to ack+drop.
			return false, ErrUnknownAccount
		}
		return false, err
	}
	if err := q.AppendLedger(ctx, sqlc.AppendLedgerParams{
		AccountID: accountID,
		Amount:    micros,
		Kind:      kind,
		ServerID:  pgtype.Text{},
		Note:      pgtype.Text{String: note, Valid: note != ""},
	}); err != nil {
		return false, err
	}
	return true, nil
}

// creditTopUpTx is creditLedgerTx specialized to the "topup" ledger kind (Paddle
// webhook credits).
func creditTopUpTx(ctx context.Context, q *sqlc.Queries, eventID, accountID string, micros int64) (bool, error) {
	return creditLedgerTx(ctx, q, eventID, accountID, micros, "topup", eventID)
}

// ProcessTopUp atomically dedupes by eventID (which carries a source prefix, e.g.
// "paddle:<id>") and, if new, credits the wallet + appends a topup ledger entry.
// Returns credited=false for duplicates.
//
// Gate 2 (activation): when this is a real, qualifying top-up (micros >=
// minTopUpMicros) and refererRewardMicros > 0, and accountID has a pending
// referral (it was referred), the referral is marked completed and the
// referrer is credited the reward — all in the SAME transaction as the top-up,
// idempotent via the webhook_events dedup key "referral_reward:<referee>"
// (creditLedgerTx), so a retried/duplicate top-up never double-rewards.
//
// maxPerReferrer is the HARD ceiling on completed referrals per referrer (the
// approved $60/referrer spend cap). AttachReferral only checks this at
// attach-time against the then-current completed count, which is soft: a
// burst of invitees can all attach while completed<cap and later all convert,
// pushing completed (and payout) past the cap. This is the true, reward-time
// enforcement: immediately before completing+crediting, re-check the
// referrer's completed count against maxPerReferrer. If already at/over cap,
// the completion and reward are BOTH skipped — the referral row is left
// "pending" (not failed, not silently dropped) so a later top-up can still
// reward it if the operator raises the cap. The invitee's own top-up credit
// always proceeds regardless of this check.
func (s *Store) ProcessTopUp(ctx context.Context, eventID, accountID string, micros, refererRewardMicros, minTopUpMicros int64, maxPerReferrer int) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	credited, err := creditTopUpTx(ctx, q, eventID, accountID, micros)
	if err != nil {
		return false, err
	}
	if !credited {
		return false, nil // duplicate
	}
	if micros >= minTopUpMicros && refererRewardMicros > 0 {
		row, err := q.GetReferralByReferee(ctx, accountID)
		if err == nil && row.Status == "pending" {
			cnt, err := q.CountCompletedReferralsByReferrer(ctx, row.ReferrerAccount)
			if err != nil {
				return false, err
			}
			if int(cnt) < maxPerReferrer {
				n, err := q.CompleteReferral(ctx, accountID)
				if err != nil {
					return false, err
				}
				if n == 1 {
					if _, err := creditLedgerTx(ctx, q, "referral_reward:"+accountID, row.ReferrerAccount, refererRewardMicros, "referral_reward", ""); err != nil {
						return false, err
					}
				}
			}
			// else: referrer already at/over the hard cap — leave the referral
			// pending, credit nothing. Not an error: the invitee's top-up still
			// commits below.
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// ProcessReversal atomically dedupes by eventID and, if new, DEBITS the wallet by
// micros and appends a "refund" ledger entry — the clawback for a Paddle refund
// or chargeback (M-1). The balance MAY go negative (the original credit may have
// been spent already); the ≤0 enforcement gate handles that on the next wake,
// exactly as for metered/flat overspend. Returns reversed=false on a duplicate
// eventID, and ErrUnknownAccount when the account has no wallet.
func (s *Store) ProcessReversal(ctx context.Context, eventID, accountID string, micros int64) (bool, error) {
	if micros <= 0 {
		return false, fmt.Errorf("reversal micros must be > 0, got %d", micros)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	n, err := q.InsertWebhookEvent(ctx, eventID)
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil // duplicate — already clawed back
	}
	if _, err := q.DebitWallet(ctx, sqlc.DebitWalletParams{Amount: micros, AccountID: accountID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrUnknownAccount
		}
		return false, err
	}
	if err := q.AppendLedger(ctx, sqlc.AppendLedgerParams{
		AccountID: accountID,
		Amount:    -micros,
		Kind:      "refund",
		ServerID:  pgtype.Text{},
		Note:      pgtype.Text{String: eventID, Valid: true},
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
