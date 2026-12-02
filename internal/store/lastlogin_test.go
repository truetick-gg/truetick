package store

import (
	"context"
	"testing"
)

// A freshly created user has never logged in: last_login_at is NULL, which
// GetUserByEmail/GetUserByAccount must surface as a nil LastLoginAt — an
// honest "we don't know", not a fabricated timestamp (e.g. created_at).
func TestNewUserHasNoLastLoginAt(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	acc, uid, _, err := s.CreateUserAccount(ctx, "fresh-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	byEmail, err := s.GetUserByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("GetUserByAccount: %v", err)
	}
	if byEmail.LastLoginAt != nil {
		t.Fatalf("fresh user LastLoginAt = %v, want nil", byEmail.LastLoginAt)
	}
	if uid == "" {
		t.Fatal("expected a non-empty user id")
	}
}

// TouchUserLogin stamps last_login_at, and it is visible through both lookup
// paths the API layer uses (by email at login time, by account elsewhere).
func TestTouchUserLoginStampsTimestamp(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	_, _ = s.pool.Exec(ctx, "DELETE FROM users")

	email := "touch-" + randID() + "@x.com"
	acc, uid, _, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := s.TouchUserLogin(ctx, uid); err != nil {
		t.Fatalf("TouchUserLogin: %v", err)
	}

	byAccount, err := s.GetUserByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("GetUserByAccount: %v", err)
	}
	if byAccount.LastLoginAt == nil {
		t.Fatal("GetUserByAccount: LastLoginAt still nil after TouchUserLogin")
	}

	byEmail, err := s.GetUserByEmail(ctx, email)
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if byEmail.LastLoginAt == nil {
		t.Fatal("GetUserByEmail: LastLoginAt still nil after TouchUserLogin")
	}
	if !byEmail.LastLoginAt.Equal(*byAccount.LastLoginAt) {
		t.Fatalf("LastLoginAt mismatch between lookups: %v vs %v", byEmail.LastLoginAt, byAccount.LastLoginAt)
	}
}

// TouchUserLogin on an unknown user id is a no-op (0 rows affected), not an
// error — matches the UPDATE ... WHERE id = $1 semantics (:exec discards the
// row count), so callers never get a spurious failure for a stale/garbage id.
func TestTouchUserLoginUnknownUserIsNoop(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	if err := s.TouchUserLogin(ctx, "no-such-user-id"); err != nil {
		t.Fatalf("TouchUserLogin on unknown id returned an error: %v", err)
	}
}
