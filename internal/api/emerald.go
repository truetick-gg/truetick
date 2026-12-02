package api

import (
	"context"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// EMERALD (founder, 2026-11-05) is the launch promo with The Daily Emerald, a
// Minecraft news channel backing TrueTick for a month: 30% off everything for
// accounts created on or after EmeraldFrom, through December 7, 2026. It rides
// on the partner discount (ADR-0076): the billers already apply an account's
// discount_bps and the panel already captions it, so the code only sets it.
// The note "promo EMERALD" is how its redemptions are counted.
const (
	EmeraldCode       = "EMERALD"
	emeraldBps  int32 = 3000
	emeraldNote       = "promo EMERALD"
)

var (
	// EmeraldFrom: accounts created at or after this instant are "new".
	EmeraldFrom = time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	// emeraldUntil is the discount's last instant: through December 7 (UTC),
	// so the panel's caption reads December 7, not 8.
	emeraldUntil = time.Date(2026, 12, 7, 23, 59, 59, 0, time.UTC)
)

// accountCreatedAtReader is the one extra read EMERALD needs; *store.Store has
// it. Kept out of the Billing interface so its many fakes stay untouched.
type accountCreatedAtReader interface {
	AccountCreatedAt(ctx context.Context, accountID string) (time.Time, error)
}

// redeemEmerald gives accountID the EMERALD discount, or says why not. The
// caller (RedeemPromo) has already checked the caller owns the account.
func (s *Service) redeemEmerald(ctx context.Context, accountID string) (*pb.RedeemPromoResponse, error) {
	now := s.now()
	if now.After(emeraldUntil) {
		return nil, status.Error(codes.NotFound, "invalid or expired code")
	}
	rd, ok := s.billing.(accountCreatedAtReader)
	if !ok || s.admin == nil {
		log.Printf("RedeemPromo EMERALD: account %q: billing store can't read account age or admin store missing", accountID)
		return nil, status.Error(codes.Internal, "internal error")
	}
	created, err := rd.AccountCreatedAt(ctx, accountID)
	if err != nil {
		log.Printf("RedeemPromo EMERALD: account %q: created_at: %v", accountID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if created.Before(EmeraldFrom) {
		return nil, status.Error(codes.FailedPrecondition, "EMERALD is for new accounts created on or after November 5, 2026")
	}
	d, err := s.billing.AccountDiscount(ctx, accountID)
	if err != nil {
		log.Printf("RedeemPromo EMERALD: account %q: discount: %v", accountID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if d.Note == emeraldNote {
		return nil, status.Error(codes.AlreadyExists, "code already used")
	}
	active := d.Until == nil || d.Until.After(now)
	if active && store.IsComp(d.Bps) {
		msg := "Your servers are already free"
		if d.Until != nil {
			msg += " until " + d.Until.UTC().Format("January 2, 2006")
		}
		return nil, status.Error(codes.FailedPrecondition, msg+", so EMERALD isn't needed.")
	}
	if d.Bps >= emeraldBps && active {
		return nil, status.Error(codes.FailedPrecondition, "this account already has an equal or bigger discount")
	}
	until := emeraldUntil
	if err := s.admin.SetAccountDiscount(ctx, accountID, emeraldBps, &until, emeraldNote); err != nil {
		log.Printf("RedeemPromo EMERALD: account %q: set discount: %v", accountID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	log.Printf("promo EMERALD redeemed: account=%s bps=%d until=%s", accountID, emeraldBps, until.Format(time.RFC3339))
	return &pb.RedeemPromoResponse{CreditedMicros: 0}, nil
}
