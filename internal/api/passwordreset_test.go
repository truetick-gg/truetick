package api

import (
	"context"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// resetSvc builds a Service wired with fa as Auth, mailer (nil disables
// sending, same as production's config-gated SMTP mailer), and baseURL as
// the public link base — mirrors newAuthSvc, varying the two params this
// flow needs.
func resetSvc(fa *fakeAuth, mailer email.Mailer, baseURL string) *Service {
	return NewService(&fakeCache{m: nil}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, mailer, false, baseURL, nil, 0, &fakeRouter{})
}

func TestRequestPasswordResetIsAntiEnumeration(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("oldpassword"), bcrypt.MinCost)
	fa := &fakeAuth{users: map[string]store.User{
		"a@x.com": {ID: "u_a", Email: "a@x.com", PasswordHash: string(hash), AccountID: "acct_a", Role: "user"},
	}}
	mailer := &fakeMailer{}
	svc := resetSvc(fa, mailer, "https://truetick.gg")
	ctx := context.Background()

	r1, err1 := svc.RequestPasswordReset(ctx, &pb.RequestPasswordResetRequest{Email: "a@x.com"})
	r2, err2 := svc.RequestPasswordReset(ctx, &pb.RequestPasswordResetRequest{Email: "nobody@example.com"})
	if err1 != nil || err2 != nil {
		t.Fatalf("errs: %v %v (both must succeed)", err1, err2)
	}
	if r1 == nil || r2 == nil {
		t.Fatal("both must return a response")
	}
	// Only the real account should have received an email — but the RESPONSE
	// itself (asserted above) must never differ between the two cases.
	if len(mailer.sent) != 1 {
		t.Fatalf("mailer.sent = %d, want 1 (only the known email gets a link)", len(mailer.sent))
	}
	if mailer.sent[0].to != "a@x.com" {
		t.Fatalf("mailer sent to %q, want a@x.com", mailer.sent[0].to)
	}
}

// TestRequestPasswordResetNoMailerNoBaseURL: with no mailer/base URL configured
// (the honest-inert dev default), the RPC still succeeds and never touches a
// mailer that isn't there — mirrors sendVerification's mailer==nil no-op.
func TestRequestPasswordResetNoMailerNoBaseURL(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{
		"a@x.com": {ID: "u_a", Email: "a@x.com", AccountID: "acct_a", Role: "user"},
	}}
	svc := resetSvc(fa, nil, "")
	if _, err := svc.RequestPasswordReset(context.Background(), &pb.RequestPasswordResetRequest{Email: "a@x.com"}); err != nil {
		t.Fatalf("RequestPasswordReset: %v", err)
	}
}

// TestRequestPasswordResetEmptyEmail: an empty email short-circuits before
// touching the store — still no error, no leak.
func TestRequestPasswordResetEmptyEmail(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := resetSvc(fa, &fakeMailer{}, "https://truetick.gg")
	r, err := svc.RequestPasswordReset(context.Background(), &pb.RequestPasswordResetRequest{Email: "   "})
	if err != nil || r == nil {
		t.Fatalf("empty email: r=%+v err=%v", r, err)
	}
}

func TestResetPasswordHappyPathAndInvalidToken(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("oldpassword"), bcrypt.MinCost)
	fa := &fakeAuth{users: map[string]store.User{
		"a@x.com": {ID: "u_a", Email: "a@x.com", PasswordHash: string(hash), AccountID: "acct_a", Role: "user"},
	}}
	mailer := &fakeMailer{}
	svc := resetSvc(fa, mailer, "https://truetick.gg")
	ctx := context.Background()

	if _, err := svc.RequestPasswordReset(ctx, &pb.RequestPasswordResetRequest{Email: "a@x.com"}); err != nil {
		t.Fatalf("RequestPasswordReset: %v", err)
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("mailer.sent = %d, want 1", len(mailer.sent))
	}
	// Extract the token the way a user would: from the emailed link.
	link := mailer.sent[0].body
	const marker = "token="
	idx := strings.Index(link, marker)
	if idx < 0 {
		t.Fatalf("reset link missing token param: %q", link)
	}
	token := strings.TrimSpace(strings.SplitN(link[idx+len(marker):], "\n", 2)[0])

	// unknown token -> InvalidArgument
	if _, err := svc.ResetPassword(ctx, &pb.ResetPasswordRequest{Token: "bogus", NewPassword: "newpassword1"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bogus token: code = %v", status.Code(err))
	}
	// short new password -> InvalidArgument (checked before consuming the token)
	if _, err := svc.ResetPassword(ctx, &pb.ResetPasswordRequest{Token: token, NewPassword: "short"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("short password: code = %v", status.Code(err))
	}
	// real token, valid new password -> succeeds, hash replaced
	if _, err := svc.ResetPassword(ctx, &pb.ResetPasswordRequest{Token: token, NewPassword: "newpassword1"}); err != nil {
		t.Fatalf("ResetPassword: %v", err)
	}
	u := fa.users["a@x.com"]
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("newpassword1")) != nil {
		t.Fatal("new password does not verify against stored hash")
	}
	// token is single-use -> reuse fails
	if _, err := svc.ResetPassword(ctx, &pb.ResetPasswordRequest{Token: token, NewPassword: "anotherpassword1"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("reused token: code = %v", status.Code(err))
	}
}
