package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func TestRedeemPromoErrorMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code codes.Code
	}{
		{"notfound", store.ErrPromoNotFound, codes.NotFound},
		{"used", store.ErrPromoAlreadyUsed, codes.AlreadyExists},
		{"exhausted", store.ErrPromoExhausted, codes.FailedPrecondition},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, _ := newAlertSvc()
			svc.billing.(*fakeBilling).promoErr = c.err
			_, err := svc.RedeemPromo(ownerCtx("a"), &pb.RedeemPromoRequest{AccountId: "a", Code: "X"})
			if status.Code(err) != c.code {
				t.Fatalf("got %v, want %v", status.Code(err), c.code)
			}
		})
	}
	t.Run("ok", func(t *testing.T) {
		svc, _ := newAlertSvc()
		svc.billing.(*fakeBilling).promoMicros = 5_000_000
		res, err := svc.RedeemPromo(ownerCtx("a"), &pb.RedeemPromoRequest{AccountId: "a", Code: "X"})
		if err != nil || res.CreditedMicros != 5_000_000 {
			t.Fatalf("ok case: res=%v err=%v", res, err)
		}
	})
	t.Run("validation", func(t *testing.T) {
		svc, _ := newAlertSvc()
		// empty account_id/code must be InvalidArgument BEFORE the auth gate
		if _, err := svc.RedeemPromo(context.Background(), &pb.RedeemPromoRequest{AccountId: "", Code: ""}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("want InvalidArgument, got %v", status.Code(err))
		}
	})
	t.Run("unauthenticated", func(t *testing.T) {
		svc, _ := newAlertSvc()
		_, err := svc.RedeemPromo(context.Background(), &pb.RedeemPromoRequest{AccountId: "a", Code: "X"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("want PermissionDenied for unauthenticated caller, got %v", status.Code(err))
		}
	})
	t.Run("cross_account", func(t *testing.T) {
		svc, _ := newAlertSvc()
		// caller owns "b" but tries to redeem for "a" — must be PermissionDenied
		_, err := svc.RedeemPromo(ownerCtx("b"), &pb.RedeemPromoRequest{AccountId: "a", Code: "X"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("want PermissionDenied for cross-account redeem, got %v", status.Code(err))
		}
	})
}
