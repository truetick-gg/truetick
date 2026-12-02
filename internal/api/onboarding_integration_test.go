//go:build dbintegration

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/store"
)

// The onboarding unit tests fake the store. These run the CLI key doors against
// real Postgres, so the facts the owner gate and the key cap lean on are checked
// where they live: the owner row CreateUserAccount writes, that RemoveMember
// leaves users.account_id pointing at the account, AccountsForUser, and the
// revoked_at / last_used_at semantics of ListApiKeys, RevokeApiKey and
// ResolveApiKey.
//
// Build tag dbintegration: the gate and CI compile it in when they have a
// database. Run it by hand with
//   TEST_DATABASE_URL=... go test -tags dbintegration ./internal/api/ -run RealStore
// Each test gets its own database (isolatedDatabase,
// rename_crosslayer_integration_test.go).

// newOnboardingRealStore wires a Service whose auth, members and api-key ports
// are one real *store.Store on a fresh, migrated database.
func newOnboardingRealStore(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	ctx := context.Background()
	dsn := isolatedDatabase(t)
	if err := store.RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	st, err := store.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		st, nil, &fakeBackupStore{}, nil, nil, st, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(st)
	return svc, st
}

// realKeyState reports how many of accountID's keys are active and the names of
// the revoked ones, straight from the api_keys table.
func realKeyState(t *testing.T, st *store.Store, accountID string) (active int, revoked []string) {
	t.Helper()
	keys, err := st.ListApiKeys(context.Background(), accountID)
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	for _, k := range keys {
		if k.Revoked {
			revoked = append(revoked, k.Name)
		} else {
			active++
		}
	}
	return active, revoked
}

// TestLoginMintOwnerGateRealStore: a creator removed from their account by a
// co-owner still has users.account_id pointing at it. The password door must
// refuse them, and mint into another account once they own one.
func TestLoginMintOwnerGateRealStore(t *testing.T) {
	ctx := context.Background()
	svc, st := newOnboardingRealStore(t)

	a, err := svc.signupAndMintKey(ctx, "a@x.com", "password1", "", "cli@signup")
	if err != nil {
		t.Fatalf("signup a: %v", err)
	}
	b, err := svc.signupAndMintKey(ctx, "b@x.com", "password1", "", "cli@signup")
	if err != nil {
		t.Fatalf("signup b: %v", err)
	}
	ua, err := st.GetUserByEmail(ctx, "a@x.com")
	if err != nil {
		t.Fatal(err)
	}
	ub, err := st.GetUserByEmail(ctx, "b@x.com")
	if err != nil {
		t.Fatal(err)
	}

	// B becomes a co-owner of A's account and removes A from it.
	if err := st.AddMember(ctx, a.AccountID, ub.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RemoveMember(ctx, a.AccountID, ua.ID); err != nil {
		t.Fatal(err)
	}
	if u, err := st.GetUserByEmail(ctx, "a@x.com"); err != nil || u.AccountID != a.AccountID {
		t.Fatalf("precondition: users.account_id = %q (err=%v), want it still %q", u.AccountID, err, a.AccountID)
	}

	if _, err := svc.loginAndMintKey(ctx, "a@x.com", "password1", "cli@login"); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("removed creator: want FailedPrecondition, got %v (err=%v)", status.Code(err), err)
	}
	if active, revoked := realKeyState(t, st, a.AccountID); active != 1 || len(revoked) != 0 {
		t.Fatalf("A's old account: active=%d revoked=%v, want only the signup key — the refused login must mint nothing", active, revoked)
	}

	// Once A owns an account again (B's), the password door mints there.
	if err := st.AddMember(ctx, b.AccountID, ua.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	got, err := svc.loginAndMintKey(ctx, "a@x.com", "password1", "cli@login")
	if err != nil {
		t.Fatalf("login as owner of B's account: %v", err)
	}
	if got.AccountID != b.AccountID {
		t.Fatalf("AccountID = %q, want B's account %q", got.AccountID, b.AccountID)
	}
	auth, ok, err := st.ResolveApiKey(ctx, got.Secret)
	if err != nil || !ok || auth.AccountID != b.AccountID {
		t.Fatalf("minted key resolves to %+v (ok=%v err=%v), want account %q", auth, ok, err, b.AccountID)
	}
}

// TestMintCliKeyCapRealStore: the cap holds against real rows. At the cap the
// CLI key idle longest is revoked, and the last_used_at stamp ResolveApiKey
// writes is what keeps an older key that is still in use alive. Once hand-made
// keys alone fill the cap, the mint is refused and nothing changes.
func TestMintCliKeyCapRealStore(t *testing.T) {
	ctx := context.Background()
	svc, st := newOnboardingRealStore(t)

	c, err := svc.signupAndMintKey(ctx, "c@x.com", "password1", "", "cli@signup") // oldest CLI key
	if err != nil {
		t.Fatalf("signup: %v", err)
	}
	acc := c.AccountID
	deviceSecret, err := svc.mintCliKey(ctx, acc, "cli@device") // newer CLI key, never used
	if err != nil {
		t.Fatalf("device mint: %v", err)
	}
	for i := 0; i < maxApiKeysPerAccount-2; i++ {
		if _, _, _, err := st.CreateApiKey(ctx, acc, fmt.Sprintf("deploy-%d", i), []string{"servers:read"}); err != nil {
			t.Fatal(err)
		}
	}
	// The signup key is used now: it is the older key, but no longer the idler one.
	if _, ok, err := st.ResolveApiKey(ctx, c.Secret); err != nil || !ok {
		t.Fatalf("use signup key: ok=%v err=%v", ok, err)
	}
	if active, _ := realKeyState(t, st, acc); active != maxApiKeysPerAccount {
		t.Fatalf("precondition: %d active keys, want the cap %d", active, maxApiKeysPerAccount)
	}

	if _, err := svc.loginAndMintKey(ctx, "c@x.com", "password1", "cli@login"); err != nil {
		t.Fatalf("login at the cap: %v", err)
	}
	active, revoked := realKeyState(t, st, acc)
	if active != maxApiKeysPerAccount || len(revoked) != 1 || revoked[0] != "cli@device" {
		t.Fatalf("after login: active=%d revoked=%v, want %d active and only cli@device revoked", active, revoked, maxApiKeysPerAccount)
	}
	if _, ok, _ := st.ResolveApiKey(ctx, deviceSecret); ok {
		t.Fatal("the revoked device key still authenticates")
	}
	if _, ok, _ := st.ResolveApiKey(ctx, c.Secret); !ok {
		t.Fatal("the signup key in use was revoked instead of the idle one")
	}

	// The owner retires the CLI keys and fills the cap with keys of their own:
	// nothing is left that a CLI mint may revoke.
	keys, err := st.ListApiKeys(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if !k.Revoked && strings.HasPrefix(k.Name, "cli@") {
			if err := st.RevokeApiKey(ctx, acc, k.ID); err != nil {
				t.Fatalf("revoke %s: %v", k.Name, err)
			}
		}
	}
	for i := maxApiKeysPerAccount - 2; i < maxApiKeysPerAccount; i++ {
		if _, _, _, err := st.CreateApiKey(ctx, acc, fmt.Sprintf("deploy-%d", i), []string{"servers:read"}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = svc.loginAndMintKey(ctx, "c@x.com", "password1", "cli@login")
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("hand-made keys fill the cap: want ResourceExhausted, got %v (err=%v)", status.Code(err), err)
	}
	if active, _ := realKeyState(t, st, acc); active != maxApiKeysPerAccount {
		t.Fatalf("refused login changed the active keys: %d, want %d", active, maxApiKeysPerAccount)
	}
}
