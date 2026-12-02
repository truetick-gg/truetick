package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Email identity must be case-insensitive. The bug these tests pin (reported
// 2026-07-27): a user who signed up as "Alexplayer42@example.com" and later
// typed the address in lowercase got a SECOND, empty account — the DB's
// UNIQUE(email) is case-sensitive and every lookup was an exact match.
//
// fakeAuth is a plain Go map keyed by the email string, i.e. case-SENSITIVE in
// exactly the same way the users table is. So these tests pass only if the API
// canonicalizes the address BEFORE it reaches the store — they cannot be made
// green by teaching the fake to be case-insensitive.

func TestSignupCanonicalizesEmailCase(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}, tokens: map[string]string{}}
	mailer := &fakeMailer{}
	svc := resetSvc(fa, mailer, "https://truetick.gg")
	ctx := context.Background()

	r, err := svc.Signup(ctx, &pb.SignupRequest{Email: "  Alexplayer42@Example.com ", Password: "password1"})
	if err != nil {
		t.Fatalf("signup: %v", err)
	}
	if _, ok := fa.users["alexplayer42@example.com"]; !ok {
		t.Fatalf("stored under non-canonical key; keys = %v", keysOf(fa.users))
	}
	if r.Email != "alexplayer42@example.com" {
		t.Fatalf("response email = %q, want canonical lowercase", r.Email)
	}
	// The verification mail must go to the canonical address too (that address
	// is what the user will type back at login).
	if len(mailer.sent) != 1 || mailer.sent[0].to != "alexplayer42@example.com" {
		t.Fatalf("verification mail to = %+v", mailer.sent)
	}
}

// A case variant of a registered address is the SAME account, so a second
// signup must be rejected instead of silently minting a duplicate (which is
// what shipped: two accounts, one with the server + balance, one empty).
func TestSignupRejectsCaseVariantOfRegisteredEmail(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}, tokens: map[string]string{}}
	svc := resetSvc(fa, &fakeMailer{}, "https://truetick.gg")
	ctx := context.Background()

	if _, err := svc.Signup(ctx, &pb.SignupRequest{Email: "Alexplayer42@example.com", Password: "password1"}); err != nil {
		t.Fatalf("first signup: %v", err)
	}
	_, err := svc.Signup(ctx, &pb.SignupRequest{Email: "alexplayer42@example.com", Password: "password1"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("case-variant signup code = %v, want AlreadyExists", status.Code(err))
	}
	if len(fa.users) != 1 {
		t.Fatalf("accounts created = %d, want 1: %v", len(fa.users), keysOf(fa.users))
	}
}

// Login must resolve the account whatever case the user types. (The mirror
// case — a stored address that is mixed-case because the row predates the
// backfill — is the store's half of the job and is covered against real
// Postgres in TestTokenLookupsFindMixedCaseLegacyRow.)
func TestLoginIsCaseInsensitive(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{
		"alexplayer42@example.com": {
			ID: "u1", Email: "alexplayer42@example.com", PasswordHash: string(mustHash("password1")),
			AccountID: "acct1", Role: "user", EmailVerified: true,
		},
	}}
	svc := resetSvc(fa, &fakeMailer{}, "https://truetick.gg")

	r, err := svc.Login(context.Background(), &pb.LoginRequest{Email: "ALEXPLAYER42@EXAMPLE.COM", Password: "password1"})
	if err != nil {
		t.Fatalf("login with different case: %v", err)
	}
	if r.AccountId != "acct1" {
		t.Fatalf("account = %q, want acct1", r.AccountId)
	}
}

// Resend-verification and forgot-password look the user up by email too: a
// case variant must reach the same inbox, not silently no-op.
func TestVerificationResendAndResetAreCaseInsensitive(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{
		"legacy@example.com": {ID: "u1", Email: "legacy@example.com", PasswordHash: "x", AccountID: "acct1"},
	}, tokens: map[string]string{}}
	mailer := &fakeMailer{}
	svc := resetSvc(fa, mailer, "https://truetick.gg")
	ctx := context.Background()

	if _, err := svc.ResendVerification(ctx, &pb.ResendVerificationRequest{Email: "Legacy@Example.com"}); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("resend sent %d mails, want 1", len(mailer.sent))
	}
	if _, err := svc.RequestPasswordReset(ctx, &pb.RequestPasswordResetRequest{Email: "LEGACY@example.com"}); err != nil {
		t.Fatalf("forgot: %v", err)
	}
	if len(mailer.sent) != 2 {
		t.Fatalf("forgot sent no reset mail: %+v", mailer.sent)
	}
}

// The email-change flow stages a new address that later BECOMES the login
// identity, so it has to be canonicalized at staging time — otherwise the
// case-insensitive uniqueness guard can be walked around by changing your
// address to a case variant of someone else's.
func TestRequestEmailChangeCanonicalizes(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{
		"owner@example.com": {ID: "u1", Email: "owner@example.com", PasswordHash: string(mustHash("password1")), AccountID: "acct1"},
	}}
	svc := resetSvc(fa, &fakeMailer{}, "https://truetick.gg")
	ctx := ownerCtx("acct1")

	if _, err := svc.RequestEmailChange(ctx, &pb.RequestEmailChangeRequest{
		AccountId: "acct1", NewEmail: "New.Address@Example.COM", CurrentPassword: "password1",
	}); err != nil {
		t.Fatalf("request change: %v", err)
	}
	for _, staged := range fa.changeTokens {
		if staged != "new.address@example.com" {
			t.Fatalf("staged email = %q, want canonical lowercase", staged)
		}
	}
	if len(fa.changeTokens) != 1 {
		t.Fatalf("staged %d changes, want 1", len(fa.changeTokens))
	}
}

// The dev-platform (CLI / public API) has its own signup+login pair. It is a
// second door into the same identity table, so it canonicalizes on the same
// terms — otherwise `truetick login` with a different case would mint a key for
// a different account than the panel does.
func TestCliSignupAndLoginCanonicalizeEmailCase(t *testing.T) {
	h := newOnboardingTestService(t)
	ctx := context.Background()

	got, err := h.signupAndMintKey(ctx, "CLI.User@Example.COM", "password1", "", "cli@signup")
	if err != nil {
		t.Fatalf("cli signup: %v", err)
	}
	if got.Email != "cli.user@example.com" {
		t.Fatalf("minted email = %q, want canonical lowercase", got.Email)
	}
	if _, ok := h.fakeAuth.users["cli.user@example.com"]; !ok {
		t.Fatalf("stored under non-canonical key: %v", keysOf(h.fakeAuth.users))
	}
	if _, err := h.signupAndMintKey(ctx, "cli.user@example.com", "password1", "", "cli"); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("case-variant cli signup code = %v, want AlreadyExists", status.Code(err))
	}
	li, err := h.loginAndMintKey(ctx, "CLI.USER@example.com", "password1", "cli@login")
	if err != nil {
		t.Fatalf("cli login with different case: %v", err)
	}
	if li.AccountID != got.AccountID {
		t.Fatalf("cli login account = %q, want %q", li.AccountID, got.AccountID)
	}
}

func keysOf(m map[string]store.User) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
