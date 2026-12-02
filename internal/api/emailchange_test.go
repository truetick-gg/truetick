package api

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// seedAccountSeq disambiguates emails within a single test that seeds more
// than one account (fakeAuth's account_id embeds the signup email — see
// fakeAuth.CreateUserAccount — so two accounts must never share one).
var seedAccountSeq int64

// seedAccountWithPassword signs up a fresh account (email derived from
// t.Name() + a monotonic counter, so repeated calls within one test — and
// reruns via -count=1 — never collide on a duplicate-email AlreadyExists)
// with the given password and returns its account_id.
func seedAccountWithPassword(t *testing.T, svc *Service, password string) string {
	t.Helper()
	n := atomic.AddInt64(&seedAccountSeq, 1)
	email := fmt.Sprintf("%s-%d@example.com", strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_")), n)
	r, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: email, Password: password})
	if err != nil {
		t.Fatalf("seedAccountWithPassword: signup: %v", err)
	}
	return r.AccountId
}

// nextTestEmail returns a fresh, well-formed, collision-free email address
// (fakeAuth's account_id embeds the signup email, so a "new" address built
// from an account_id — which already contains an "@" — would be malformed;
// build target addresses from this instead).
func nextTestEmail(prefix string) string {
	return fmt.Sprintf("%s-%d@example.com", prefix, atomic.AddInt64(&seedAccountSeq, 1))
}

// TestRequestEmailChangeRejectsWrongPassword mirrors ChangePassword's
// password re-verify: a wrong current_password must never stage a pending
// email change. ChangePassword itself returns codes.Unauthenticated on a
// bad password (authrpc.go:129-131) — RequestEmailChange mirrors that
// exactly, so this asserts the SAME code rather than guessing PermissionDenied.
func TestRequestEmailChangeRejectsWrongPassword(t *testing.T) {
	svc := resetSvc(&fakeAuth{users: map[string]store.User{}}, &fakeMailer{}, "https://truetick.gg")
	acc := seedAccountWithPassword(t, svc, "correct-horse-battery")

	_, err := svc.RequestEmailChange(ownerCtx(acc), &pb.RequestEmailChangeRequest{
		AccountId:       acc,
		NewEmail:        nextTestEmail("new"),
		CurrentPassword: "wrong-password",
	})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong password: code = %v, want Unauthenticated (mirrors ChangePassword)", status.Code(err))
	}
}

// TestRequestEmailChangeRejectsMalformedEmail checks new_email validation
// (net/mail.ParseAddress) happens and rejects before ever touching the store.
func TestRequestEmailChangeRejectsMalformedEmail(t *testing.T) {
	svc := resetSvc(&fakeAuth{users: map[string]store.User{}}, &fakeMailer{}, "https://truetick.gg")
	acc := seedAccountWithPassword(t, svc, "correct-horse-battery")

	_, err := svc.RequestEmailChange(ownerCtx(acc), &pb.RequestEmailChangeRequest{
		AccountId:       acc,
		NewEmail:        "not-an-email",
		CurrentPassword: "correct-horse-battery",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("malformed email: code = %v, want InvalidArgument", status.Code(err))
	}
}

// TestRequestEmailChangeRejectsAccountMismatch mirrors ChangePassword's
// trusted-gateway ownership check: the caller's x-account-id must equal the
// account_id on the request, else PermissionDenied (account mismatch), and a
// missing caller entirely is also PermissionDenied.
func TestRequestEmailChangeRejectsAccountMismatch(t *testing.T) {
	svc := resetSvc(&fakeAuth{users: map[string]store.User{}}, &fakeMailer{}, "https://truetick.gg")
	acc := seedAccountWithPassword(t, svc, "correct-horse-battery")

	if _, err := svc.RequestEmailChange(ownerCtx("some-other-account"), &pb.RequestEmailChangeRequest{
		AccountId: acc, NewEmail: "n@example.com", CurrentPassword: "correct-horse-battery",
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("account mismatch: code = %v, want PermissionDenied", status.Code(err))
	}

	if _, err := svc.RequestEmailChange(context.Background(), &pb.RequestEmailChangeRequest{
		AccountId: acc, NewEmail: "n@example.com", CurrentPassword: "correct-horse-battery",
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no caller: code = %v, want PermissionDenied", status.Code(err))
	}
}

// TestRequestEmailChangeHappyPathEmailsTheNewAddress verifies a correct
// request stages the token AND emails the confirmation link to the NEW
// address (never the old one).
func TestRequestEmailChangeHappyPathEmailsTheNewAddress(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	mailer := &fakeMailer{}
	svc := resetSvc(fa, mailer, "https://truetick.gg")
	acc := seedAccountWithPassword(t, svc, "correct-horse-battery")
	newEmail := nextTestEmail("new")
	mailer.sent = nil // drop the signup-verification email seedAccountWithPassword triggered

	if _, err := svc.RequestEmailChange(ownerCtx(acc), &pb.RequestEmailChangeRequest{
		AccountId: acc, NewEmail: newEmail, CurrentPassword: "correct-horse-battery",
	}); err != nil {
		t.Fatalf("RequestEmailChange: %v", err)
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("mailer.sent = %d, want 1", len(mailer.sent))
	}
	if mailer.sent[0].to != newEmail {
		t.Fatalf("mailer sent to %q, want new address %q", mailer.sent[0].to, newEmail)
	}
	if !strings.Contains(mailer.sent[0].body, "/verify-email-change?token=") {
		t.Fatalf("email body missing confirm link: %q", mailer.sent[0].body)
	}
}

// TestConfirmEmailChangeHappyPath drives the full round trip through the
// Service (not just the store): request stages the token/email, and
// confirming with the token from the emailed link switches the live email.
func TestConfirmEmailChangeHappyPath(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	mailer := &fakeMailer{}
	svc := resetSvc(fa, mailer, "https://truetick.gg")
	acc := seedAccountWithPassword(t, svc, "correct-horse-battery")
	newEmail := nextTestEmail("confirmed")
	mailer.sent = nil // drop the signup-verification email seedAccountWithPassword triggered

	if _, err := svc.RequestEmailChange(ownerCtx(acc), &pb.RequestEmailChangeRequest{
		AccountId: acc, NewEmail: newEmail, CurrentPassword: "correct-horse-battery",
	}); err != nil {
		t.Fatalf("RequestEmailChange: %v", err)
	}
	link := mailer.sent[0].body
	const marker = "token="
	idx := strings.Index(link, marker)
	if idx < 0 {
		t.Fatalf("confirm link missing token param: %q", link)
	}
	token := strings.TrimSpace(strings.SplitN(link[idx+len(marker):], "\n", 2)[0])

	if _, err := svc.ConfirmEmailChange(context.Background(), &pb.ConfirmEmailChangeRequest{Token: token}); err != nil {
		t.Fatalf("ConfirmEmailChange: %v", err)
	}
	u, err := fa.GetUserByAccount(context.Background(), acc)
	if err != nil {
		t.Fatalf("GetUserByAccount after confirm: %v", err)
	}
	if u.Email != newEmail || !u.EmailVerified {
		t.Fatalf("email not switched: %+v", u)
	}

	// token is single-use: a repeat confirm is InvalidArgument.
	if _, err := svc.ConfirmEmailChange(context.Background(), &pb.ConfirmEmailChangeRequest{Token: token}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("reused token: code = %v, want InvalidArgument", status.Code(err))
	}
}

// TestConfirmEmailChangeInvalidToken checks an unknown token is a clean
// InvalidArgument, not an internal error.
func TestConfirmEmailChangeInvalidToken(t *testing.T) {
	svc := resetSvc(&fakeAuth{users: map[string]store.User{}}, &fakeMailer{}, "https://truetick.gg")
	if _, err := svc.ConfirmEmailChange(context.Background(), &pb.ConfirmEmailChangeRequest{Token: "no-such-token"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bogus token: code = %v, want InvalidArgument", status.Code(err))
	}
}

// TestConfirmEmailChangeTakenAddress checks that confirming a change to an
// address another account already owns surfaces FailedPrecondition (mirrors
// store.ErrEmailTaken), not a raw internal error.
func TestConfirmEmailChangeTakenAddress(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	mailer := &fakeMailer{}
	svc := resetSvc(fa, mailer, "https://truetick.gg")
	acc1 := seedAccountWithPassword(t, svc, "correct-horse-battery")
	acc2 := seedAccountWithPassword(t, svc, "correct-horse-battery")
	u2, err := fa.GetUserByAccount(context.Background(), acc2)
	if err != nil {
		t.Fatalf("GetUserByAccount acc2: %v", err)
	}

	// acc1 requests a change TO acc2's already-registered email.
	if _, err := svc.RequestEmailChange(ownerCtx(acc1), &pb.RequestEmailChangeRequest{
		AccountId: acc1, NewEmail: u2.Email, CurrentPassword: "correct-horse-battery",
	}); err != nil {
		t.Fatalf("RequestEmailChange: %v", err)
	}
	link := mailer.sent[len(mailer.sent)-1].body
	const marker = "token="
	idx := strings.Index(link, marker)
	token := strings.TrimSpace(strings.SplitN(link[idx+len(marker):], "\n", 2)[0])

	if _, err := svc.ConfirmEmailChange(context.Background(), &pb.ConfirmEmailChangeRequest{Token: token}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("taken email: code = %v, want FailedPrecondition", status.Code(err))
	}
}
