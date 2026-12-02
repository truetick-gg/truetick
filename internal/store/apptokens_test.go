package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// mustCreateUser creates a real account+user (via CreateUserAccount, same as
// seedAccount) and returns the User, needed here because grants/tokens are
// bound to a user id, not just an account id.
func mustCreateUser(t *testing.T, s *Store) User {
	t.Helper()
	ctx := context.Background()
	email := "app-signin-" + randID() + "@e.com"
	accountID, userID, _, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("mustCreateUser: %v", err)
	}
	return User{ID: userID, AccountID: accountID}
}

func seedAppClient(t *testing.T, s *Store, id string, scopes string, disabled bool) {
	t.Helper()
	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO app_clients (client_id, name, allowed_scopes, disabled) VALUES ($1, $2, $3, $4)`,
		id, "Test Launcher", scopes, disabled)
	if err != nil {
		t.Fatal(err)
	}
}

func TestAppGrantRoundTrip(t *testing.T) {
	s := freshStore(t) // same helper devicecodes_test.go uses
	ctx := context.Background()
	u := mustCreateUser(t, s) // same helper; returns store.User
	seedAppClient(t, s, "test-launcher", "servers:list", false)

	if err := s.CreateAppDeviceCode(ctx, "dev1", "ABCD-1234", "test-launcher", []string{"servers:list"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	g, ok, err := s.GetPendingDeviceGrant(ctx, "ABCD-1234")
	if err != nil || !ok || g.ClientID != "test-launcher" || g.ClientName != "Test Launcher" {
		t.Fatalf("grant = %+v ok=%v err=%v", g, ok, err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "ABCD-1234", u.ID); err != nil {
		t.Fatal(err)
	}
	st, secret, err := s.PollDeviceCode(ctx, "dev1")
	if err != nil || st != "approved" || !strings.HasPrefix(secret, "tta_") {
		t.Fatalf("poll = %q %q %v", st, secret, err)
	}
	auth, ok, err := s.ResolveAppToken(ctx, secret)
	if err != nil || !ok || auth.UserID != u.ID || auth.ClientID != "test-launcher" || len(auth.Scopes) != 1 {
		t.Fatalf("resolve = %+v ok=%v err=%v", auth, ok, err)
	}
	toks, _ := s.ListAppTokens(ctx, u.ID)
	if len(toks) != 1 {
		t.Fatalf("tokens = %d", len(toks))
	}
	if err := s.RevokeAppToken(ctx, toks[0].ID, "someone-else"); !errors.Is(err, ErrApiKeyNotFound) {
		t.Fatalf("cross-user revoke err = %v", err)
	}
	if err := s.RevokeAppToken(ctx, toks[0].ID, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ResolveAppToken(ctx, secret); ok {
		t.Fatal("revoked token still resolves")
	}
}

func TestCliApproveRefusesAppCode(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	u := mustCreateUser(t, s)
	seedAppClient(t, s, "test-launcher", "servers:list", false)
	if err := s.CreateAppDeviceCode(ctx, "dev2", "WXYZ-0000", "test-launcher", []string{"servers:list"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasPendingDeviceCode(ctx, "WXYZ-0000"); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("CLI pending probe sees an app code")
	}
	if err := s.ApproveDeviceCode(ctx, "WXYZ-0000", u.AccountID, "ttk_x"); !errors.Is(err, ErrDeviceCodeNotFound) {
		t.Fatalf("CLI approve of app code err = %v", err)
	}
}

func TestResolveAppTokenDisabledClient(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	u := mustCreateUser(t, s)
	seedAppClient(t, s, "off-launcher", "servers:list", false)
	if err := s.CreateAppDeviceCode(ctx, "dev3", "QQQQ-1111", "off-launcher", []string{"servers:list"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "QQQQ-1111", u.ID); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.PollDeviceCode(ctx, "dev3")
	if err != nil {
		t.Fatal(err)
	}
	// Confirm the token resolves normally BEFORE the client is disabled —
	// otherwise a false negative below (e.g. a typo'd secret) would look
	// identical to the disabled-client rejection it's meant to prove.
	if _, ok, err := s.ResolveAppToken(ctx, secret); err != nil || !ok {
		t.Fatalf("resolve before disable: ok=%v err=%v", ok, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_clients SET disabled = true WHERE client_id = 'off-launcher'`); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ResolveAppToken(ctx, secret); ok {
		t.Fatal("token of a disabled client still resolves")
	}
}

func TestDenyAppGrant(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	seedAppClient(t, s, "test-launcher", "servers:list", false)
	if err := s.CreateAppDeviceCode(ctx, "dev4", "DENY-0001", "test-launcher", []string{"servers:list"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.DenyDeviceCode(ctx, "DENY-0001"); err != nil {
		t.Fatal(err)
	}
	st, _, err := s.PollDeviceCode(ctx, "dev4")
	if err != nil {
		t.Fatal(err)
	}
	if st != "denied" {
		t.Fatalf("status = %q", st)
	}
}

// TestApproveAppDeviceCodeScopeIntersection covers the re-intersection
// ApproveAppDeviceCode does against the client's CURRENT allowed_scopes (not
// the scopes recorded at device/start time): a grant can only ever narrow,
// and if the client was narrowed to nothing the caller wanted, approval must
// fail closed (ErrAppScope) rather than mint an empty-scope token.
func TestApproveAppDeviceCodeScopeIntersection(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	u := mustCreateUser(t, s)
	seedAppClient(t, s, "test-launcher", "servers:list", false)

	// First code: requested scopes are a superset of what the client allows —
	// approval must narrow to exactly the intersection.
	if err := s.CreateAppDeviceCode(ctx, "dev-scope-1", "SCOP-0001", "test-launcher", []string{"servers:list", "servers:write"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "SCOP-0001", u.ID); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.PollDeviceCode(ctx, "dev-scope-1")
	if err != nil {
		t.Fatal(err)
	}
	auth, ok, err := s.ResolveAppToken(ctx, secret)
	if err != nil || !ok {
		t.Fatalf("resolve: ok=%v err=%v", ok, err)
	}
	if len(auth.Scopes) != 1 || auth.Scopes[0] != "servers:list" {
		t.Fatalf("scopes = %v, want exactly [servers:list]", auth.Scopes)
	}

	// Second code, same client: narrow allowed_scopes to something disjoint
	// from what was requested BEFORE approving — the intersection is now
	// empty, so approval must refuse and leave no orphan token.
	if err := s.CreateAppDeviceCode(ctx, "dev-scope-2", "SCOP-0002", "test-launcher", []string{"servers:list", "servers:write"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_clients SET allowed_scopes = 'other' WHERE client_id = 'test-launcher'`); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "SCOP-0002", u.ID); !errors.Is(err, ErrAppScope) {
		t.Fatalf("approve after narrowing err = %v, want ErrAppScope", err)
	}
	toks, err := s.ListAppTokens(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 {
		t.Fatalf("tokens = %d, want 1 (unchanged — the refused approval minted nothing)", len(toks))
	}
}

// TestApproveAppDeviceCodeDisabledClient covers the client being disabled
// AFTER device/start but BEFORE the user approves: approval must refuse
// (ErrAppClientUnknown) and mint no token, even though the grant itself is
// still pending and unexpired.
func TestApproveAppDeviceCodeDisabledClient(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	u := mustCreateUser(t, s)
	seedAppClient(t, s, "test-launcher", "servers:list", false)
	if err := s.CreateAppDeviceCode(ctx, "dev-disable", "DSBL-0001", "test-launcher", []string{"servers:list"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_clients SET disabled = true WHERE client_id = 'test-launcher'`); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "DSBL-0001", u.ID); !errors.Is(err, ErrAppClientUnknown) {
		t.Fatalf("approve of disabled client err = %v, want ErrAppClientUnknown", err)
	}
	toks, err := s.ListAppTokens(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 0 {
		t.Fatalf("tokens = %d, want 0 (no token minted for a disabled client)", len(toks))
	}
}

// TestApproveAppDeviceCodeSingleUse covers the single-use guard on the grant
// itself: a second approve of the same already-approved user_code must not
// mint a second, orphaned token.
func TestApproveAppDeviceCodeSingleUse(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	u := mustCreateUser(t, s)
	seedAppClient(t, s, "test-launcher", "servers:list", false)
	if err := s.CreateAppDeviceCode(ctx, "dev-single", "SNGL-0001", "test-launcher", []string{"servers:list"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "SNGL-0001", u.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "SNGL-0001", u.ID); !errors.Is(err, ErrDeviceCodeNotFound) {
		t.Fatalf("second approve err = %v, want ErrDeviceCodeNotFound", err)
	}
	toks, err := s.ListAppTokens(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 {
		t.Fatalf("tokens = %d, want exactly 1 (no orphan from the second approve)", len(toks))
	}
}

// TestAppApproveAndDenyRefuseCliCode is the reverse of
// TestCliApproveRefusesAppCode: the app-grant path (ApproveAppDeviceCode,
// DenyDeviceCode) must not be able to touch a plain CLI code (client_id
// NULL) either. Both are fenced (LockPendingAppGrant/DenyAppDeviceCode
// require client_id IS NOT NULL), so a CLI code looks unknown to them.
func TestAppApproveAndDenyRefuseCliCode(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if err := s.CreateDeviceCode(ctx, "dev-cli", "CLIC-0001", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveAppDeviceCode(ctx, "CLIC-0001", "irrelevant-user"); !errors.Is(err, ErrDeviceCodeNotFound) {
		t.Fatalf("app-approve of CLI code err = %v, want ErrDeviceCodeNotFound", err)
	}
	if err := s.DenyDeviceCode(ctx, "CLIC-0001"); !errors.Is(err, ErrDeviceCodeNotFound) {
		t.Fatalf("app-deny of CLI code err = %v, want ErrDeviceCodeNotFound", err)
	}
}
