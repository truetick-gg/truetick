package api

import (
	"context"
	"errors"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// RedeemPromo credits a founder-issued promo code to the account's wallet.
// NotFound deliberately covers both unknown and expired codes (no probing oracle).
func (s *Service) RedeemPromo(ctx context.Context, r *pb.RedeemPromoRequest) (*pb.RedeemPromoResponse, error) {
	code := strings.TrimSpace(r.Code)
	if r.AccountId == "" || code == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id and code are required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if strings.EqualFold(code, EmeraldCode) {
		return s.redeemEmerald(ctx, r.AccountId)
	}
	micros, err := s.billing.RedeemPromo(ctx, r.AccountId, code)
	switch {
	case errors.Is(err, store.ErrPromoNotFound):
		return nil, status.Error(codes.NotFound, "invalid or expired code")
	case errors.Is(err, store.ErrPromoAlreadyUsed):
		return nil, status.Error(codes.AlreadyExists, "code already used")
	case errors.Is(err, store.ErrPromoExhausted):
		return nil, status.Error(codes.FailedPrecondition, "code is no longer available")
	case err != nil:
		log.Printf("RedeemPromo: account %q code %q: %v", r.AccountId, code, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.RedeemPromoResponse{CreditedMicros: micros}, nil
}
