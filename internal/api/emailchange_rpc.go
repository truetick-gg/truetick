package api

import (
	"context"
	"errors"
	"log"
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// emailChangeTokenTTL bounds how long a change-email confirmation link stays
// valid — matches the forgot-password reset link (resetTokenTTL).
const emailChangeTokenTTL = time.Hour

// RequestEmailChange stages a verified email change for the caller's own
// account. Identity-changing operation: it mirrors ChangePassword's auth
// exactly — the account_id comes from the panel's signed session
// (trusted-gateway), requireCaller enforces the caller asserted THIS
// account_id, and the current password is re-verified with the same
// timing-equalized bcrypt compare (dummyHash on lookup failure) so a stolen
// session cookie alone still can't hijack the account's email. The live
// email never changes here — only ConfirmEmailChange (token-gated) applies it.
func (s *Service) RequestEmailChange(ctx context.Context, r *pb.RequestEmailChangeRequest) (*pb.RequestEmailChangeResponse, error) {
	// Canonical form: this address BECOMES the login identity on confirm, so it
	// is normalized at staging time — otherwise a case variant of someone else's
	// address would sail past the uniqueness guard until the confirm blew up.
	newAddr, err := canonicalEmail(r.NewEmail)
	if err != nil {
		return nil, err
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
	token := newVerifyToken()
	if err := s.auth.RequestEmailChange(ctx, r.AccountId, newAddr, token, time.Now().Add(emailChangeTokenTTL)); err != nil {
		log.Printf("RequestEmailChange: stage %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// Best-effort: the confirmation goes to the NEW address (not the old one) —
	// a failed send never fails the RPC, since the token write already
	// succeeded and the user can be told to retry from the panel.
	if s.mailer != nil && s.publicBaseURL != "" {
		link := s.publicBaseURL + "/verify-email-change?token=" + token
		subject, text, html := email.ConfirmEmailChangeContent(link)
		if err := s.mailer.Send(newAddr, subject, text, html); err != nil {
			log.Printf("RequestEmailChange: send to %q: %v", newAddr, err)
		}
	}
	return &pb.RequestEmailChangeResponse{}, nil
}

// ConfirmEmailChange consumes a change-email confirmation token, switching
// the account's live email to the staged address. Unauth: the token itself
// is the credential, same as VerifyEmail/ResetPassword.
func (s *Service) ConfirmEmailChange(ctx context.Context, r *pb.ConfirmEmailChangeRequest) (*pb.ConfirmEmailChangeResponse, error) {
	if _, err := s.auth.ConfirmEmailChange(ctx, r.Token); err != nil {
		if errors.Is(err, store.ErrInvalidToken) {
			return nil, status.Error(codes.InvalidArgument, "invalid or expired confirmation link")
		}
		if errors.Is(err, store.ErrEmailTaken) {
			return nil, status.Error(codes.FailedPrecondition, "email already registered")
		}
		log.Printf("ConfirmEmailChange: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.ConfirmEmailChangeResponse{}, nil
}
