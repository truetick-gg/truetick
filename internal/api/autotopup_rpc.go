package api

import (
	"context"
	"errors"
	"log"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/billing"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// sanity-потолок порога: выше $10 порог теряет смысл «скоро ноль» и
// превращается в вечный спам-триггер.
const maxAutoTopUpThresholdMicros = int64(10_000_000)

func (s *Service) GetAutoTopUpSettings(ctx context.Context, r *pb.GetAutoTopUpSettingsRequest) (*pb.AutoTopUpSettingsResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	a, err := s.autotopup.GetAutoTopUpSettings(ctx, r.AccountId)
	if errors.Is(err, store.ErrAutoTopUpNotConfigured) {
		return &pb.AutoTopUpSettingsResponse{Settings: &pb.AutoTopUpSettings{
			Enabled:          false,
			ThresholdMicros:  billing.DefaultAutoTopUpThresholdMicros,
			AmountMicros:     billing.DefaultAutoTopUpAmountMicros,
			MonthlyCapMicros: billing.DefaultAutoTopUpCapMicros,
		}}, nil
	}
	if err != nil {
		log.Printf("GetAutoTopUpSettings: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "auto top-up lookup failed")
	}
	return &pb.AutoTopUpSettingsResponse{Settings: toPBAutoTopUp(a)}, nil
}

func (s *Service) SetAutoTopUpSettings(ctx context.Context, r *pb.SetAutoTopUpSettingsRequest) (*pb.AutoTopUpSettingsResponse, error) {
	if r.AccountId == "" || r.Settings == nil {
		return nil, status.Error(codes.InvalidArgument, "account_id and settings required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	in := r.Settings
	if in.ThresholdMicros <= 0 || in.ThresholdMicros > maxAutoTopUpThresholdMicros {
		return nil, status.Error(codes.InvalidArgument, "threshold must be within $0..$10")
	}
	if !slices.Contains(billing.AutoTopUpAllowedAmounts, in.AmountMicros) {
		return nil, status.Error(codes.InvalidArgument, "amount must match an available top-up package")
	}
	if in.MonthlyCapMicros < in.AmountMicros {
		return nil, status.Error(codes.InvalidArgument, "monthly cap must be at least the top-up amount")
	}
	a := store.AutoTopUpSettings{
		AccountID:        r.AccountId,
		Enabled:          in.Enabled,
		ThresholdMicros:  in.ThresholdMicros,
		AmountMicros:     in.AmountMicros,
		MonthlyCapMicros: in.MonthlyCapMicros,
	}
	if err := s.autotopup.UpsertAutoTopUpSettings(ctx, a); err != nil {
		log.Printf("SetAutoTopUpSettings: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "auto top-up save failed")
	}
	return &pb.AutoTopUpSettingsResponse{Settings: toPBAutoTopUp(a)}, nil
}

func (s *Service) GetSpendForecast(ctx context.Context, r *pb.GetSpendForecastRequest) (*pb.GetSpendForecastResponse, error) {
	if r.AccountId == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	burn, days, err := s.autotopup.WalletBurn7d(ctx, r.AccountId)
	if err != nil {
		log.Printf("GetSpendForecast: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "spend forecast failed")
	}
	return &pb.GetSpendForecastResponse{WeeklyBurnMicros: burn, ActiveDays: days}, nil
}

func toPBAutoTopUp(a store.AutoTopUpSettings) *pb.AutoTopUpSettings {
	return &pb.AutoTopUpSettings{
		Enabled:          a.Enabled,
		ThresholdMicros:  a.ThresholdMicros,
		AmountMicros:     a.AmountMicros,
		MonthlyCapMicros: a.MonthlyCapMicros,
	}
}
