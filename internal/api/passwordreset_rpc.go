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

// resetTokenTTL bounds how long a forgot-password link stays valid.
const resetTokenTTL = time.Hour

// RequestPasswordReset issues a password-reset token and emails the reset
// link when the address is registered. Anti-enumeration (mirrors
// ResendVerification): the SAME empty OK response is returned whether the
// email exists, doesn't exist, or the store errored — no case is ever
// surfaced to the caller, and email is only actually sent when the account
// was found AND a mailer + base URL are configured.
func (s *Service) RequestPasswordReset(ctx context.Context, r *pb.RequestPasswordResetRequest) (*pb.RequestPasswordResetResponse, error) {
	// Canonicalized like every other lookup (migration 0059): email identity is
	// case-insensitive and the store matches on lower(email), so a mixed-case
	// legacy row is still found from a lowercase probe. The comment that used to
	// sit here treated the case-sensitivity as the design — it was the bug.
	addr := lookupEmail(r.Email)
	if addr == "" {
		return &pb.RequestPasswordResetResponse{}, nil
	}
	// Reuse the same token-minting helper as the verify-email resend flow
	// (authrpc.go) for consistent entropy (32 random bytes, hex-encoded).
	token := newVerifyToken()
	found, err := s.auth.SetPasswordResetToken(ctx, addr, token, time.Now().Add(resetTokenTTL))
	if err != nil {
		log.Printf("RequestPasswordReset: set token for %q: %v", addr, err)
		return &pb.RequestPasswordResetResponse{}, nil
	}
	if found && s.mailer != nil && s.publicBaseURL != "" {
		link := s.publicBaseURL + "/reset?token=" + token
		subject, text, html := email.ResetPasswordContent(link)
		if err := s.mailer.Send(addr, subject, text, html); err != nil {
			log.Printf("RequestPasswordReset: send to %q: %v", addr, err)
		}
	}
	return &pb.RequestPasswordResetResponse{}, nil
}

// ResetPassword consumes a password-reset token and sets a new password.
// The store call bumps the account's session epoch and clears the token in
// the same transaction (see store.Store.ResetPassword) — every existing
// session dies and the token is single-use.
func (s *Service) ResetPassword(ctx context.Context, r *pb.ResetPasswordRequest) (*pb.ResetPasswordResponse, error) {
	if len(r.NewPassword) < 8 { // matches Signup's/ChangePassword's min-length rule
		return nil, status.Error(codes.InvalidArgument, "password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(r.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("ResetPassword: hash: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if err := s.auth.ResetPassword(ctx, r.Token, string(hash)); err != nil {
		if errors.Is(err, store.ErrInvalidToken) {
			return nil, status.Error(codes.InvalidArgument, "invalid or expired reset link")
		}
		log.Printf("ResetPassword: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.ResetPasswordResponse{}, nil
}
