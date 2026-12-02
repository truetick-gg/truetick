package api

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func TestAdminCreatePromoRequiresAdmin(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	// non-admin caller (no admin role in fakeAdmin for this account)
	_, err := svc.AdminCreatePromo(platformCtx("non-admin-acc"), &pb.AdminCreatePromoRequest{Code: "X", AmountMicros: 1, Source: "s", MaxUses: 1})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin: want PermissionDenied, got %v", status.Code(err))
	}
}

func TestAdminCreatePromoValidation(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()

	// amount_micros <= 0 → InvalidArgument
	if _, err := svc.AdminCreatePromo(ctx, &pb.AdminCreatePromoRequest{Code: "X", AmountMicros: 0, Source: "s", MaxUses: 1}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("amount<=0: want InvalidArgument, got %v", status.Code(err))
	}
	// empty code → InvalidArgument
	if _, err := svc.AdminCreatePromo(ctx, &pb.AdminCreatePromoRequest{Code: "   ", AmountMicros: 5_000_000, Source: "s", MaxUses: 1}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty code: want InvalidArgument, got %v", status.Code(err))
	}
	// empty source → InvalidArgument
	if _, err := svc.AdminCreatePromo(ctx, &pb.AdminCreatePromoRequest{Code: "GOOD", AmountMicros: 5_000_000, Source: "", MaxUses: 1}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty source: want InvalidArgument, got %v", status.Code(err))
	}
	// max_uses <= 0 → InvalidArgument
	if _, err := svc.AdminCreatePromo(ctx, &pb.AdminCreatePromoRequest{Code: "GOOD", AmountMicros: 5_000_000, Source: "reddit", MaxUses: 0}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("max_uses<=0: want InvalidArgument, got %v", status.Code(err))
	}
	// valid create with no expiry
	if _, err := svc.AdminCreatePromo(ctx, &pb.AdminCreatePromoRequest{Code: "GOOD", AmountMicros: 5_000_000, Source: "reddit", MaxUses: 10}); err != nil {
		t.Fatalf("valid create: %v", err)
	}
	// code must be uppercased
	if fa.lastPromoCode != "GOOD" {
		t.Fatalf("code not uppercased: got %q, want GOOD", fa.lastPromoCode)
	}
}

func TestAdminCreatePromoUppercasesCode(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()

	_, err := svc.AdminCreatePromo(ctx, &pb.AdminCreatePromoRequest{Code: "  launch25  ", AmountMicros: 1_000_000, Source: "twitter", MaxUses: 100})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if fa.lastPromoCode != "LAUNCH25" {
		t.Fatalf("want LAUNCH25, got %q", fa.lastPromoCode)
	}
}

func TestAdminCreatePromoDuplicateCode(t *testing.T) {
	fa := &fakeAdmin{createPromoErr: store.ErrPromoCodeExists}
	svc := newAdminSvc(fa)
	ctx := adminCtx()

	_, err := svc.AdminCreatePromo(ctx, &pb.AdminCreatePromoRequest{Code: "DUP", AmountMicros: 1_000_000, Source: "s", MaxUses: 1})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate: want AlreadyExists, got %v", status.Code(err))
	}
}

func TestAdminListPromosRequiresAdmin(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	_, err := svc.AdminListPromos(platformCtx("non-admin-acc"), &pb.AdminListPromosRequest{})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin: want PermissionDenied, got %v", status.Code(err))
	}
}

func TestAdminListPromosReturnsAll(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	exp := now.Add(24 * time.Hour)
	fa := &fakeAdmin{
		promos: []store.PromoSummary{
			{Code: "A25", AmountMicros: 5_000_000, Source: "reddit", MaxUses: 100, Used: 3, CreatedAt: now},
			{Code: "BETA", AmountMicros: 10_000_000, Source: "twitter", MaxUses: 50, Used: 0, ExpiresAt: &exp, CreatedAt: now},
		},
	}
	svc := newAdminSvc(fa)
	resp, err := svc.AdminListPromos(adminCtx(), &pb.AdminListPromosRequest{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(resp.Promos) != 2 {
		t.Fatalf("want 2 promos, got %d", len(resp.Promos))
	}
	a := resp.Promos[0]
	if a.Code != "A25" || a.AmountMicros != 5_000_000 || a.Used != 3 || a.ExpiresAtUnix != 0 {
		t.Fatalf("promo A25: %+v", a)
	}
	b := resp.Promos[1]
	if b.Code != "BETA" || b.ExpiresAtUnix != exp.Unix() {
		t.Fatalf("promo BETA expiry: %+v", b)
	}
}

func TestAdminDisablePromo(t *testing.T) {
	t.Run("requires admin", func(t *testing.T) {
		svc := newAdminSvc(&fakeAdmin{})
		_, err := svc.AdminDisablePromo(platformCtx("non-admin-acc"), &pb.AdminDisablePromoRequest{Code: "X"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("want PermissionDenied, got %v", status.Code(err))
		}
	})
	t.Run("empty code → InvalidArgument", func(t *testing.T) {
		svc := newAdminSvc(&fakeAdmin{})
		if _, err := svc.AdminDisablePromo(adminCtx(), &pb.AdminDisablePromoRequest{Code: "  "}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("want InvalidArgument, got %v", status.Code(err))
		}
	})
	t.Run("not found → NotFound", func(t *testing.T) {
		svc := newAdminSvc(&fakeAdmin{disablePromoErr: store.ErrPromoNotFound})
		if _, err := svc.AdminDisablePromo(adminCtx(), &pb.AdminDisablePromoRequest{Code: "GONE"}); status.Code(err) != codes.NotFound {
			t.Fatalf("want NotFound, got %v", status.Code(err))
		}
	})
	t.Run("success uppercases code", func(t *testing.T) {
		fa := &fakeAdmin{}
		svc := newAdminSvc(fa)
		resp, err := svc.AdminDisablePromo(adminCtx(), &pb.AdminDisablePromoRequest{Code: "  dis5 "})
		if err != nil {
			t.Fatalf("disable: %v", err)
		}
		if fa.lastPromoCode != "DIS5" {
			t.Fatalf("code not uppercased: got %q", fa.lastPromoCode)
		}
		if resp.Promo == nil || !resp.Promo.Disabled {
			t.Fatalf("response should report disabled promo: %+v", resp.Promo)
		}
	})
}

func TestAdminDeletePromo(t *testing.T) {
	t.Run("requires admin", func(t *testing.T) {
		svc := newAdminSvc(&fakeAdmin{})
		_, err := svc.AdminDeletePromo(platformCtx("non-admin-acc"), &pb.AdminDeletePromoRequest{Code: "X"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("want PermissionDenied, got %v", status.Code(err))
		}
	})
	t.Run("empty code → InvalidArgument", func(t *testing.T) {
		svc := newAdminSvc(&fakeAdmin{})
		if _, err := svc.AdminDeletePromo(adminCtx(), &pb.AdminDeletePromoRequest{Code: ""}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("want InvalidArgument, got %v", status.Code(err))
		}
	})
	t.Run("has redemptions → FailedPrecondition", func(t *testing.T) {
		svc := newAdminSvc(&fakeAdmin{deletePromoErr: store.ErrPromoHasRedemptions})
		if _, err := svc.AdminDeletePromo(adminCtx(), &pb.AdminDeletePromoRequest{Code: "USED"}); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("want FailedPrecondition, got %v", status.Code(err))
		}
	})
	t.Run("not found → NotFound", func(t *testing.T) {
		svc := newAdminSvc(&fakeAdmin{deletePromoErr: store.ErrPromoNotFound})
		if _, err := svc.AdminDeletePromo(adminCtx(), &pb.AdminDeletePromoRequest{Code: "GONE"}); status.Code(err) != codes.NotFound {
			t.Fatalf("want NotFound, got %v", status.Code(err))
		}
	})
	t.Run("success uppercases code", func(t *testing.T) {
		fa := &fakeAdmin{}
		svc := newAdminSvc(fa)
		if _, err := svc.AdminDeletePromo(adminCtx(), &pb.AdminDeletePromoRequest{Code: " del5 "}); err != nil {
			t.Fatalf("delete: %v", err)
		}
		if fa.lastPromoCode != "DEL5" {
			t.Fatalf("code not uppercased: got %q", fa.lastPromoCode)
		}
	})
}
