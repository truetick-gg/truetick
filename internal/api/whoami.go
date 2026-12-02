package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// WhoAmI returns the caller's bound account — for a ttk_ key the key's account
// (set by applyKeyAuth's rewrite), for the panel the asserted account. Lets a key
// holder resolve its own account_id for account-scoped routes (list/create/wallet).
// For a tta_ app token it answers only the user's email (account_id empty).
func (s *Service) WhoAmI(ctx context.Context, _ *pb.WhoAmIRequest) (*pb.WhoAmIResponse, error) {
	if actorKind(ctx) == actorKindApp {
		// tta_ carries no account (ADR-0084): answer for the user it belongs to.
		// GetUserByID signals "not found" with a zero User and a NIL error (same
		// convention as Membership/GetInvite — see its doc comment in
		// internal/store/members.go), so that is the only case that means
		// "invalid token": any other error is a store failure, not a judgment
		// about the token, and must not be reported as Unauthenticated (a
		// launcher would treat a DB blip as "revoked" and drop a good token).
		u, err := s.members.GetUserByID(ctx, callerUser(ctx))
		if err != nil {
			log.Printf("WhoAmI: app token user lookup %q: %v", callerUser(ctx), err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if u.ID == "" {
			return nil, status.Error(codes.Unauthenticated, "invalid or missing token")
		}
		// account_id stays empty: the consent screen promises the app the
		// user's email, not an account id, and no tta_ route takes one.
		return &pb.WhoAmIResponse{Email: u.Email, EmailVerified: u.EmailVerified}, nil
	}
	acc := callerAccount(ctx)
	if acc == "" {
		return nil, status.Error(codes.PermissionDenied, "missing caller account")
	}
	out := &pb.WhoAmIResponse{AccountId: acc}
	if u, err := s.auth.GetUserByAccount(ctx, acc); err == nil {
		out.Email = u.Email
		out.EmailVerified = u.EmailVerified
	}
	return out, nil
}
