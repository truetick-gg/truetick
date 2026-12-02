package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/payments"
)

// CreateCheckoutLink creates a Paddle checkout that funds the CALLER's own wallet
// (account from the bound key/session, never client-supplied). Amount is validated
// here (authority): whole USD within [payments.MinTopUpUSD, payments.MaxTopUpUSD].
// Inert with a clear error when Paddle env is unset (s.checkout == nil).
//
// Owner-only, symmetric with TopUp (billing.go) — money moves in either way,
// and the wallet page is already owner-only (wallet/page.tsx calls notFound()
// for a non-owner). The gate checks role on acc (the CALLER's own account,
// from x-account-id), NOT r.AccountId: this RPC has always ignored
// r.AccountId for the funded account (TestCreateCheckoutLinkUsesCallerNotRequest
// pins that), and a request-supplied account_id is never trusted for who gets
// funded, so it must not be trusted for the role check either — a gate keyed
// on r.AccountId would reject a caller whose request carries a mismatched (or
// stale) account_id even though funds still went to their own account, which
// is not the defect ADR-0077's instrument found.
func (s *Service) CreateCheckoutLink(ctx context.Context, r *pb.CreateCheckoutLinkRequest) (*pb.CreateCheckoutLinkResponse, error) {
	if ServiceClosing {
		return nil, closedForShutdown("top-ups")
	}
	acc := callerAccount(ctx)
	if acc == "" {
		return nil, status.Error(codes.PermissionDenied, "missing caller account")
	}
	if err := s.requireMemberOf(ctx, acc, "owner"); err != nil {
		return nil, err
	}
	if s.checkout == nil {
		return nil, status.Error(codes.FailedPrecondition, "top-up is temporarily unavailable; try again later or contact support")
	}
	amount := int(r.AmountUsd)
	if amount < payments.MinTopUpUSD || amount > payments.MaxTopUpUSD {
		return nil, status.Errorf(codes.InvalidArgument, "top-up amount must be a whole dollar amount between $%d and $%d", payments.MinTopUpUSD, payments.MaxTopUpUSD)
	}
	link, err := s.checkout.CreateCheckout(ctx, acc, amount)
	if errors.Is(err, payments.ErrUnsupportedAmount) {
		return nil, status.Errorf(codes.InvalidArgument, "top-up amount must be a whole dollar amount between $%d and $%d", payments.MinTopUpUSD, payments.MaxTopUpUSD)
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "could not create checkout")
	}
	return &pb.CreateCheckoutLinkResponse{CheckoutUrl: link.URL, TransactionId: link.TransactionID}, nil
}
