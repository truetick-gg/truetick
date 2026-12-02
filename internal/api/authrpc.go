package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/mail"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

const maxReferralLen = 100

// maxUTMLen caps one campaign tag after normalization. Real tags are short
// slugs ("google", "cpc", "test-2026-10"); anything longer is junk.
const maxUTMLen = 64

// cleanUTM normalizes a campaign tag to a lowercase slug: letters, digits and
// . _ ~ kept, every run of anything else (spaces from a decoded "+", "|" from
// ad-platform macros, markup) collapsed to one "-". A result longer than
// maxUTMLen is dropped (""), never an error — attribution is best-effort and
// must not fail a signup.
func cleanUTM(v string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(v) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '~' {
			b.WriteRune(c)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > maxUTMLen {
		return ""
	}
	return out
}

// canonicalEmail parses an address and returns its identity form: the bare
// addr-spec, lower-cased. Mailbox providers treat addresses case-insensitively,
// so the case a user happens to type must not decide WHICH account they land
// on — before this, "Alex@example.com" and "alex@example.com" were two separate
// identities and a paying customer ended up in an empty second account holding
// neither his server nor his balance (reported 2026-07-27).
//
// Parsing also strips a display-name wrapper ("Name <a@b.com>" → "a@b.com"), so
// the stored identity is exactly what gets typed at login, and rejects the
// CR/LF-bearing addresses that would be a header-injection source for the mail
// we send to it. The store canonicalizes again and the DB carries a unique index
// on lower(email) — this is the outermost of three layers, not the only one.
func canonicalEmail(raw string) (string, error) {
	a, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil {
		return "", status.Error(codes.InvalidArgument, "invalid email address")
	}
	return strings.ToLower(a.Address), nil
}

// lookupEmail canonicalizes an address for a LOOKUP (login, resend, forgot) —
// trim + lower, no parse. Lookups deliberately never reject: an unparseable
// address must take the same code path (and the same timing) as an unknown one,
// so a malformed input can't be told apart from a wrong password. Creating an
// identity uses canonicalEmail, which does validate.
func lookupEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func (s *Service) Signup(ctx context.Context, r *pb.SignupRequest) (*pb.AuthResponse, error) {
	if ServiceClosing {
		return nil, closedForShutdown("sign-ups")
	}
	// Validate + canonicalize FIRST (before hashing): a malformed address is both
	// a bad signup and the header-injection source for the verification email, so
	// reject it at the door.
	addr, err := canonicalEmail(r.Email)
	if err != nil {
		return nil, err
	}
	if len(r.Password) < 8 {
		return nil, status.Error(codes.InvalidArgument, "password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(r.Password), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("Signup: hash: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	ref := strings.TrimSpace(r.ReferralSource)
	if rs := []rune(ref); len(rs) > maxReferralLen {
		ref = string(rs[:maxReferralLen])
	}
	acc, userID, token, err := s.auth.CreateUserAccount(ctx, addr, string(hash), s.signupCredit(), ref, r.ReferralCode, s.referralMaxPerReferrer)
	if errors.Is(err, store.ErrEmailTaken) {
		return nil, status.Error(codes.AlreadyExists, "email already registered")
	}
	if err != nil {
		log.Printf("Signup: create account %q: %v", addr, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.compNewAccount(ctx, acc)
	// First-touch campaign tags; a failure here is logged, never fails signup.
	utm := store.SignupUTM{Source: cleanUTM(r.UtmSource), Medium: cleanUTM(r.UtmMedium), Campaign: cleanUTM(r.UtmCampaign)}
	if err := s.auth.SetSignupUTM(ctx, acc, utm); err != nil {
		log.Printf("Signup: set utm %s: %v", acc, err)
	}
	// Send the verification email when a mailer is configured. A Send failure is
	// logged but never fails the signup — the account exists either way; the user
	// can request a resend. email_verified stays false until they click the link.
	s.sendVerification(addr, token)
	// New users are always plain users (DB default 'user'); admins are granted by hand.
	// Fresh accounts are unverified until the email link is clicked.
	return &pb.AuthResponse{AccountId: acc, Email: addr, Role: "user", EmailVerified: false, UserId: userID}, nil
}

// sendVerification emails the verification link when a mailer is configured.
// No-op (with no error) when email is disabled (mailer == nil).
func (s *Service) sendVerification(toEmail, token string) {
	if s.mailer == nil {
		return
	}
	link := s.publicBaseURL + "/verify?token=" + token
	subject, text, html := email.VerifyEmailContent(link)
	if err := s.mailer.Send(toEmail, subject, text, html); err != nil {
		log.Printf("Signup: send verification email to %q: %v", toEmail, err)
	}
}

// VerifyEmail consumes a verification token, marking the account verified.
func (s *Service) VerifyEmail(ctx context.Context, r *pb.VerifyEmailRequest) (*pb.AuthResponse, error) {
	u, err := s.auth.VerifyEmailByToken(ctx, r.Token, s.refereeBonus())
	if errors.Is(err, store.ErrInvalidToken) {
		return nil, status.Error(codes.InvalidArgument, "invalid or expired verification link")
	}
	if err != nil {
		log.Printf("VerifyEmail: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// The verify just succeeded — this account is now verified.
	return &pb.AuthResponse{AccountId: u.AccountID, Email: u.Email, Role: u.Role, EmailVerified: true, UserId: u.ID}, nil
}

// ResendVerification re-issues a verification token + email for an unverified
// account. Always returns an empty OK response regardless of whether the email
// exists or was sent — no account enumeration.
func (s *Service) ResendVerification(ctx context.Context, r *pb.ResendVerificationRequest) (*pb.ResendVerificationResponse, error) {
	addr := lookupEmail(r.Email)
	u, err := s.auth.GetUserByEmail(ctx, addr)
	if err == nil && !u.EmailVerified {
		token := newVerifyToken()
		if err := s.auth.SetVerifyToken(ctx, addr, token); err != nil {
			log.Printf("ResendVerification: set token for %q: %v", addr, err)
		} else {
			s.sendVerification(addr, token)
		}
	}
	return &pb.ResendVerificationResponse{}, nil
}

// newVerifyToken returns a 32-byte cryptographically-random hex token, matching
// the entropy of the signup-issued token (store generates 2×16 random bytes).
func newVerifyToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ChangePassword re-verifies the current password before accepting a new one.
// The account_id comes from the panel's signed session (trusted gateway), so
// possession of a session alone is not enough to take over the account.
func (s *Service) ChangePassword(ctx context.Context, r *pb.ChangePasswordRequest) (*pb.ChangePasswordResponse, error) {
	if len(r.NewPassword) < 8 {
		return nil, status.Error(codes.InvalidArgument, "password must be at least 8 characters")
	}
	caller, err := requireCaller(ctx)
	if err != nil {
		return nil, err
	}
	if caller != r.AccountId {
		return nil, status.Error(codes.PermissionDenied, "account mismatch")
	}
	u, err := s.auth.GetUserByAccount(ctx, r.AccountId)
	hash := dummyHash
	if err == nil {
		hash = []byte(u.PasswordHash)
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(r.CurrentPassword)) != nil || err != nil {
		return nil, status.Error(codes.Unauthenticated, "current password is incorrect")
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(r.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("ChangePassword: hash: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if err := s.auth.UpdateUserPassword(ctx, r.AccountId, string(newHash)); err != nil {
		log.Printf("ChangePassword: update %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.ChangePasswordResponse{}, nil
}

// GetAccountSecurity returns the ACCOUNT's current DB role and session epoch so
// the panel can re-validate a signed cookie on sensitive ops (demoted-admin /
// changed-password invalidation). Trusted-gateway: the caller (x-account-id)
// may only ask about its OWN account — no cross-account probing — and now also
// needs at least "member" rank: a "limited" caller (ADR-0077) must not read the
// account owner's DB role. Task 4b: no web/ caller of this RPC currently
// exists (superseded in practice by the per-user UserSecurity probe — see
// limitedKnownGaps's former entry in limited_scope_test.go), and ADR-0025:66
// separately flags that it should end up user-keyed or removed; that decision
// is not made here, this is the minimal gate.
func (s *Service) GetAccountSecurity(ctx context.Context, r *pb.GetAccountSecurityRequest) (*pb.AccountSecurityResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	role, epoch, err := s.auth.AccountSecurity(ctx, r.AccountId)
	if err != nil {
		return nil, status.Error(codes.NotFound, "account not found")
	}
	return &pb.AccountSecurityResponse{Role: role, SessionEpoch: epoch}, nil
}

// UserSecurity returns the role and session epoch for a given user. Self-gated:
// x-user-id must be present and must match the requested user_id — a user may
// not probe another user's security state.
func (s *Service) UserSecurity(ctx context.Context, r *pb.UserSecurityRequest) (*pb.AccountSecurityResponse, error) {
	callerUID := callerUser(ctx)
	if callerUID == "" || callerUID != r.UserId {
		return nil, status.Error(codes.PermissionDenied, "user mismatch")
	}
	role, epoch, err := s.members.UserSecurity(ctx, r.UserId)
	if err != nil {
		log.Printf("UserSecurity: %q: %v", r.UserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// member_role has explicit presence (proto3 `optional`): left NIL (absent
	// on the wire) when the caller didn't ask about a specific account — that
	// is "we don't know", not "not a member", and the panel must not treat it
	// as a logout signal. Set to a POINTER (present, possibly "") whenever we
	// actually looked up membership for r.AccountId, so "" unambiguously means
	// "checked, and this user is not a member of that account".
	var memberRole *string
	if r.AccountId != "" {
		mr, err := s.members.Membership(ctx, r.AccountId, r.UserId)
		if err != nil {
			log.Printf("UserSecurity: membership %q/%q: %v", r.AccountId, r.UserId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		memberRole = &mr // *"" when not a member — the panel treats that as "log out"
	}
	// email_verified is always set (explicit presence): the panel re-reads it
	// so a user who verified on another device loses the verify banner.
	verified, err := s.members.UserEmailVerified(ctx, r.UserId)
	if err != nil {
		log.Printf("UserSecurity: email_verified %q: %v", r.UserId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.AccountSecurityResponse{Role: role, SessionEpoch: epoch, MemberRole: memberRole, EmailVerified: &verified}, nil
}

// dummyHash equalizes Login timing for unknown users (run bcrypt either way) so
// response latency doesn't leak which emails are registered.
var dummyHash = mustHash("timing-equalizer-not-a-real-password")

func mustHash(pw string) []byte {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		panic(err)
	}
	return h
}

func (s *Service) Login(ctx context.Context, r *pb.LoginRequest) (*pb.AuthResponse, error) {
	u, err := s.auth.GetUserByEmail(ctx, lookupEmail(r.Email))
	hash := dummyHash
	if err == nil {
		hash = []byte(u.PasswordHash)
	}
	// Always run the bcrypt compare (real hash if the user exists, dummy otherwise)
	// before deciding — same error for unknown-user and wrong-password (no enumeration).
	if bcrypt.CompareHashAndPassword(hash, []byte(r.Password)) != nil || err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid email or password")
	}
	// Stamp last_login_at (rebalance's "owner recently active" signal) — a
	// metric, not part of authentication, so a write failure here must never
	// fail the login itself.
	if terr := s.auth.TouchUserLogin(ctx, u.ID); terr != nil {
		log.Printf("TouchUserLogin: %q: %v", u.ID, terr)
	}
	// Role passes through as stored — empty for pre-migration rows (panel defaults to "user").
	// Carry the real verified status so a verified user never sees the spurious banner.
	return &pb.AuthResponse{AccountId: u.AccountID, Email: u.Email, Role: u.Role, EmailVerified: u.EmailVerified, UserId: u.ID}, nil
}
