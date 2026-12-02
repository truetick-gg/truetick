package store

import (
	"context"
	"errors"
	"testing"
)

func TestCreateUserAccountAndLogin(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	acc, _, _, err := s.CreateUserAccount(ctx, "a@x.com", "hash1", 0, "", "", 0)
	if err != nil || acc == "" {
		t.Fatalf("create: %q %v", acc, err)
	}
	// wallet + account exist for the new account:
	if _, err := s.GetWallet(ctx, acc); err != nil {
		t.Fatalf("wallet missing for new account: %v", err)
	}
	u, err := s.GetUserByEmail(ctx, "a@x.com")
	if err != nil || u.AccountID != acc || u.PasswordHash != "hash1" {
		t.Fatalf("get user: %+v %v", u, err)
	}
	// duplicate email rejected:
	if _, _, _, err := s.CreateUserAccount(ctx, "a@x.com", "hash2", 0, "", "", 0); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("dup email err = %v, want ErrEmailTaken", err)
	}
}

func TestGetUserByAccountAndUpdatePassword(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	acc, _, _, err := s.CreateUserAccount(ctx, "pw@x.com", "hash1", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.GetUserByAccount(ctx, acc)
	if err != nil || u.Email != "pw@x.com" || u.PasswordHash != "hash1" {
		t.Fatalf("get by account: %+v %v", u, err)
	}
	// Session epoch before the change (session_version, a monotonic counter).
	role0, epoch0, err := s.AccountSecurity(ctx, acc)
	if err != nil || role0 != "user" {
		t.Fatalf("AccountSecurity before: role=%q err=%v", role0, err)
	}
	// The counter increments on every password change with no granularity gap, so
	// no time-aging is needed: a change in the same instant still advances the epoch.
	if err := s.UpdateUserPassword(ctx, acc, "hash2"); err != nil {
		t.Fatal(err)
	}
	u, err = s.GetUserByAccount(ctx, acc)
	if err != nil || u.PasswordHash != "hash2" {
		t.Fatalf("password not updated: %+v %v", u, err)
	}
	// Changing the password must strictly advance the session epoch (by exactly 1)
	// so old cookies go stale immediately.
	_, epoch1, err := s.AccountSecurity(ctx, acc)
	if err != nil {
		t.Fatalf("AccountSecurity after: %v", err)
	}
	if epoch1 != epoch0+1 {
		t.Fatalf("session epoch did not advance by 1: before=%d after=%d", epoch0, epoch1)
	}
	// A second change advances it again — proves it's monotonic, not a toggle.
	if err := s.UpdateUserPassword(ctx, acc, "hash3"); err != nil {
		t.Fatal(err)
	}
	_, epoch2, err := s.AccountSecurity(ctx, acc)
	if err != nil {
		t.Fatalf("AccountSecurity after second change: %v", err)
	}
	if epoch2 != epoch1+1 {
		t.Fatalf("session epoch not monotonic: %d -> %d -> %d", epoch0, epoch1, epoch2)
	}
}

func TestCreateUserAccountSignupCredit(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	// With a positive credit: wallet seeded and one signup_credit ledger row.
	credEmail := "credit-" + randID() + "@x.com"
	acc, _, _, err := s.CreateUserAccount(ctx, credEmail, "hash", 250_000, "", "", 0)
	if err != nil || acc == "" {
		t.Fatalf("create with credit: %q %v", acc, err)
	}
	w, err := s.GetWallet(ctx, acc)
	if err != nil || w.BalanceMicros != 250_000 {
		t.Fatalf("wallet balance = %d, want 250000 (%v)", w.BalanceMicros, err)
	}
	entries, err := s.ListLedger(ctx, acc, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Kind != "signup_credit" || entries[0].AmountMicros != 250_000 {
		t.Fatalf("ledger = %+v, want one signup_credit of 250000", entries)
	}

	// With zero credit: balance stays 0 and no signup_credit ledger row.
	zeroEmail := "zero-" + randID() + "@x.com"
	acc0, _, _, err := s.CreateUserAccount(ctx, zeroEmail, "hash", 0, "", "", 0)
	if err != nil || acc0 == "" {
		t.Fatalf("create with zero credit: %q %v", acc0, err)
	}
	w0, err := s.GetWallet(ctx, acc0)
	if err != nil || w0.BalanceMicros != 0 {
		t.Fatalf("zero-credit wallet balance = %d, want 0 (%v)", w0.BalanceMicros, err)
	}
	entries0, err := s.ListLedger(ctx, acc0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries0) != 0 {
		t.Fatalf("zero-credit ledger = %+v, want empty", entries0)
	}
}

func TestEmailVerificationFlow(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	email := "verify-" + randID() + "@x.com"
	acc, _, token, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil || acc == "" {
		t.Fatalf("create: %q %v", acc, err)
	}
	if token == "" {
		t.Fatal("expected a verification token on signup")
	}

	// Fresh account is not verified.
	verified, err := s.EmailVerified(ctx, acc)
	if err != nil {
		t.Fatalf("EmailVerified: %v", err)
	}
	if verified {
		t.Fatal("new account should not be verified")
	}

	// Verifying with the token succeeds and returns the account.
	u, err := s.VerifyEmailByToken(ctx, token, 0)
	if err != nil {
		t.Fatalf("VerifyEmailByToken: %v", err)
	}
	if u.AccountID != acc || u.Email != email {
		t.Fatalf("verify returned %+v, want account %s / %s", u, acc, email)
	}

	// Now verified, token cleared.
	verified, err = s.EmailVerified(ctx, acc)
	if err != nil || !verified {
		t.Fatalf("after verify: verified=%v err=%v", verified, err)
	}

	// Reusing the same token fails (token was cleared).
	if _, err := s.VerifyEmailByToken(ctx, token, 0); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("reuse token err = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyEmailExpiredToken(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	email := "expired-" + randID() + "@x.com"
	_, _, token, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Age the token past the 24h window.
	if _, err := s.pool.Exec(ctx,
		"UPDATE users SET email_verify_sent_at = now() - interval '25 hours' WHERE email = $1", email); err != nil {
		t.Fatalf("age token: %v", err)
	}
	if _, err := s.VerifyEmailByToken(ctx, token, 0); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token err = %v, want ErrInvalidToken", err)
	}
}

func TestCreateUserAccountSeedsOwnerMembership(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, uid, _, err := s.CreateUserAccount(ctx, "owner-"+randID()+"@x.test", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	role, err := s.Membership(ctx, acc, uid)
	if err != nil || role != "owner" {
		t.Fatalf("Membership = %q, %v; want owner", role, err)
	}
	if n, _ := s.CountOwners(ctx, acc); n != 1 {
		t.Fatalf("CountOwners = %d, want 1", n)
	}
}

func TestCreateUserAccountStoresReferral(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "ref@example.com", "hash", 0, "reddit", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	_ = s.pool.QueryRow(ctx, `SELECT coalesce(referral_source,'') FROM accounts WHERE id=$1`, acc).Scan(&got)
	if got != "reddit" {
		t.Fatalf("referral = %q, want reddit", got)
	}
}

func TestListServersByAccount(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")
	acc, _, _, _ := s.CreateUserAccount(ctx, "b@x.com", "h", 0, "", "", 0)
	if _, err := s.CreateServer(ctx, Server{ID: "u1", Hostname: "u.host", Container: "mc_u1", AccountID: acc, RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateServer(ctx, Server{ID: "d1", Hostname: "d.host", Container: "mc_d1", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	mine, err := s.ListServersByAccount(ctx, acc)
	if err != nil || len(mine) != 1 || mine[0].ID != "u1" {
		t.Fatalf("scoped list = %+v %v", mine, err)
	}
}

// UserEmailVerified is the per-user flag the panel re-reads (via UserSecurity)
// so a user who verified on another device loses the verify banner.
func TestUserEmailVerifiedTracksVerification(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	email := "uev-" + randID() + "@x.com"
	_, uid, token, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil || uid == "" {
		t.Fatalf("create: %q %v", uid, err)
	}
	if v, err := s.UserEmailVerified(ctx, uid); err != nil || v {
		t.Fatalf("fresh user: verified=%v err=%v, want false", v, err)
	}
	if _, err := s.VerifyEmailByToken(ctx, token, 0); err != nil {
		t.Fatalf("VerifyEmailByToken: %v", err)
	}
	if v, err := s.UserEmailVerified(ctx, uid); err != nil || !v {
		t.Fatalf("after verify: verified=%v err=%v, want true", v, err)
	}
}
