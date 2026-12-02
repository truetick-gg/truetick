package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// JoinFreeWaitlist adds the account to region's honest-scarcity waitlist
// (free-tier public funnel spec, Task B3). Idempotent while waiting — the
// UNIQUE account_id column makes joining twice (even for a different region)
// a no-op after the first insert holds the account's one waitlist slot. An
// already-CLAIMED entry re-queues at the back instead (InsertWaitlist's
// conflict clause), so an account that lost its free server can wait again.
// Owner-gated, mirrors SetSpendCap.
func (s *Service) JoinFreeWaitlist(ctx context.Context, r *pb.JoinFreeWaitlistRequest) (*pb.JoinFreeWaitlistResponse, error) {
	if FreePlanEnded {
		return nil, errFreePlanEnded
	}
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if r.Region == "" {
		return nil, status.Error(codes.InvalidArgument, "region required")
	}
	if _, err := s.waitlist.InsertWaitlist(ctx, r.AccountId, r.Region); err != nil {
		log.Printf("JoinFreeWaitlist: account %q region %q: %v", r.AccountId, r.Region, err)
		return nil, status.Error(codes.Internal, "waitlist join failed")
	}
	return &pb.JoinFreeWaitlistResponse{}, nil
}

// GetWaitlistStatus reports whether the account is on a waitlist and its
// current GLOBAL FIFO position across all free regions — matching the notify
// order (OldestUnnotifiedWaitlist); region is requested-region telemetry
// (on_list=false/position=0 when not listed). A pure,
// non-destructive read — any member of the account may call it (matches
// GetFreeUsage), unlike the owner-gated Join/Leave writes that consume or
// release the account's scarce waitlist slot. Does extra store round-trips
// (GetWaitlistByAccount then WaitlistPosition, which itself re-reads via
// GetWaitlistByAccount internally) — a Leave racing in between yields a
// briefly-stale position; accepted for the pilot, not wrapped in a retry loop.
func (s *Service) GetWaitlistStatus(ctx context.Context, r *pb.GetWaitlistStatusRequest) (*pb.GetWaitlistStatusResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	if FreePlanEnded {
		return &pb.GetWaitlistStatusResponse{}, nil // no waitlist without a free plan
	}
	entry, err := s.waitlist.GetWaitlistByAccount(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetWaitlistStatus: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "waitlist lookup failed")
	}
	// A claimed entry is not a place in line: the account already got its free
	// slot, and the notifier skips claimed rows — reporting a position here
	// shows a number that never moves.
	if entry == nil || entry.ClaimedAt != nil {
		return &pb.GetWaitlistStatusResponse{}, nil // honest empty state: not on a list
	}
	pos, err := s.waitlist.WaitlistPosition(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetWaitlistStatus: position: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "waitlist lookup failed")
	}
	return &pb.GetWaitlistStatusResponse{OnList: true, Position: int32(pos), Region: entry.Region}, nil
}

// LeaveFreeWaitlist removes the account's waitlist entry (explicit opt-out).
// Idempotent in effect: leaving twice, or leaving when never on a list, is
// not an error — B1's DeleteWaitlist is a plain DELETE, 0 rows affected is fine.
func (s *Service) LeaveFreeWaitlist(ctx context.Context, r *pb.LeaveFreeWaitlistRequest) (*pb.LeaveFreeWaitlistResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if err := s.waitlist.DeleteWaitlist(ctx, r.AccountId); err != nil {
		log.Printf("LeaveFreeWaitlist: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "waitlist leave failed")
	}
	return &pb.LeaveFreeWaitlistResponse{}, nil
}
