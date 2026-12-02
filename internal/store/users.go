package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// ErrEmailTaken is returned when signing up with an already-registered email.
var ErrEmailTaken = errors.New("email already registered")

// ErrInvalidToken is returned when an email-verification token is unknown or expired.
var ErrInvalidToken = errors.New("invalid or expired verification token")

// User is the domain model for a registered user account.
type User struct {
	ID, Email, PasswordHash, AccountID string
	Role                               string
	EmailVerified                      bool
	LastLoginAt                        *time.Time // last successful login; nil = never (or predates migration 0061)
}

// canonicalEmail is the single definition of email identity in the store:
// trimmed and lower-cased. Addresses are case-insensitive in practice at every
// mailbox provider, so treating case as identity gave one human two accounts
// (see migration 0059). Every write and every lookup goes through this, so a
// caller that forgets to normalize still cannot create a second identity — the
// users_email_lower_key index is the last line of that defence.
func canonicalEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// randID returns 16 cryptographically-random bytes encoded as hex.
func randID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// isUniqueViolation reports whether err is a Postgres unique-violation (SQLSTATE 23505).
func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// isUniqueViolationOn reports whether err is a Postgres unique-violation
// (SQLSTATE 23505) on the named constraint/index specifically — lets callers
// tell apart two different UNIQUE guards on the same insert (e.g. servers'
// primary key vs. the one-free-per-account partial index, migration 0038).
func isUniqueViolationOn(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == constraint
}

// CreateUserAccount creates a fresh account + wallet + user in one transaction.
// The email is canonicalized first, so a case variant of a registered address is
// a duplicate (UNIQUE violation on the user insert) and returns ErrEmailTaken —
// not a second, empty account for the same human.
// When signupCreditMicros > 0 the wallet is seeded with that trial credit and a
// "signup_credit" ledger row is appended in the same transaction (ADR-0020).
// The returned verifyToken is always generated (sending/gating is config-gated
// elsewhere); callers ignore it when email verification is disabled.
// An owner membership row is created in the same txn (ADR-0025) so new signups
// are never locked out once the panel begins forwarding x-user-id (Phase 3b).
//
// The new account is always given its own referral_code in this same
// transaction (best-effort; retried on the rare UNIQUE collision). When
// referralCode is non-empty it is resolved to a referrer and, if found, not
// self, and the referrer is under maxPerReferrer completed referrals, a
// pending referral row is inserted (mirrors AttachReferral's guards, but
// inline — the account only exists mid-tx). Invalid/self/over-cap/duplicate
// are silent no-ops: attaching a referral must never fail signup.
func (s *Store) CreateUserAccount(ctx context.Context, email, passwordHash string, signupCreditMicros int64, referralSource string, referralCode string, maxPerReferrer int) (accountID, userID, verifyToken string, err error) {
	email = canonicalEmail(email)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", "", err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	accountID = randID()
	if err := q.InsertAccount(ctx, sqlc.InsertAccountParams{ID: accountID, Name: email, ReferralSource: pgtype.Text{String: referralSource, Valid: referralSource != ""}}); err != nil {
		return "", "", "", err
	}
	if err := q.InsertWalletRow(ctx, accountID); err != nil {
		return "", "", "", err
	}
	if signupCreditMicros > 0 {
		if _, err := q.CreditWallet(ctx, sqlc.CreditWalletParams{Amount: signupCreditMicros, AccountID: accountID}); err != nil {
			return "", "", "", err
		}
		if err := q.AppendLedger(ctx, sqlc.AppendLedgerParams{
			AccountID: accountID,
			Amount:    signupCreditMicros,
			Kind:      "signup_credit",
			ServerID:  pgtype.Text{},
			Note:      pgtype.Text{String: "welcome trial credit", Valid: true},
		}); err != nil {
			return "", "", "", err
		}
	}
	userID = randID()
	if err := q.InsertUser(ctx, sqlc.InsertUserParams{
		ID: userID, Email: email, PasswordHash: passwordHash, AccountID: accountID,
	}); err != nil {
		if isUniqueViolation(err) {
			return "", "", "", ErrEmailTaken
		}
		return "", "", "", err
	}
	verifyToken = randID() + randID()
	if err := q.SetVerifyToken(ctx, sqlc.SetVerifyTokenParams{
		Token: pgtype.Text{String: verifyToken, Valid: true},
		Email: email,
	}); err != nil {
		return "", "", "", err
	}
	if err := q.AddMember(ctx, sqlc.AddMemberParams{AccountID: accountID, UserID: userID, Role: "owner"}); err != nil {
		return "", "", "", err
	}
	// New account's own referral code (best-effort; retry on collision).
	for attempt := 0; attempt < 5; attempt++ {
		rc, rcErr := newReferralCode()
		if rcErr != nil {
			return "", "", "", rcErr
		}
		n, setErr := q.SetReferralCodeIfNull(ctx, sqlc.SetReferralCodeIfNullParams{ID: accountID, ReferralCode: pgtype.Text{String: rc, Valid: true}})
		if setErr != nil {
			if isUniqueViolation(setErr) {
				continue // code collided with another account; retry
			}
			return "", "", "", setErr
		}
		if n == 1 {
			break
		}
	}
	// Attach inbound referral (silent no-op on invalid/self/over-cap/dup).
	if referralCode != "" {
		referrer, refErr := q.GetAccountByReferralCode(ctx, pgtype.Text{String: referralCode, Valid: true})
		if refErr == nil && referrer != accountID {
			cnt, cntErr := q.CountCompletedReferralsByReferrer(ctx, referrer)
			if cntErr != nil {
				return "", "", "", cntErr
			}
			if int(cnt) < maxPerReferrer {
				if _, insErr := q.InsertReferral(ctx, sqlc.InsertReferralParams{ReferrerAccount: referrer, RefereeAccount: accountID, CodeUsed: referralCode}); insErr != nil {
					return "", "", "", insErr
				}
			}
		} else if refErr != nil && !errors.Is(refErr, pgx.ErrNoRows) {
			return "", "", "", refErr
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", "", err
	}
	return accountID, userID, verifyToken, nil
}

// EmailVerified reports whether the account's email has been verified.
func (s *Store) EmailVerified(ctx context.Context, accountID string) (bool, error) {
	return s.q.EmailVerified(ctx, accountID)
}

// AccountMaxRam returns the account's max RAM ceiling (MB) for server creation.
// Default 16384 (public top tier); admin raises it to unlock 24/32 GB tiers.
func (s *Store) AccountMaxRam(ctx context.Context, accountID string) (int32, error) {
	return s.q.AccountMaxRam(ctx, accountID)
}

// SetAccountMaxRam sets the account's RAM ceiling (MB). Admin-only at the API layer.
func (s *Store) SetAccountMaxRam(ctx context.Context, accountID string, mb int32) error {
	return s.q.SetAccountMaxRam(ctx, sqlc.SetAccountMaxRamParams{ID: accountID, MaxRamMb: mb})
}

// AccountSecurity returns the account's current role and session epoch
// (session_version, a monotonic counter that increments on every password change).
// The panel re-reads this on sensitive ops to reject stale cookies: a cookie whose
// baked-in epoch differs from this value was minted before the last password change
// and must be rejected. The counter advances with no granularity gap, so a cookie
// minted in the same wall-clock instant as a change is still invalidated.
func (s *Store) AccountSecurity(ctx context.Context, accountID string) (role string, sessionEpoch int64, err error) {
	r, err := s.q.AccountSecurity(ctx, accountID)
	if err != nil {
		return "", 0, err
	}
	return r.Role, r.SessionEpoch, nil
}

// SetVerifyToken issues a new verification token for the given email (resend).
func (s *Store) SetVerifyToken(ctx context.Context, email, token string) error {
	return s.q.SetVerifyToken(ctx, sqlc.SetVerifyTokenParams{
		Token: pgtype.Text{String: token, Valid: true},
		Email: canonicalEmail(email),
	})
}

// VerifyEmailByToken marks an account verified and clears its token. The token
// must be unknown nor older than 24h, else ErrInvalidToken is returned.
//
// Gate 1 (activation): when refereeBonusMicros > 0 and the verified account was
// referred (a row exists in referrals with this account as referee), the referee
// bonus is credited in the SAME transaction as the verify — idempotent via the
// webhook_events dedup key "referral_bonus:<accountID>" (creditLedgerTx), so a
// retried/duplicate call never double-credits.
func (s *Store) VerifyEmailByToken(ctx context.Context, token string, refereeBonusMicros int64) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	r, err := q.VerifyEmailByToken(ctx, pgtype.Text{String: token, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrInvalidToken
	}
	if err != nil {
		return User{}, err
	}
	// Gate 1: credit the referee bonus once, if this account was referred.
	if refereeBonusMicros > 0 {
		if _, err := q.GetReferralByReferee(ctx, r.AccountID); err == nil {
			if _, err := creditLedgerTx(ctx, q, "referral_bonus:"+r.AccountID, r.AccountID, refereeBonusMicros, "referral_bonus", ""); err != nil {
				return User{}, err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return User{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return User{ID: r.ID, AccountID: r.AccountID, Email: r.Email, Role: r.Role, EmailVerified: true}, nil
}

// GetUserByEmail returns the user with the given email.
func (s *Store) GetUserByEmail(ctx context.Context, email string) (User, error) {
	r, err := s.q.GetUserByEmail(ctx, canonicalEmail(email))
	if err != nil {
		return User{}, err
	}
	u := User{ID: r.ID, Email: r.Email, PasswordHash: r.PasswordHash, AccountID: r.AccountID, Role: r.Role, EmailVerified: r.EmailVerified}
	if r.LastLoginAt.Valid {
		t := r.LastLoginAt.Time
		u.LastLoginAt = &t
	}
	return u, nil
}

// GetUserByAccount returns the user owning the given account (users are 1:1 accounts).
func (s *Store) GetUserByAccount(ctx context.Context, accountID string) (User, error) {
	r, err := s.q.GetUserByAccount(ctx, accountID)
	if err != nil {
		return User{}, err
	}
	u := User{ID: r.ID, Email: r.Email, PasswordHash: r.PasswordHash, AccountID: r.AccountID, Role: r.Role, EmailVerified: r.EmailVerified}
	if r.LastLoginAt.Valid {
		t := r.LastLoginAt.Time
		u.LastLoginAt = &t
	}
	return u, nil
}

// TouchUserLogin stamps last_login_at = now() for the given user id. Callers
// must only call this after a successful password verification — a failed
// login attempt must never look like owner activity to the rebalancer's
// "account is alive" signal. Errors here are non-fatal to the caller's login
// flow (this is a rebalance metric, not part of authentication); the caller
// is expected to log and continue.
func (s *Store) TouchUserLogin(ctx context.Context, userID string) error {
	return s.q.TouchUserLogin(ctx, userID)
}

// SignupUTM is the first-touch campaign tags a signup arrived with. Empty
// fields are stored as NULL.
type SignupUTM struct {
	Source, Medium, Campaign string
}

// SetSignupUTM records the account's campaign tags unless some are already
// recorded (first touch wins). All-empty utm is a no-op.
func (s *Store) SetSignupUTM(ctx context.Context, accountID string, utm SignupUTM) error {
	if utm == (SignupUTM{}) {
		return nil
	}
	txt := func(v string) pgtype.Text { return pgtype.Text{String: v, Valid: v != ""} }
	return s.q.SetSignupUTMIfEmpty(ctx, sqlc.SetSignupUTMIfEmptyParams{
		ID: accountID, UtmSource: txt(utm.Source), UtmMedium: txt(utm.Medium), UtmCampaign: txt(utm.Campaign),
	})
}

// UpdateUserPassword replaces the account user's password hash and increments the
// session_version, strictly advancing the session epoch so every cookie minted
// before this change goes stale.
func (s *Store) UpdateUserPassword(ctx context.Context, accountID, passwordHash string) error {
	return s.q.UpdateUserPassword(ctx, sqlc.UpdateUserPasswordParams{PasswordHash: passwordHash, AccountID: accountID})
}

// SetPasswordResetToken issues a password-reset token for the given email,
// valid until expires. Returns ok=false (no error) when the email doesn't
// match any user — callers must not leak whether an email is registered.
func (s *Store) SetPasswordResetToken(ctx context.Context, email, token string, expires time.Time) (bool, error) {
	n, err := s.q.SetResetToken(ctx, sqlc.SetResetTokenParams{
		Email:             canonicalEmail(email),
		ResetToken:        pgtype.Text{String: token, Valid: true},
		ResetTokenExpires: pgtype.Timestamptz{Time: expires, Valid: true},
	})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ResetPassword completes a password reset started via SetPasswordResetToken:
// looks up the user by the (unexpired) token, replaces the password hash
// (bumping the session epoch the same way ChangePassword does, so every
// existing session dies), and clears the token so it can't be reused — all
// in one transaction. Returns ErrInvalidToken when the token is unknown or
// expired (the lookup query already filters expired tokens server-side).
func (s *Store) ResetPassword(ctx context.Context, token, newHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	u, err := q.GetUserByResetToken(ctx, pgtype.Text{String: token, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidToken
	}
	if err != nil {
		return err
	}
	if err := q.UpdateUserPassword(ctx, sqlc.UpdateUserPasswordParams{
		PasswordHash: newHash,
		AccountID:    u.AccountID,
	}); err != nil {
		return err
	}
	if err := q.ClearResetToken(ctx, u.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RequestEmailChange stages a pending email change for the account: the new
// (unverified) address, a single-use token, and its expiry. The live email
// (and email_verified) are untouched until ConfirmEmailChange is called with
// this token — so a stale/never-clicked confirmation link never changes
// anything.
func (s *Store) RequestEmailChange(ctx context.Context, accountID, newEmail, token string, expires time.Time) error {
	return s.q.SetEmailChange(ctx, sqlc.SetEmailChangeParams{
		AccountID:          accountID,
		PendingEmail:       pgtype.Text{String: canonicalEmail(newEmail), Valid: true},
		EmailChangeToken:   pgtype.Text{String: token, Valid: true},
		EmailChangeExpires: pgtype.Timestamptz{Time: expires, Valid: true},
	})
}

// ConfirmEmailChange completes a pending email change started via
// RequestEmailChange: looks up the user by the (unexpired) token, switches
// the live email to the staged pending_email, marks it verified, clears the
// staging fields, and bumps the session epoch (ApplyEmailChange's UPDATE
// does the epoch bump in the same statement, mirroring UpdateUserPassword) —
// all in one transaction, so a concurrent request never observes a half-applied
// change. Returns ErrInvalidToken when the token is unknown or expired (the
// lookup query already filters expired tokens server-side), and ErrEmailTaken
// if the new email got registered by someone else in the meantime (a UNIQUE
// violation on users.email).
//
// Idempotent under a double-hit confirm (double-click, retry, or an email
// security scanner prefetching the link): ApplyEmailChange is guarded on
// pending_email IS NOT NULL, so a repeat/racing call — one that passed the
// GetUserByEmailChangeToken SELECT before the winning call's commit cleared
// the token — affects 0 rows instead of recomputing email = NULL against an
// already-applied row. That 0-rows case is treated as ErrInvalidToken here
// (before the commit, so the no-op transaction rolls back cleanly) rather
// than leaking a raw DB error.
func (s *Store) ConfirmEmailChange(ctx context.Context, token string) (accountID string, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	u, err := q.GetUserByEmailChangeToken(ctx, pgtype.Text{String: token, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidToken
	}
	if err != nil {
		return "", err
	}
	n, err := q.ApplyEmailChange(ctx, u.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return "", ErrEmailTaken
		}
		return "", err
	}
	if n == 0 {
		// Token was already consumed by a racing/earlier confirm — no
		// pending change left to apply.
		return "", ErrInvalidToken
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return u.AccountID, nil
}

// ListServersByAccount returns every server owned by the given account.
func (s *Store) ListServersByAccount(ctx context.Context, accountID string) ([]Server, error) {
	rows, err := s.q.ListServersByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]Server, len(rows))
	for i, r := range rows {
		out[i] = toServer(r)
	}
	all, err := s.ListAllServerPorts(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string][]ServerPort{}
	for _, p := range all {
		byID[p.ServerID] = append(byID[p.ServerID], p)
	}
	for i := range out {
		out[i].Ports = byID[out[i].ID]
	}
	allMods, err := s.ListAllServerMods(ctx)
	if err != nil {
		return nil, err
	}
	modsByID := map[string][]ServerMod{}
	for _, m := range allMods {
		modsByID[m.ServerID] = append(modsByID[m.ServerID], m)
	}
	for i := range out {
		out[i].Mods = modsByID[out[i].ID]
	}
	return out, nil
}
