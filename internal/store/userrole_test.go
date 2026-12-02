package store

import (
	"context"
	"strings"
	"testing"
)

// The role column is written by hand-typed SQL on prod (runbook §9), so the
// CHECK is the only thing standing between a typo and a ghost role that ranks
// 0 and silently grants nothing. Proven against the real database, not the
// migration text.
func TestUserRoleCheckRejectsUnknownRole(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	acc := mustAccount(t, st)
	uid := "u-rolecheck"
	t.Cleanup(func() {
		_, _ = st.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid)
	})
	if _, err := st.pool.Exec(ctx,
		`INSERT INTO users (id, account_id, email, password_hash, role)
		 VALUES ($1, $2, $3, 'x', 'user')
		 ON CONFLICT (id) DO UPDATE SET role = 'user'`,
		uid, acc, uid+"@truetick.test"); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	// 'staff' is legal.
	if _, err := st.pool.Exec(ctx, `UPDATE users SET role = 'staff' WHERE id = $1`, uid); err != nil {
		t.Fatalf("role staff must be accepted: %v", err)
	}
	// A typo is not.
	_, err := st.pool.Exec(ctx, `UPDATE users SET role = 'staf' WHERE id = $1`, uid)
	if err == nil {
		t.Fatal("role 'staf' was accepted — the CHECK constraint is missing")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "users_role_check") {
		t.Fatalf("rejected by the wrong rule: %v", err)
	}

	// 'reviewer' is legal (ADR-0082): a narrow role that reviews the earn
	// queue and nothing else. Asserted against the real database, so this
	// fails until migration 0078 widens the CHECK.
	if _, err := st.pool.Exec(ctx, `UPDATE users SET role = 'reviewer' WHERE id = $1`, uid); err != nil {
		t.Fatalf("role reviewer must be accepted: %v", err)
	}
	// A typo in the NEW value is refused by the same rule.
	if _, err := st.pool.Exec(ctx, `UPDATE users SET role = 'revewer' WHERE id = $1`, uid); err == nil {
		t.Fatal("role 'revewer' was accepted — the CHECK constraint is too wide")
	}
}
