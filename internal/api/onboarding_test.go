package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/store"
)

// onboardingHarness bundles a Service with its fake auth/key/member stores so
// tests can reach in to configure errors and assert side-effects.
type onboardingHarness struct {
	*Service
	fakeAuth    *fakeAuth
	fakeKeys    *fakeApiKeys
	fakeMembers *fakeMembers
}

// ownerOnSignup is fakeAuth plus the one side effect of store.CreateUserAccount
// the plain fake leaves out: the new user becomes the owner of the new account
// in the same transaction (store/users.go, ADR-0025). The CLI login door reads
// that membership row, so a signup-then-login test needs it to exist.
type ownerOnSignup struct {
	*fakeAuth
	members *fakeMembers
}

func (a *ownerOnSignup) CreateUserAccount(ctx context.Context, email, hash string, signupCreditMicros int64, referralSource, referralCode string, maxPerReferrer int) (string, string, string, error) {
	acc, uid, token, err := a.fakeAuth.CreateUserAccount(ctx, email, hash, signupCreditMicros, referralSource, referralCode, maxPerReferrer)
	if err == nil {
		_ = a.members.AddMember(ctx, acc, uid, "owner")
	}
	return acc, uid, token, err
}

// newOnboardingTestService creates a minimal Service wired with fakeAuth,
// fakeApiKeys and fakeMembers for onboarding helper tests. No mailer, so
// sendVerification is a no-op. The Service has no admin, catalog, or mods
// dependencies — none of the three helpers touch those.
func newOnboardingTestService(t *testing.T) *onboardingHarness {
	t.Helper()
	fa := &fakeAuth{users: map[string]store.User{}}
	fk := &fakeApiKeys{}
	fm := &fakeMembers{}
	svc := NewService(
		&fakeCache{m: map[string]store.Server{}},
		&fakeCtl{},
		&fakeBilling{},
		&fakeProv{},
		&fakeMetrics{},
		&ownerOnSignup{fakeAuth: fa, members: fm},
		nil, // mods
		&fakeBackupStore{},
		nil, // catalog
		nil, // admin
		fm,
		0, 0,
		100, // signupCreditMicros (non-zero to verify forwarding)
		"", nil, nil,
		false, "", nil,
		0,
		&fakeRouter{},
	)
	svc.SetApiKeys(fk)
	return &onboardingHarness{Service: svc, fakeAuth: fa, fakeKeys: fk, fakeMembers: fm}
}

// ownerOf records userID as an owner of accountID: the account_members row
// store.CreateUserAccount writes next to every users row. Tests that seed
// fakeAuth.users directly add it by hand; leaving it out models a creator who
// was later removed from their home account.
func (h *onboardingHarness) ownerOf(accountID, userID string) {
	_ = h.fakeMembers.AddMember(context.Background(), accountID, userID, "owner")
}

// seedLoginUser stores a users row whose password is "password1" and whose home
// account (users.account_id) is homeAccount. It writes no membership row —
// each test states the memberships it needs.
func (h *onboardingHarness) seedLoginUser(t *testing.T, email, userID, homeAccount string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("password1"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	h.fakeAuth.users[email] = store.User{ID: userID, Email: email, PasswordHash: string(hash), AccountID: homeAccount}
}

// ── signupAndMintKey ──────────────────────────────────────────────────────────

func TestSignupAndMintKeyHappy(t *testing.T) {
	h := newOnboardingTestService(t)
	got, err := h.signupAndMintKey(context.Background(), "u@x.com", "password1", "reddit", "cli@signup")
	if err != nil {
		t.Fatalf("signupAndMintKey: %v", err)
	}
	if got.Secret == "" {
		t.Fatal("Secret is empty")
	}
	if got.AccountID == "" {
		t.Fatal("AccountID is empty")
	}
	if got.Email != "u@x.com" {
		t.Fatalf("Email = %q, want u@x.com", got.Email)
	}
	if got.EmailVerified {
		t.Fatal("EmailVerified must be false for a freshly created account")
	}
	// The key must have been minted with the full AllScopes set.
	if len(h.fakeKeys.lastScopes) != len(AllScopes) {
		t.Fatalf("minted scopes = %v, want AllScopes (%v)", h.fakeKeys.lastScopes, AllScopes)
	}
	for i, sc := range AllScopes {
		if h.fakeKeys.lastScopes[i] != sc {
			t.Fatalf("scope[%d] = %q, want %q", i, h.fakeKeys.lastScopes[i], sc)
		}
	}
}

func TestSignupAndMintKeyTakenEmail(t *testing.T) {
	h := newOnboardingTestService(t)
	// Pre-seed the email so the next signup sees it as taken.
	h.fakeAuth.users["u@x.com"] = store.User{
		ID: "u1", Email: "u@x.com", AccountID: "acct_u@x.com",
	}
	_, err := h.signupAndMintKey(context.Background(), "u@x.com", "password1", "", "cli")
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("taken email: want AlreadyExists, got %v (err=%v)", status.Code(err), err)
	}
}

func TestSignupAndMintKeyShortPassword(t *testing.T) {
	h := newOnboardingTestService(t)
	_, err := h.signupAndMintKey(context.Background(), "u@x.com", "short", "", "cli")
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("short password: want InvalidArgument, got %v (err=%v)", status.Code(err), err)
	}
}

func TestSignupAndMintKeyInvalidEmail(t *testing.T) {
	h := newOnboardingTestService(t)
	_, err := h.signupAndMintKey(context.Background(), "notanemail", "password1", "", "cli")
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid email: want InvalidArgument, got %v (err=%v)", status.Code(err), err)
	}
}

// ── loginAndMintKey ───────────────────────────────────────────────────────────

func TestLoginAndMintKeyHappy(t *testing.T) {
	h := newOnboardingTestService(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("password1"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	h.fakeAuth.users["u@x.com"] = store.User{
		ID:            "u1",
		Email:         "u@x.com",
		PasswordHash:  string(hash),
		AccountID:     "acct_u1",
		Role:          "user",
		EmailVerified: true, // carry the real value through
	}
	h.ownerOf("acct_u1", "u1")

	got, err := h.loginAndMintKey(context.Background(), "u@x.com", "password1", "my-key")
	if err != nil {
		t.Fatalf("loginAndMintKey: %v", err)
	}
	if got.Secret == "" {
		t.Fatal("Secret is empty")
	}
	if got.AccountID != "acct_u1" {
		t.Fatalf("AccountID = %q, want acct_u1", got.AccountID)
	}
	if !got.EmailVerified {
		t.Fatal("EmailVerified should mirror the user's stored value (true)")
	}
	// Also assert AllScopes were forwarded.
	if len(h.fakeKeys.lastScopes) != len(AllScopes) {
		t.Fatalf("minted scopes = %v, want AllScopes", h.fakeKeys.lastScopes)
	}
}

func TestLoginAndMintKeyWrongPassword(t *testing.T) {
	h := newOnboardingTestService(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("password1"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	h.fakeAuth.users["u@x.com"] = store.User{
		ID: "u1", Email: "u@x.com", PasswordHash: string(hash), AccountID: "acct_u1",
	}

	_, err = h.loginAndMintKey(context.Background(), "u@x.com", "WRONG", "cli")
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong password: want Unauthenticated, got %v (err=%v)", status.Code(err), err)
	}
}

// TestLoginAndMintKeyUnknownUser verifies no enumeration: missing user returns the
// same Unauthenticated code as a wrong password.
func TestLoginAndMintKeyUnknownUser(t *testing.T) {
	h := newOnboardingTestService(t)
	// users map is empty; any email is unknown.
	_, err := h.loginAndMintKey(context.Background(), "nobody@x.com", "password1", "cli")
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unknown user: want Unauthenticated, got %v (err=%v)", status.Code(err), err)
	}
}

// TestLoginAndMintKeyStampsLastLoginAt proves the CLI/onboarding login door —
// the second successful-authentication path in this service, alongside the
// RPC Login — also stamps last_login_at. Missing this door would make the
// rebalance signal blind to every owner who only ever uses the CLI/dev-cli.
func TestLoginAndMintKeyStampsLastLoginAt(t *testing.T) {
	h := newOnboardingTestService(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("password1"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	h.fakeAuth.users["u@x.com"] = store.User{
		ID: "u1", Email: "u@x.com", PasswordHash: string(hash), AccountID: "acct_u1",
	}
	h.ownerOf("acct_u1", "u1")
	if _, err := h.loginAndMintKey(context.Background(), "u@x.com", "password1", "cli"); err != nil {
		t.Fatalf("loginAndMintKey: %v", err)
	}
	if len(h.fakeAuth.touchedLogins) != 1 || h.fakeAuth.touchedLogins[0] != "u1" {
		t.Fatalf("touchedLogins = %v, want [u1]", h.fakeAuth.touchedLogins)
	}
}

// TestLoginAndMintKeyWrongPasswordDoesNotStamp mirrors
// TestFailedLoginDoesNotStampLastLoginAt for the CLI/onboarding door.
func TestLoginAndMintKeyWrongPasswordDoesNotStamp(t *testing.T) {
	h := newOnboardingTestService(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("password1"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	h.fakeAuth.users["u@x.com"] = store.User{
		ID: "u1", Email: "u@x.com", PasswordHash: string(hash), AccountID: "acct_u1",
	}
	if _, err := h.loginAndMintKey(context.Background(), "u@x.com", "WRONG", "cli"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong password: want Unauthenticated, got %v (err=%v)", status.Code(err), err)
	}
	if len(h.fakeAuth.touchedLogins) != 0 {
		t.Fatalf("touchedLogins = %v, want none after a failed CLI login", h.fakeAuth.touchedLogins)
	}
}

// ── loginAndMintKey: owner-only (finding api-02) ──────────────────────────────

// TestLoginMintRefusedForRemovedCreator: the password door mints an
// owner-equivalent key (actor-kind=account, AllScopes), so it must refuse a user
// who owns no account. users.account_id — the "home" account — never changes
// when a co-owner removes or demotes the account's creator; only the
// account_members row does. Minting on the home account therefore handed a
// removed creator full owner power back with one curl. Every case must refuse
// with FailedPrecondition and never reach CreateApiKey.
func TestLoginMintRefusedForRemovedCreator(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		seed func(h *onboardingHarness)
	}{
		{"removed from home by a co-owner", func(h *onboardingHarness) {
			h.ownerOf("acct_home", "u_coowner") // the co-owner who removed them; u1 has no row
		}},
		{"demoted to member at home", func(h *onboardingHarness) {
			_ = h.fakeMembers.AddMember(ctx, "acct_home", "u1", "member")
		}},
		{"demoted to limited at home", func(h *onboardingHarness) {
			_ = h.fakeMembers.AddMember(ctx, "acct_home", "u1", "limited")
		}},
		{"member of another account, owner of none", func(h *onboardingHarness) {
			_ = h.fakeMembers.AddMember(ctx, "acct_friend", "u1", "member")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newOnboardingTestService(t)
			h.seedLoginUser(t, "a@x.com", "u1", "acct_home")
			tc.seed(h)

			got, err := h.loginAndMintKey(ctx, "a@x.com", "password1", "cli@login")
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v (err=%v, minted=%+v)", status.Code(err), err, got)
			}
			if h.fakeKeys.lastScopes != nil || len(h.fakeKeys.keys) != 0 {
				t.Fatalf("CreateApiKey ran for a user who owns no account: keys=%+v", h.fakeKeys.keys)
			}
		})
	}
}

// TestLoginMintUsesOwnedAccount: a creator demoted at home who still owns
// another account gets the key for the account they own, and the response names
// that account — never the home one they no longer control.
func TestLoginMintUsesOwnedAccount(t *testing.T) {
	ctx := context.Background()
	h := newOnboardingTestService(t)
	h.seedLoginUser(t, "a@x.com", "u1", "acct_home")
	_ = h.fakeMembers.AddMember(ctx, "acct_home", "u1", "member")
	h.ownerOf("acct_team", "u1")

	got, err := h.loginAndMintKey(ctx, "a@x.com", "password1", "cli@login")
	if err != nil {
		t.Fatalf("loginAndMintKey: %v", err)
	}
	if got.AccountID != "acct_team" {
		t.Fatalf("AccountID = %q, want acct_team (the account the user owns)", got.AccountID)
	}
	if len(h.fakeKeys.keys) != 1 || h.fakeKeys.keys[0].AccountID != "acct_team" {
		t.Fatalf("minted keys = %+v, want exactly one key on acct_team", h.fakeKeys.keys)
	}
}

// ── mintCliKey: the per-account key cap (finding api-05) ──────────────────────

// capBase is the fixed instant the cap fixtures count hours from.
var capBase = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

// addKey seeds one active key on accountID, created createdHour hours after
// capBase and last used usedHour hours after it; usedHour < 0 means never used.
func (h *onboardingHarness) addKey(accountID, id, name string, createdHour, usedHour int) {
	k := store.ApiKey{
		ID: id, AccountID: accountID, Name: name, Prefix: "ttk_" + id, Scopes: AllScopes,
		CreatedAt: capBase.Add(time.Duration(createdHour) * time.Hour),
	}
	if usedHour >= 0 {
		used := capBase.Add(time.Duration(usedHour) * time.Hour)
		k.LastUsedAt = &used
	}
	h.fakeKeys.keys = append(h.fakeKeys.keys, k)
}

// keyState reports how many of accountID's keys are active and, sorted, the ids
// of the revoked ones.
func (h *onboardingHarness) keyState(accountID string) (active int, revoked []string) {
	for _, k := range h.fakeKeys.keys {
		if k.AccountID != accountID {
			continue
		}
		if k.Revoked {
			revoked = append(revoked, k.ID)
		} else {
			active++
		}
	}
	sort.Strings(revoked)
	return active, revoked
}

// TestMintCliKeyRespectsCap: every CLI login and every device approval mints a
// key, and mintCliKey skipped the active-key cap the CreateApiKey RPC enforces,
// so CLI keys piled up without bound. At the cap a CLI mint now revokes the
// stalest CLI-minted key to make room, so CLI mints no longer take the account
// past the cap, apart from the race makeRoomForCliKey describes. The owner's own
// keys are never touched, even older ones.
//
// This does not free a slot for the dashboard. Once CLI keys fill the cap, the
// CreateApiKey RPC still refuses a named key until the owner revokes a key: the
// RPC only counts active keys and revokes nothing (apikeys.go).
func TestMintCliKeyRespectsCap(t *testing.T) {
	h := newOnboardingTestService(t)
	// Hand-made keys are the oldest on the account (hours 0..19), so "revoke
	// the oldest key" regardless of name would hit one of them.
	for i := 0; i < maxApiKeysPerAccount-5; i++ {
		h.addKey("acct", fmt.Sprintf("hand-%d", i), fmt.Sprintf("deploy-%d", i), i, -1)
	}
	h.addKey("acct", "cli-a", "cli@login", 100, -1)
	h.addKey("acct", "cli-b", "cli@device", 90, -1) // the stalest CLI key
	h.addKey("acct", "cli-c", "cli@login", 110, -1)
	h.addKey("acct", "cli-d", "cli@signup", 95, -1)
	h.addKey("acct", "cli-e", "cli@device", 120, -1)

	secret, err := h.mintCliKey(context.Background(), "acct", "cli@login")
	if err != nil {
		t.Fatalf("mintCliKey at the cap: %v", err)
	}
	if secret == "" {
		t.Fatal("mintCliKey returned an empty secret")
	}
	active, revoked := h.keyState("acct")
	if len(revoked) != 1 || revoked[0] != "cli-b" {
		t.Fatalf("revoked = %v, want [cli-b] (the stalest CLI key)", revoked)
	}
	if active != maxApiKeysPerAccount {
		t.Fatalf("active keys after the mint = %d, want %d (the cap)", active, maxApiKeysPerAccount)
	}
}

// TestMintCliKeyRevokesLongestIdleCliKey: "stalest" is judged by last use, not
// by creation. A CLI key minted long ago but still in use (a CI secret, a
// workstation) outranks a newer key nobody has used since it was minted.
func TestMintCliKeyRevokesLongestIdleCliKey(t *testing.T) {
	h := newOnboardingTestService(t)
	for i := 0; i < maxApiKeysPerAccount-2; i++ {
		h.addKey("acct", fmt.Sprintf("hand-%d", i), fmt.Sprintf("deploy-%d", i), i, -1)
	}
	h.addKey("acct", "cli-busy", "cli@login", 50, 500) // oldest CLI key, last used at hour 500
	h.addKey("acct", "cli-idle", "cli@device", 60, -1) // newer, never used since it was minted

	if _, err := h.mintCliKey(context.Background(), "acct", "cli@login"); err != nil {
		t.Fatalf("mintCliKey: %v", err)
	}
	if _, revoked := h.keyState("acct"); len(revoked) != 1 || revoked[0] != "cli-idle" {
		t.Fatalf("revoked = %v, want [cli-idle]: the key still in use must survive", revoked)
	}
}

// TestMintCliKeyRefusedWhenHandMadeKeysFillCap: when keys the owner made in the
// dashboard fill the cap, mintCliKey has nothing it may revoke. It refuses with
// the RPC's own cap error and changes nothing. A dashboard key named plain "cli"
// is the owner's, not a CLI-minted one.
func TestMintCliKeyRefusedWhenHandMadeKeysFillCap(t *testing.T) {
	h := newOnboardingTestService(t)
	h.addKey("acct", "hand-cli", "cli", 0, -1)
	for i := 1; i < maxApiKeysPerAccount; i++ {
		h.addKey("acct", fmt.Sprintf("hand-%d", i), fmt.Sprintf("deploy-%d", i), i, -1)
	}

	_, err := h.mintCliKey(context.Background(), "acct", "cli@device")
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want ResourceExhausted, got %v (err=%v)", status.Code(err), err)
	}
	active, revoked := h.keyState("acct")
	if len(revoked) != 0 || active != maxApiKeysPerAccount || h.fakeKeys.lastScopes != nil {
		t.Fatalf("refused mint changed keys: active=%d revoked=%v created=%v", active, revoked, h.fakeKeys.lastScopes != nil)
	}
}

// TestMintCliKeyBringsOverCapAccountUnderCap: an account that piled up CLI keys
// while mintCliKey ignored the cap is trimmed on its next CLI mint. The stalest
// CLI keys are revoked until the new key fits under the cap.
func TestMintCliKeyBringsOverCapAccountUnderCap(t *testing.T) {
	h := newOnboardingTestService(t)
	for i := 0; i < maxApiKeysPerAccount+5; i++ {
		h.addKey("acct", fmt.Sprintf("cli-%02d", i), "cli@login", i, -1)
	}

	if _, err := h.mintCliKey(context.Background(), "acct", "cli@login"); err != nil {
		t.Fatalf("mintCliKey over the cap: %v", err)
	}
	active, revoked := h.keyState("acct")
	want := []string{"cli-00", "cli-01", "cli-02", "cli-03", "cli-04", "cli-05"}
	if strings.Join(revoked, ",") != strings.Join(want, ",") {
		t.Fatalf("revoked = %v, want the six stalest %v", revoked, want)
	}
	if active != maxApiKeysPerAccount {
		t.Fatalf("active keys after the mint = %d, want %d (the cap)", active, maxApiKeysPerAccount)
	}
}

// TestMintCliKeyBelowCapRevokesNothing: below the cap a mint revokes nothing,
// and keys revoked earlier hold no slot.
func TestMintCliKeyBelowCapRevokesNothing(t *testing.T) {
	h := newOnboardingTestService(t)
	for i := 0; i < maxApiKeysPerAccount-1; i++ {
		h.addKey("acct", fmt.Sprintf("cli-%02d", i), "cli@login", i, -1)
	}
	for i := 0; i < 3; i++ {
		h.addKey("acct", fmt.Sprintf("gone-%d", i), "cli@login", 100+i, -1)
		h.fakeKeys.keys[len(h.fakeKeys.keys)-1].Revoked = true
	}

	if _, err := h.mintCliKey(context.Background(), "acct", "cli@login"); err != nil {
		t.Fatalf("mintCliKey below the cap: %v", err)
	}
	active, revoked := h.keyState("acct")
	if strings.Join(revoked, ",") != "gone-0,gone-1,gone-2" || active != maxApiKeysPerAccount {
		t.Fatalf("revoked = %v, active = %d; want only the 3 earlier revocations and %d active", revoked, active, maxApiKeysPerAccount)
	}
}

// concurrentlyRevokedKeys answers every revoke the way the store does when a
// concurrent CLI login already revoked the same stale key: ErrApiKeyNotFound.
type concurrentlyRevokedKeys struct{ *fakeApiKeys }

func (c concurrentlyRevokedKeys) RevokeApiKey(ctx context.Context, accountID, id string) error {
	_ = c.fakeApiKeys.RevokeApiKey(ctx, accountID, id)
	return store.ErrApiKeyNotFound
}

// TestMintCliKeyToleratesConcurrentRevoke: two logins at the cap can pick the
// same stale key. The one that loses the race gets ErrApiKeyNotFound, but the
// slot is free either way, so its login must still go through.
func TestMintCliKeyToleratesConcurrentRevoke(t *testing.T) {
	h := newOnboardingTestService(t)
	for i := 0; i < maxApiKeysPerAccount; i++ {
		h.addKey("acct", fmt.Sprintf("cli-%02d", i), "cli@login", i, -1)
	}
	h.SetApiKeys(concurrentlyRevokedKeys{h.fakeKeys})

	if _, err := h.mintCliKey(context.Background(), "acct", "cli@login"); err != nil {
		t.Fatalf("mintCliKey after a concurrently revoked key: %v", err)
	}
}

// TestMintCliKeyRevokesTheOnlyCliKeyAtCap: the boundary where there are just
// enough CLI keys. The owner's keys fill all but one slot and a single CLI key
// holds the last one. The mint must revoke that key and go through, not refuse
// as if there were nothing to free.
func TestMintCliKeyRevokesTheOnlyCliKeyAtCap(t *testing.T) {
	h := newOnboardingTestService(t)
	for i := 0; i < maxApiKeysPerAccount-1; i++ {
		h.addKey("acct", fmt.Sprintf("hand-%d", i), fmt.Sprintf("deploy-%d", i), i, -1)
	}
	h.addKey("acct", "cli-only", "cli@device", 100, -1)

	if _, err := h.mintCliKey(context.Background(), "acct", "cli@login"); err != nil {
		t.Fatalf("mintCliKey with one CLI key at the cap: %v", err)
	}
	active, revoked := h.keyState("acct")
	if len(revoked) != 1 || revoked[0] != "cli-only" {
		t.Fatalf("revoked = %v, want [cli-only]", revoked)
	}
	if active != maxApiKeysPerAccount {
		t.Fatalf("active keys after the mint = %d, want %d (the cap)", active, maxApiKeysPerAccount)
	}
}

// TestMintCliKeyNamesEveryKeyUnderCliPrefix: makeRoomForCliKey revokes only keys
// named under cliKeyPrefix. A key mintCliKey made under any other name would
// take up one of the account's slots until the owner found and revoked it. An
// empty or bare name is put under the prefix, and a prefixed one is kept as
// given. Either way, the key is the one revoked when a later CLI mint needs its
// slot.
func TestMintCliKeyNamesEveryKeyUnderCliPrefix(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "cli@cli"},
		{"cli", "cli@cli"},
		{"ci-runner", "cli@ci-runner"},
		{"cli@device", "cli@device"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%q", tc.in), func(t *testing.T) {
			ctx := context.Background()
			h := newOnboardingTestService(t)
			if _, err := h.mintCliKey(ctx, "acct", tc.in); err != nil {
				t.Fatalf("mintCliKey(%q): %v", tc.in, err)
			}
			first := h.fakeKeys.keys[0]
			if first.Name != tc.want {
				t.Fatalf("minted name = %q, want %q", first.Name, tc.want)
			}
			for i := 1; i < maxApiKeysPerAccount; i++ {
				h.addKey("acct", fmt.Sprintf("hand-%d", i), fmt.Sprintf("deploy-%d", i), i, -1)
			}
			if _, err := h.mintCliKey(ctx, "acct", "cli@login"); err != nil {
				t.Fatalf("mint at the cap: %v (the key minted as %q is not revocable)", err, tc.in)
			}
			if _, revoked := h.keyState("acct"); len(revoked) != 1 || revoked[0] != first.ID {
				t.Fatalf("revoked = %v, want [%s], the key minted as %q", revoked, first.ID, tc.in)
			}
		})
	}
}

// TestMintCliKeyLogsEachRevocation: revoked_at looks the same whether the owner
// or the platform revoked a key. When a customer's CI key starts returning 401
// because newer CLI logins pushed it out, the log is the only trail. Every key
// this mint revokes gets a line; a key a concurrent mint revoked first (the
// not-found answer) does not, because this mint did not revoke it.
func TestMintCliKeyLogsEachRevocation(t *testing.T) {
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })

	h := newOnboardingTestService(t)
	for i := 0; i < maxApiKeysPerAccount+1; i++ { // one over the cap: two must go
		h.addKey("acct", fmt.Sprintf("cli-%02d", i), "cli@login", i, -1)
	}
	if _, err := h.mintCliKey(context.Background(), "acct", "cli@login"); err != nil {
		t.Fatalf("mintCliKey: %v", err)
	}
	for _, id := range []string{"cli-00", "cli-01"} {
		if !strings.Contains(logged.String(), fmt.Sprintf("revoked idle key %q", id)) {
			t.Fatalf("no log line for the revoked key %s; log:\n%s", id, logged.String())
		}
	}
	if strings.Contains(logged.String(), `"cli-02"`) {
		t.Fatalf("a key that stayed active was logged; log:\n%s", logged.String())
	}

	logged.Reset()
	h.SetApiKeys(concurrentlyRevokedKeys{h.fakeKeys})
	if _, err := h.mintCliKey(context.Background(), "acct", "cli@login"); err != nil {
		t.Fatalf("mintCliKey after a concurrent revoke: %v", err)
	}
	if strings.Contains(logged.String(), "revoked idle key") {
		t.Fatalf("logged a revocation a concurrent mint made; log:\n%s", logged.String())
	}
}

// accountsForUserFails is fakeMembers whose AccountsForUser read fails.
type accountsForUserFails struct{ *fakeMembers }

func (accountsForUserFails) AccountsForUser(context.Context, string) ([]store.AccountMembership, error) {
	return nil, errors.New("db down")
}

// TestLoginMintMembershipReadErrorsMintNothing: the owner gate makes two reads,
// the role at home and then the accounts the user belongs to. If either read
// fails, that is an internal error and not a guess. No key is minted, not even
// on an account the user does own.
func TestLoginMintMembershipReadErrorsMintNothing(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		seed func(h *onboardingHarness)
	}{
		{"role at home unreadable", func(h *onboardingHarness) {
			h.ownerOf("acct_home", "u1")
			h.ownerOf("acct_team", "u1")
			h.fakeMembers.membershipErr = errors.New("db down")
		}},
		{"account list unreadable", func(h *onboardingHarness) {
			_ = h.fakeMembers.AddMember(ctx, "acct_home", "u1", "member")
			h.ownerOf("acct_team", "u1")
			h.members = accountsForUserFails{h.fakeMembers}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newOnboardingTestService(t)
			h.seedLoginUser(t, "a@x.com", "u1", "acct_home")
			tc.seed(h)

			got, err := h.loginAndMintKey(ctx, "a@x.com", "password1", "cli@login")
			if status.Code(err) != codes.Internal {
				t.Fatalf("want Internal, got %v (err=%v, minted=%+v)", status.Code(err), err, got)
			}
			if h.fakeKeys.lastScopes != nil || len(h.fakeKeys.keys) != 0 {
				t.Fatalf("CreateApiKey ran after a failed membership read: keys=%+v", h.fakeKeys.keys)
			}
		})
	}
}

// listKeysFails is fakeApiKeys whose ListApiKeys read fails.
type listKeysFails struct{ *fakeApiKeys }

func (listKeysFails) ListApiKeys(context.Context, string) ([]store.ApiKey, error) {
	return nil, errors.New("db down")
}

// revokeKeyFails is fakeApiKeys whose RevokeApiKey fails with an error other
// than the not-found a concurrent revoke produces.
type revokeKeyFails struct{ *fakeApiKeys }

func (revokeKeyFails) RevokeApiKey(context.Context, string, string) error {
	return errors.New("db down")
}

// TestMintCliKeyStoreErrorsMintNothing: if the cap check cannot count the keys
// or cannot revoke a stale one, it cannot tell whether the new key fits. The
// mint fails with an internal error and CreateApiKey never runs, so a store
// failure never lets the account grow past the cap.
func TestMintCliKeyStoreErrorsMintNothing(t *testing.T) {
	cases := []struct {
		name string
		wrap func(*fakeApiKeys) ApiKeys
	}{
		{"key list unreadable", func(f *fakeApiKeys) ApiKeys { return listKeysFails{f} }},
		{"stale key revoke fails", func(f *fakeApiKeys) ApiKeys { return revokeKeyFails{f} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newOnboardingTestService(t)
			for i := 0; i < maxApiKeysPerAccount; i++ {
				h.addKey("acct", fmt.Sprintf("cli-%02d", i), "cli@login", i, -1)
			}
			h.SetApiKeys(tc.wrap(h.fakeKeys))

			_, err := h.mintCliKey(context.Background(), "acct", "cli@login")
			if status.Code(err) != codes.Internal {
				t.Fatalf("want Internal, got %v (err=%v)", status.Code(err), err)
			}
			if h.fakeKeys.lastScopes != nil || len(h.fakeKeys.keys) != maxApiKeysPerAccount {
				t.Fatalf("CreateApiKey ran after a failed cap check: %d keys stored", len(h.fakeKeys.keys))
			}
		})
	}
}
