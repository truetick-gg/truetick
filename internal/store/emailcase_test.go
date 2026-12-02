package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// Email identity is case-insensitive: "A@x.com" and "a@x.com" are one account.
// Before migration 0059 the users table had a plain UNIQUE(email) and every
// lookup was an exact match, so a user who typed his own address in a different
// case got a brand-new empty account (reported 2026-07-27).
func TestEmailIdentityIsCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	acc, _, _, err := s.CreateUserAccount(ctx, "Case@X.com", "hash1", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Stored canonically, so the address the panel/admin/notifier reads back is
	// the same string the user will type at login.
	u, err := s.GetUserByAccount(ctx, acc)
	if err != nil || u.Email != "case@x.com" {
		t.Fatalf("stored email = %q (err %v), want %q", u.Email, err, "case@x.com")
	}
	// Lookup resolves regardless of the case supplied by the caller.
	for _, probe := range []string{"case@x.com", "Case@X.com", "CASE@X.COM"} {
		got, err := s.GetUserByEmail(ctx, probe)
		if err != nil || got.AccountID != acc {
			t.Fatalf("GetUserByEmail(%q) = %+v, %v; want account %s", probe, got, err, acc)
		}
	}
	// A case variant is the same identity → second signup is rejected.
	if _, _, _, err := s.CreateUserAccount(ctx, "case@x.com", "hash2", 0, "", "", 0); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("case-variant signup err = %v, want ErrEmailTaken", err)
	}
}

// The guard has to live in the DB, not only in Go: any path that writes a user
// row (a future RPC, a manual fix on the box) must be unable to create a
// case-duplicate. Raw INSERT, bypassing CreateUserAccount entirely.
func TestUniqueEmailIndexIsCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	if _, _, _, err := s.CreateUserAccount(ctx, "dbguard@x.com", "hash", 0, "", "", 0); err != nil {
		t.Fatalf("create: %v", err)
	}
	_, err := s.pool.Exec(ctx,
		"INSERT INTO users (id, email, password_hash, account_id) VALUES ($1, $2, $3, $4)",
		randID(), "DbGuard@X.com", "hash", randID())
	if err == nil {
		t.Fatal("raw INSERT of a case-variant email succeeded; DB-level guard missing")
	}
	if !isUniqueViolation(err) {
		t.Fatalf("raw INSERT failed with %v, want a unique violation", err)
	}
}

// Migration 0059 has to HEAL the damage the bug already did, not just prevent
// more of it — and it has to do so without ever aborting, because a migration
// that fails keeps the control-plane from starting.
//
// This replays the exact prod shape (account 5362aea2… vs 9ea56699…): a
// verified, older, mixed-case row plus the empty lowercase row the user's
// second login minted. The migration's own SQL is read from the file, so the
// test can't drift away from what actually runs on the box.
func TestMigration0059ResolvesCaseDuplicates(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	// Back to the pre-0059 world: only the case-SENSITIVE UNIQUE(email) guard.
	if _, err := s.pool.Exec(ctx, "DROP INDEX IF EXISTS users_email_lower_key"); err != nil {
		t.Fatalf("drop index: %v", err)
	}
	keeper, _, _, err := s.CreateUserAccount(ctx, "dupe@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create keeper: %v", err)
	}
	// The keeper is the account the human actually uses: mixed-case, verified,
	// created first.
	if _, err := s.pool.Exec(ctx,
		"UPDATE users SET email = $1, email_verified = true, created_at = now() - interval '1 day' WHERE account_id = $2",
		"Dupe@X.com", keeper); err != nil {
		t.Fatalf("seed keeper: %v", err)
	}
	// Second signup in a different case slips past UNIQUE(email) — this is the
	// bug, reproduced.
	ghost, _, _, err := s.CreateUserAccount(ctx, "dupe@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("ghost signup should still succeed pre-index (that WAS the bug): %v", err)
	}

	applyMigrationUp(t, s, "migrations/0059_email_case_insensitive.sql")

	var keeperEmail, ghostEmail string
	if err := s.pool.QueryRow(ctx, "SELECT email FROM users WHERE account_id = $1", keeper).Scan(&keeperEmail); err != nil {
		t.Fatalf("read keeper: %v", err)
	}
	if err := s.pool.QueryRow(ctx, "SELECT email FROM users WHERE account_id = $1", ghost).Scan(&ghostEmail); err != nil {
		t.Fatalf("read ghost: %v", err)
	}
	// The account with the server and the balance keeps the address, canonicalized.
	if keeperEmail != "dupe@x.com" {
		t.Fatalf("keeper email = %q, want %q", keeperEmail, "dupe@x.com")
	}
	// The empty duplicate is parked, not deleted, and its original address is
	// still readable inside the parked value.
	if !strings.HasPrefix(ghostEmail, "dup.") || !strings.HasSuffix(ghostEmail, "dupe@x.com") {
		t.Fatalf("ghost email = %q, want a parked 'dup.<id>.<original>' value", ghostEmail)
	}
	// And the guard is in place afterwards.
	if _, _, _, err := s.CreateUserAccount(ctx, "DUPE@x.com", "hash", 0, "", "", 0); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("post-migration case-variant signup err = %v, want ErrEmailTaken", err)
	}
}

// applyMigrationUp executes the Up half of a goose migration file statement by
// statement (pgx's extended protocol refuses a multi-statement string).
func applyMigrationUp(t *testing.T, s *Store, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	up := string(raw)
	if i := strings.Index(up, "-- +goose Down"); i >= 0 {
		up = up[:i]
	}
	up = strings.Replace(up, "-- +goose Up", "", 1)
	for _, stmt := range strings.Split(up, ";") {
		if strings.TrimSpace(stripSQLComments(stmt)) == "" {
			continue
		}
		if _, err := s.pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("migration statement failed: %v\n%s", err, stmt)
		}
	}
}

func stripSQLComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// Legacy rows written before the fix keep their mixed-case address until they
// are backfilled; the token-issuing paths (verify resend, forgot-password) must
// still find them from a lowercase probe, or the mail silently never goes out.
func TestTokenLookupsFindMixedCaseLegacyRow(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	acc, _, _, err := s.CreateUserAccount(ctx, "legacy@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Force the row back to the pre-fix mixed-case shape.
	if _, err := s.pool.Exec(ctx, "UPDATE users SET email = $1 WHERE account_id = $2", "Legacy@X.com", acc); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if err := s.SetVerifyToken(ctx, "legacy@x.com", "tok-verify"); err != nil {
		t.Fatalf("SetVerifyToken: %v", err)
	}
	var token string
	if err := s.pool.QueryRow(ctx, "SELECT email_verify_token FROM users WHERE account_id = $1", acc).Scan(&token); err != nil {
		t.Fatalf("read token: %v", err)
	}
	if token != "tok-verify" {
		t.Fatalf("verify token = %q, want it written to the mixed-case row", token)
	}
	found, err := s.SetPasswordResetToken(ctx, "LEGACY@x.com", "tok-reset", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("SetPasswordResetToken: %v", err)
	}
	if !found {
		t.Fatal("reset lookup missed the mixed-case row → the user gets no reset mail")
	}
}
