package api

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

var discountNow = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

func discountSvc(fa *fakeAdmin) *Service {
	svc := newAdminSvc(fa)
	svc.SetMaxDiscountBps(5000)
	svc.now = func() time.Time { return discountNow }
	return svc
}

func TestAdminSetAccountDiscountGates(t *testing.T) {
	fa := &fakeAdmin{}
	svc := discountSvc(fa)
	future := timestamppb.New(discountNow.Add(90 * 24 * time.Hour))

	if _, err := svc.AdminSetAccountDiscount(platformCtx("nobody"), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: 5000, DiscountUntil: future}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin must be PermissionDenied, got %v", err)
	}
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "", DiscountBps: 5000, DiscountUntil: future}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty account_id must be InvalidArgument, got %v", err)
	}
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: 5001, DiscountUntil: future}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bps above maxDiscountBps must be InvalidArgument, got %v", err)
	}
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: -1, DiscountUntil: future}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("negative bps must be InvalidArgument, got %v", err)
	}
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: 5000}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bps > 0 without until must be InvalidArgument (no open-ended discounts), got %v", err)
	}
	past := timestamppb.New(discountNow.Add(-time.Hour))
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: 5000, DiscountUntil: past}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("until in the past must be InvalidArgument, got %v", err)
	}
	if fa.discountAccount != "" {
		t.Fatalf("a refused request must not reach the store: %+v", fa)
	}
}

func TestAdminSetAccountDiscountStoresAndStampsNote(t *testing.T) {
	fa := &fakeAdmin{}
	svc := discountSvc(fa)
	until := discountNow.Add(90 * 24 * time.Hour)

	out, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{
		AccountId: "acc-p", DiscountBps: 5000, DiscountUntil: timestamppb.New(until), Note: "partner: ELM SMP\r\ninjected",
	})
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if fa.discountAccount != "acc-p" || fa.discountBps != 5000 || fa.discountUntil == nil || !fa.discountUntil.Equal(until) {
		t.Fatalf("store call = %+v", fa)
	}
	// Who/when travel in the note (no separate audit table row: server_audit is
	// server-keyed). CR/LF is stripped like every other admin-supplied string.
	if !strings.HasPrefix(fa.discountNote, "by admin@truetick.gg 2026-09-02: ") || strings.ContainsAny(fa.discountNote, "\r\n") {
		t.Fatalf("note = %q", fa.discountNote)
	}
	if out.DiscountBps != 5000 || out.DiscountUntil == nil || out.DiscountNote != fa.discountNote {
		t.Fatalf("response = %+v", out)
	}
}

func TestAdminSetAccountDiscountZeroClears(t *testing.T) {
	fa := &fakeAdmin{}
	svc := discountSvc(fa)
	out, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "acc-p", DiscountBps: 0, Note: "ignored"})
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if fa.discountAccount != "acc-p" || fa.discountBps != 0 || fa.discountUntil != nil || fa.discountNote != "" {
		t.Fatalf("clear must store 0/nil/\"\": %+v", fa)
	}
	if out.DiscountBps != 0 || out.DiscountUntil != nil || out.DiscountNote != "" {
		t.Fatalf("response after clear = %+v", out)
	}
}

func TestAdminSetAccountDiscountCeilingZeroDisables(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa) // maxDiscountBps never set → 0
	svc.now = func() time.Time { return discountNow }
	future := timestamppb.New(discountNow.Add(time.Hour))
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: 1, DiscountUntil: future}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("any discount with ceiling 0 must be InvalidArgument, got %v", err)
	}
}

// A comp (100 %) is allowed past the partner ceiling, still with an end date;
// anything between the ceiling and 100 % is not.
func TestAdminSetAccountDiscountComp(t *testing.T) {
	fa := &fakeAdmin{}
	svc := discountSvc(fa)
	future := timestamppb.New(discountNow.Add(30 * 24 * time.Hour))
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: 9000, DiscountUntil: future}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("90 %% must stay refused, got %v", err)
	}
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: store.CompBps}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("comp without an end date must be refused, got %v", err)
	}
	if _, err := svc.AdminSetAccountDiscount(platformCtx("nobody"), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: store.CompBps, DiscountUntil: future}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin comp must be PermissionDenied, got %v", err)
	}
	if _, err := svc.AdminSetAccountDiscount(adminCtx(), &pb.AdminSetAccountDiscountRequest{AccountId: "a", DiscountBps: store.CompBps, DiscountUntil: future}); err != nil {
		t.Fatalf("comp with an end date: %v", err)
	}
	if fa.discountBps != store.CompBps {
		t.Fatalf("stored bps = %d, want %d", fa.discountBps, store.CompBps)
	}
}
