package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"mchost/internal/store/sqlc"
)

// TestResetTokenRoundTrip is a schema smoke test for migration 0036: setting
// a reset token by email, looking the user up by that token (only while
// unexpired), and clearing it round-trip cleanly.
func TestResetTokenRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	acc := seedAccount(t, s)
	u, err := s.GetUserByAccount(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}

	n, err := s.q.SetResetToken(ctx, sqlc.SetResetTokenParams{
		Email:             u.Email,
		ResetToken:        pgtype.Text{String: "tok123", Valid: true},
		ResetTokenExpires: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	})
	if err != nil || n != 1 {
		t.Fatalf("SetResetToken n=%d err=%v", n, err)
	}

	got, err := s.q.GetUserByResetToken(ctx, pgtype.Text{String: "tok123", Valid: true})
	if err != nil || got.AccountID != acc {
		t.Fatalf("GetUserByResetToken got=%+v err=%v", got, err)
	}
	if got.Email != u.Email {
		t.Fatalf("GetUserByResetToken email = %q, want %q", got.Email, u.Email)
	}

	if err := s.q.ClearResetToken(ctx, got.ID); err != nil {
		t.Fatalf("ClearResetToken: %v", err)
	}
	if _, err := s.q.GetUserByResetToken(ctx, pgtype.Text{String: "tok123", Valid: true}); err == nil {
		t.Fatal("GetUserByResetToken after clear should fail (no matching row)")
	}
}

// TestEmailChangeRoundTrip is a schema smoke test for migration 0036: staging
// a pending email + token, looking the user up by that token (only while
// unexpired), and applying the change flips email + clears staging fields +
// marks the account verified.
func TestEmailChangeRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	acc := seedAccount(t, s)
	newEmail := "new-" + randID() + "@e.com"

	err := s.q.SetEmailChange(ctx, sqlc.SetEmailChangeParams{
		AccountID:          acc,
		PendingEmail:       pgtype.Text{String: newEmail, Valid: true},
		EmailChangeToken:   pgtype.Text{String: "chtok123", Valid: true},
		EmailChangeExpires: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	})
	if err != nil {
		t.Fatalf("SetEmailChange: %v", err)
	}

	got, err := s.q.GetUserByEmailChangeToken(ctx, pgtype.Text{String: "chtok123", Valid: true})
	if err != nil || got.AccountID != acc {
		t.Fatalf("GetUserByEmailChangeToken got=%+v err=%v", got, err)
	}
	if got.PendingEmail.String != newEmail {
		t.Fatalf("PendingEmail = %q, want %q", got.PendingEmail.String, newEmail)
	}

	n, err := s.q.ApplyEmailChange(ctx, got.ID)
	if err != nil || n != 1 {
		t.Fatalf("ApplyEmailChange n=%d err=%v", n, err)
	}

	u, err := s.GetUserByAccount(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != newEmail {
		t.Fatalf("email after apply = %q, want %q", u.Email, newEmail)
	}
	if !u.EmailVerified {
		t.Fatal("email_verified should be true after ApplyEmailChange")
	}

	if _, err := s.q.GetUserByEmailChangeToken(ctx, pgtype.Text{String: "chtok123", Valid: true}); err == nil {
		t.Fatal("GetUserByEmailChangeToken after apply should fail (token cleared)")
	}
}

// TestResetPasswordBumpsEpochAndClearsToken verifies the full password-reset
// flow: setting a reset token by email, resetting the password via that token
// (which must bump the session epoch so old sessions die), and that the token
// is single-use — a second reset attempt with the same token must fail.
func TestResetPasswordBumpsEpochAndClearsToken(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	u, _ := s.GetUserByAccount(ctx, acc)
	_, epoch0, _ := s.AccountSecurity(ctx, acc)
	ok, err := s.SetPasswordResetToken(ctx, u.Email, "rtok", time.Now().Add(time.Hour))
	if err != nil || !ok {
		t.Fatalf("set token ok=%v err=%v", ok, err)
	}
	if err := s.ResetPassword(ctx, "rtok", "$2a$hashnew"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	_, epoch1, _ := s.AccountSecurity(ctx, acc)
	if epoch1 <= epoch0 {
		t.Fatalf("epoch not bumped: %d -> %d", epoch0, epoch1)
	}
	// token consumed: second reset fails
	if err := s.ResetPassword(ctx, "rtok", "$2a$hash2"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("reused token should be invalid, got %v", err)
	}
}

// TestSetPasswordResetTokenUnknownEmail verifies that requesting a reset for
// an email with no matching user is a silent no-op (ok=false, no error) —
// callers must not leak whether an email is registered.
func TestSetPasswordResetTokenUnknownEmail(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	ok, err := s.SetPasswordResetToken(ctx, "nobody@example.com", "x", time.Now().Add(time.Hour))
	if err != nil || ok {
		t.Fatalf("unknown email: ok=%v err=%v (want ok=false, nil)", ok, err)
	}
}

// TestEmailChangeHappyPath verifies the full verified-email-change flow:
// requesting a change stages pending_email/token, and confirming with the
// right token switches the live email, marks it verified, and bumps the
// session epoch (old cookies must die, same as a password change).
func TestEmailChangeHappyPath(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	// Unique per-run email/token (freshStore does not truncate users/accounts):
	// a hardcoded literal here would collide with a row a prior run already
	// committed and never gets cleaned up, breaking -count=1 reruns.
	newEmail := "new-" + randID() + "@example.com"
	tok := "etok-" + randID()
	_, epoch0, _ := s.AccountSecurity(ctx, acc)
	if err := s.RequestEmailChange(ctx, acc, newEmail, tok, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := s.ConfirmEmailChange(ctx, tok)
	if err != nil || got != acc {
		t.Fatalf("confirm got=%q err=%v", got, err)
	}
	u, _ := s.GetUserByAccount(ctx, acc)
	if u.Email != newEmail || !u.EmailVerified {
		t.Fatalf("email not switched: %+v", u)
	}
	_, epoch1, _ := s.AccountSecurity(ctx, acc)
	if epoch1 <= epoch0 {
		t.Fatalf("epoch not bumped: %d -> %d", epoch0, epoch1)
	}
}

// TestConfirmEmailChangeTaken verifies that if the requested new email gets
// taken by another account before confirmation, confirming surfaces
// ErrEmailTaken (the UNIQUE violation on the users.email column) instead of
// a raw Postgres error.
func TestConfirmEmailChangeTaken(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	a1 := seedAccount(t, s)
	a2 := seedAccount(t, s)
	u2, _ := s.GetUserByAccount(ctx, a2)
	_ = s.RequestEmailChange(ctx, a1, u2.Email, "tok2", time.Now().Add(time.Hour)) // request a1 -> a2's email
	if _, err := s.ConfirmEmailChange(ctx, "tok2"); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("want ErrEmailTaken, got %v", err)
	}
}

// TestConfirmEmailChangeInvalidToken verifies unknown and expired tokens
// both surface ErrInvalidToken (the lookup query filters expired rows
// server-side, so an expired token looks identical to an unknown one).
func TestConfirmEmailChangeInvalidToken(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	if _, err := s.ConfirmEmailChange(ctx, "no-such-token"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("unknown token: want ErrInvalidToken, got %v", err)
	}

	acc := seedAccount(t, s)
	if err := s.RequestEmailChange(ctx, acc, "expired@example.com", "expiredtok", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmEmailChange(ctx, "expiredtok"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token: want ErrInvalidToken, got %v", err)
	}
}

// TestConfirmEmailChangeDoubleHit verifies ConfirmEmailChange is idempotent
// under a repeat confirm with the same token — email-verification links get
// double-hit routinely (double-click, retry, and especially email security
// scanners that prefetch links). The first confirm must succeed; an
// immediate second confirm with the same (now-consumed) token must return a
// clean ErrInvalidToken — never a raw DB error — and must never corrupt the
// already-confirmed email back to NULL.
func TestConfirmEmailChangeDoubleHit(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	newEmail := "double-" + randID() + "@example.com"
	tok := "dtok-" + randID()

	if err := s.RequestEmailChange(ctx, acc, newEmail, tok, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	got, err := s.ConfirmEmailChange(ctx, tok)
	if err != nil || got != acc {
		t.Fatalf("first confirm got=%q err=%v", got, err)
	}

	// Immediate repeat confirm with the same token: must be a clean
	// ErrInvalidToken, not a raw Postgres error (e.g. NOT NULL violation).
	if _, err := s.ConfirmEmailChange(ctx, tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("double-hit confirm: want ErrInvalidToken, got %v", err)
	}

	// Email must still be the confirmed new address, not corrupted to NULL.
	u, err := s.GetUserByAccount(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != newEmail || !u.EmailVerified {
		t.Fatalf("email corrupted after double-hit: %+v", u)
	}
}

// TestApplyEmailChangeQueryIdempotent exercises the true race a double-hit
// confirmation link can trigger at the query level: two concurrent
// ConfirmEmailChange(token) calls can both pass the GetUserByEmailChangeToken
// SELECT before either has committed its ApplyEmailChange UPDATE (READ
// COMMITTED lets the second SELECT still see the not-yet-cleared token).
// Simulate that by resolving the token once (as both racing calls would) and
// then running ApplyEmailChange twice against the same row: the first must
// apply the change (1 row), and the second — racing on a row whose
// pending_email the first call already cleared — must be a clean no-op (0
// rows), never a raw NOT NULL violation from setting email = NULL.
func TestApplyEmailChangeQueryIdempotent(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	newEmail := "race-" + randID() + "@example.com"
	tok := "racetok-" + randID()

	if err := s.RequestEmailChange(ctx, acc, newEmail, tok, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	u, err := s.q.GetUserByEmailChangeToken(ctx, pgtype.Text{String: tok, Valid: true})
	if err != nil {
		t.Fatal(err)
	}

	n1, err := s.q.ApplyEmailChange(ctx, u.ID)
	if err != nil || n1 != 1 {
		t.Fatalf("first ApplyEmailChange n=%d err=%v", n1, err)
	}

	n2, err := s.q.ApplyEmailChange(ctx, u.ID)
	if err != nil {
		t.Fatalf("second (racing) ApplyEmailChange should not error, got %v", err)
	}
	if n2 != 0 {
		t.Fatalf("second (racing) ApplyEmailChange should affect 0 rows, got %d", n2)
	}

	got, err := s.GetUserByAccount(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != newEmail {
		t.Fatalf("email corrupted by racing ApplyEmailChange: %+v", got)
	}
}
