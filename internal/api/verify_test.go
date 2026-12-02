package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newVerifySvc builds a Service wired for email-verification tests: the given
// fakeAuth, mailer (may be nil), required flag, and a fixed public base URL.
// Returns the service and the fakeRouter (for tests that check start delegation).
func newVerifySvc(fa *fakeAuth, fc *fakeCache, fb *fakeBilling, ctl Controller, m email.Mailer, required bool) (*Service, *fakeRouter) {
	fr := &fakeRouter{}
	svc := NewService(fc, ctl, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, m, required, "https://truetick.gg", nil, 0, fr)
	return svc, fr
}

func newAuthFake() *fakeAuth {
	return &fakeAuth{users: map[string]store.User{}, tokens: map[string]string{}, verified: map[string]bool{}}
}

func TestSignupSendsVerificationEmail(t *testing.T) {
	fa := newAuthFake()
	mailer := &fakeMailer{}
	svc, _ := newVerifySvc(fa, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, mailer, true)
	ctx := context.Background()

	if _, err := svc.Signup(ctx, &pb.SignupRequest{Email: "a@x.com", Password: "password1"}); err != nil {
		t.Fatalf("signup: %v", err)
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("want 1 verification email, got %d", len(mailer.sent))
	}
	got := mailer.sent[0]
	if got.to != "a@x.com" {
		t.Fatalf("email to = %q, want a@x.com", got.to)
	}
	wantLink := "https://truetick.gg/verify?token=verify_a@x.com"
	if !strings.Contains(got.body, wantLink) {
		t.Fatalf("email body %q does not contain link %q", got.body, wantLink)
	}
}

func TestSignupNoMailerDoesNotPanic(t *testing.T) {
	fa := newAuthFake()
	svc, _ := newVerifySvc(fa, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, nil, true)
	ctx := context.Background()

	r, err := svc.Signup(ctx, &pb.SignupRequest{Email: "a@x.com", Password: "password1"})
	if err != nil || r.AccountId == "" {
		t.Fatalf("signup with nil mailer: %+v %v", r, err)
	}
	if _, ok := fa.users["a@x.com"]; !ok {
		t.Fatal("account not created with nil mailer")
	}
}

func TestSignupRejectsMalformedEmail(t *testing.T) {
	ctx := context.Background()
	for _, bad := range []string{"notanemail", "a@x.com\r\nBcc: evil@x.com", "", "a@", "@x.com"} {
		fa := newAuthFake()
		mailer := &fakeMailer{}
		svc, _ := newVerifySvc(fa, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, mailer, true)
		_, err := svc.Signup(ctx, &pb.SignupRequest{Email: bad, Password: "password1"})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("email %q: want InvalidArgument, got %v", bad, err)
		}
		if len(fa.users) != 0 {
			t.Fatalf("email %q: account was created despite invalid address", bad)
		}
		if len(mailer.sent) != 0 {
			t.Fatalf("email %q: a mail was sent despite invalid address", bad)
		}
	}
}

func TestVerifyEmail(t *testing.T) {
	fa := newAuthFake()
	mailer := &fakeMailer{}
	svc, _ := newVerifySvc(fa, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, mailer, true)
	ctx := context.Background()

	if _, err := svc.Signup(ctx, &pb.SignupRequest{Email: "a@x.com", Password: "password1"}); err != nil {
		t.Fatal(err)
	}
	// valid token -> AuthResponse with account/email/role
	resp, err := svc.VerifyEmail(ctx, &pb.VerifyEmailRequest{Token: "verify_a@x.com"})
	if err != nil {
		t.Fatalf("verify valid token: %v", err)
	}
	if resp.AccountId != "acct_a@x.com" || resp.Email != "a@x.com" || resp.Role != "user" || resp.UserId != "u_a@x.com" {
		t.Fatalf("verify response = %+v", resp)
	}
	// invalid/expired token -> InvalidArgument with a friendly message
	_, err = svc.VerifyEmail(ctx, &pb.VerifyEmailRequest{Token: "nope"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid token: want InvalidArgument, got %v", err)
	}
	if !strings.Contains(strings.ToLower(status.Convert(err).Message()), "invalid or expired") {
		t.Fatalf("invalid token message = %q", status.Convert(err).Message())
	}
}

// TestVerifyEmailForwardsRefereeBonus checks that VerifyEmail passes the
// service's configured referee bonus (SetReferralConfig, Gate 1) down into
// store.VerifyEmailByToken, and that the default (unset -> 0) stays inert.
func TestVerifyEmailForwardsRefereeBonus(t *testing.T) {
	ctx := context.Background()

	// Unset (0): forwarded as 0, bonus stays off.
	fa1 := newAuthFake()
	svc1, _ := newVerifySvc(fa1, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, nil, true)
	if _, err := svc1.Signup(ctx, &pb.SignupRequest{Email: "a@x.com", Password: "password1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc1.VerifyEmail(ctx, &pb.VerifyEmailRequest{Token: "verify_a@x.com"}); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if fa1.lastBonus != 0 {
		t.Fatalf("lastBonus (unset) = %d, want 0", fa1.lastBonus)
	}

	// SetReferralConfig wires a configured bonus through to the store call.
	fa2 := newAuthFake()
	svc2, _ := newVerifySvc(fa2, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, nil, true)
	svc2.SetReferralConfig(1_000_000, 20)
	if _, err := svc2.Signup(ctx, &pb.SignupRequest{Email: "b@x.com", Password: "password1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.VerifyEmail(ctx, &pb.VerifyEmailRequest{Token: "verify_b@x.com"}); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if fa2.lastBonus != 1_000_000 {
		t.Fatalf("lastBonus (configured) = %d, want 1000000", fa2.lastBonus)
	}
}

func TestStartServerEmailVerifyGate(t *testing.T) {
	ctx := ownerCtx("acme")
	// required + unverified -> FailedPrecondition mentioning verify your email.
	fa := newAuthFake()
	fa.verified["acme"] = false
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	svc, fr := newVerifySvc(fa, fc, &fakeBilling{walletPos: true}, &fakeCtl{}, nil, true)
	_, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unverified: want FailedPrecondition, got %v", err)
	}
	if !strings.Contains(strings.ToLower(status.Convert(err).Message()), "verify your email") {
		t.Fatalf("unverified message = %q", status.Convert(err).Message())
	}
	if fr.started != "" {
		t.Fatalf("unverified server was started: %q", fr.started)
	}

	// required + verified -> proceeds.
	fa2 := newAuthFake()
	fa2.verified["acme"] = true
	fc2 := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	svc2, fr2 := newVerifySvc(fa2, fc2, &fakeBilling{walletPos: true}, &fakeCtl{}, nil, true)
	if _, err := svc2.StartServer(ctx, &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("verified: %v", err)
	}
	if fr2.started != "s1" {
		t.Fatalf("verified server not started: %q", fr2.started)
	}

	// NOT required -> gate inert (starts even though unverified).
	fa3 := newAuthFake()
	fa3.verified["acme"] = false
	fc3 := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	svc3, fr3 := newVerifySvc(fa3, fc3, &fakeBilling{walletPos: true}, &fakeCtl{}, nil, false)
	if _, err := svc3.StartServer(ctx, &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("gate off: %v", err)
	}
	if fr3.started != "s1" {
		t.Fatalf("gate off: server not started: %q", fr3.started)
	}
}

func TestResendVerification(t *testing.T) {
	ctx := context.Background()
	// known, unverified email -> new token issued + Send.
	fa := newAuthFake()
	fa.users["a@x.com"] = store.User{ID: "u", Email: "a@x.com", AccountID: "acct_a@x.com", Role: "user", EmailVerified: false}
	mailer := &fakeMailer{}
	svc, _ := newVerifySvc(fa, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, mailer, true)
	resp, err := svc.ResendVerification(ctx, &pb.ResendVerificationRequest{Email: "a@x.com"})
	if err != nil || resp == nil {
		t.Fatalf("resend known: %+v %v", resp, err)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].to != "a@x.com" {
		t.Fatalf("resend known: want 1 mail to a@x.com, got %+v", mailer.sent)
	}
	if len(fa.tokens) == 0 {
		t.Fatal("resend known: no token was issued")
	}

	// unknown email -> ok, no enumeration, no mail sent.
	fa2 := newAuthFake()
	mailer2 := &fakeMailer{}
	svc2, _ := newVerifySvc(fa2, &fakeCache{m: nil}, &fakeBilling{}, &fakeCtl{}, mailer2, true)
	resp2, err := svc2.ResendVerification(ctx, &pb.ResendVerificationRequest{Email: "ghost@x.com"})
	if err != nil || resp2 == nil {
		t.Fatalf("resend unknown: want ok empty response, got %+v %v", resp2, err)
	}
	if len(mailer2.sent) != 0 {
		t.Fatalf("resend unknown: leaked existence by sending mail: %+v", mailer2.sent)
	}
}
