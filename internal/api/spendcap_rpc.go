package api

import (
	"context"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// Monthly spend-cap range (spend-cap spec, Task 6): 0 disables the cap;
// otherwise it must fall within $1..$1000. Below $1 the cap would sleep a
// metered server before a single join could finish; above $1000 it stops
// functioning as a meaningful ceiling.
const (
	minSpendCapMicros = int64(1_000_000)     // $1
	maxSpendCapMicros = int64(1_000_000_000) // $1000
)

// GetSpendCap returns the account's configured monthly metered-spend ceiling
// (0 = disabled) plus the live month-to-date metered spend (excludes flat
// charges), so the panel can render "$X of $Y spent this month". Owner-gated
// like GetAutoTopUpSettings — the panel is owner-gated anyway, so there is
// no separate member-read use case yet (symmetric with SetSpendCap).
func (s *Service) GetSpendCap(ctx context.Context, r *pb.GetSpendCapRequest) (*pb.SpendCapResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	capMicros, err := s.spendCap.SpendCap(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetSpendCap: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "spend cap lookup failed")
	}
	spend, err := s.spendCap.MonthSpend(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetSpendCap: month spend: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "spend cap lookup failed")
	}
	return &pb.SpendCapResponse{CapMicros: capMicros, MonthSpendMicros: spend}, nil
}

// SetSpendCap sets (or clears, with 0) the account's monthly metered-spend
// ceiling. Owner-gated (mirrors SetAutoTopUpSettings).
func (s *Service) SetSpendCap(ctx context.Context, r *pb.SetSpendCapRequest) (*pb.SpendCapResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if r.CapMicros != 0 && (r.CapMicros < minSpendCapMicros || r.CapMicros > maxSpendCapMicros) {
		return nil, status.Error(codes.InvalidArgument, "spend cap must be between $1 and $1000")
	}
	if err := s.spendCap.SetSpendCap(ctx, r.AccountId, r.CapMicros); err != nil {
		log.Printf("SetSpendCap: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "spend cap save failed")
	}
	spend, err := s.spendCap.MonthSpend(ctx, r.AccountId)
	if err != nil {
		log.Printf("SetSpendCap: month spend: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "spend cap save failed")
	}
	return &pb.SpendCapResponse{CapMicros: r.CapMicros, MonthSpendMicros: spend}, nil
}
