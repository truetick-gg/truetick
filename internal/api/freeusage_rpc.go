package api

import (
	"context"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// monthKeyUTC formats t as the free-tier grant's monthly bucket key ('YYYY-MM',
// UTC-normalized so a near-midnight call never reads the wrong month's counter).
// Mirrors billing.monthKeyUTC (unexported in that package; duplicated here to
// avoid an api -> billing import solely for a one-line format helper).
func monthKeyUTC(t time.Time) string {
	return t.UTC().Format("2006-01")
}

// GetFreeUsage returns the account's free-tier usage for the current UTC
// calendar month: the configured monthly grant (freeGrantSeconds, wired via
// SetFreeGrantSeconds) and the accumulated awake-seconds so far (Task 5's
// free_awake_usage counter). Meaningful regardless of the caller's current
// plan (an account that switched off free still has a usage history).
func (s *Service) GetFreeUsage(ctx context.Context, r *pb.GetFreeUsageRequest) (*pb.GetFreeUsageResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	used, err := s.billing.FreeAwakeSeconds(ctx, r.AccountId, monthKeyUTC(time.Now()))
	if err != nil {
		log.Printf("GetFreeUsage: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "free usage lookup failed")
	}
	return &pb.GetFreeUsageResponse{GrantSeconds: s.freeGrantSeconds, UsedSeconds: used}, nil
}
