package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// GetReferralInfo returns the caller's own inbound-share code plus aggregate
// stats (completed invites + total referral_reward earned, in micros).
// Account-scoped: the panel asserts account_id (trusted-gateway), and
// requireMemberOf enforces that the resolved caller (x-account-id / ttk_ key)
// actually is that account before any lookup — same guard as the other
// account_id-scoped GETs (GetWallet, ListServers, GetAccountLimits).
func (s *Service) GetReferralInfo(ctx context.Context, r *pb.GetReferralInfoRequest) (*pb.GetReferralInfoResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	code, invited, earned, err := s.referrals.GetReferralInfo(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetReferralInfo: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "referral lookup failed")
	}
	return &pb.GetReferralInfoResponse{Code: code, InvitedCount: int32(invited), EarnedMicros: earned}, nil
}
