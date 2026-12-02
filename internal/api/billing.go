package api

import (
	"context"
	"errors"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func (s *Service) GetWallet(ctx context.Context, r *pb.GetWalletRequest) (*pb.Wallet, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	w, err := s.billing.GetWallet(ctx, r.AccountId)
	if errors.Is(err, store.ErrUnknownAccount) {
		return nil, status.Errorf(codes.NotFound, "account %q not found", r.AccountId)
	}
	if err != nil {
		log.Printf("GetWallet: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.Wallet{AccountId: w.AccountID, BalanceMicros: w.BalanceMicros}, nil
}

func (s *Service) TopUp(ctx context.Context, r *pb.TopUpRequest) (*pb.Wallet, error) {
	if r.AmountMicros <= 0 {
		return nil, status.Error(codes.InvalidArgument, "amount_micros must be > 0")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	w, err := s.billing.TopUp(ctx, r.AccountId, r.AmountMicros)
	if err != nil {
		log.Printf("TopUp: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.Wallet{AccountId: w.AccountID, BalanceMicros: w.BalanceMicros}, nil
}

func (s *Service) GetAccountLimits(ctx context.Context, r *pb.GetAccountLimitsRequest) (*pb.AccountLimits, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	mb, err := s.admin.AccountMaxRam(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetAccountLimits: %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// MaxServers (final review #3, 2026-08-16): the read side of the
	// per-account server-cap override already existed on Billing
	// (effectiveMaxServers/capacity.go's own consumer) — surfaced here too so
	// the admin control AdminSetAccountMaxServers ships with can show the
	// CURRENT value, the same way AdminMaxRamForm shows maxRamMb above.
	maxServers, err := s.billing.AccountMaxServers(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetAccountLimits: max_servers %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	d, err := s.billing.AccountDiscount(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetAccountLimits: discount %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.AccountLimits{MaxRamMb: mb, MaxServers: maxServers}
	// Effective, not stored: an expired discount is reported as none so no
	// panel surface has to reason about time (ADR-0076, spec §4.2).
	if bps := store.EffectiveDiscountBps(d.Bps, d.Until, s.now()); bps > 0 {
		out.DiscountBps = bps
		out.DiscountNote = d.Note
		if d.Until != nil {
			out.DiscountUntil = timestamppb.New(*d.Until)
		}
	}
	return out, nil
}

func (s *Service) ListLedger(ctx context.Context, r *pb.ListLedgerRequest) (*pb.ListLedgerResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	limit := r.Limit
	if limit <= 0 {
		limit = 50
	}
	entries, err := s.billing.ListLedger(ctx, r.AccountId, limit)
	if err != nil {
		log.Printf("ListLedger: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListLedgerResponse{}
	for _, e := range entries {
		out.Entries = append(out.Entries, &pb.LedgerEntry{
			Id:               e.ID,
			AccountId:        e.AccountID,
			Ts:               timestamppb.New(e.TS),
			AmountMicros:     e.AmountMicros,
			Kind:             e.Kind,
			ServerId:         e.ServerID,
			Note:             e.Note,
			ListAmountMicros: e.ListAmountMicros,
		})
	}
	return out, nil
}
