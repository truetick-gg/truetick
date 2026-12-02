package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// emeraldBilling is fakeBilling plus the account-age read EMERALD needs.
type emeraldBilling struct {
	*fakeBilling
	created map[string]time.Time
}

func (b *emeraldBilling) AccountCreatedAt(_ context.Context, a string) (time.Time, error) {
	return b.created[a], nil
}

func emeraldSvc(t *testing.T, created time.Time, now time.Time) (*Service, *fakeAdmin, *emeraldBilling) {
	t.Helper()
	svc, _ := newAlertSvc()
	eb := &emeraldBilling{fakeBilling: svc.billing.(*fakeBilling), created: map[string]time.Time{"a": created}}
	svc.billing = eb
	fa := &fakeAdmin{}
	svc.admin = fa
	svc.now = func() time.Time { return now }
	return svc, fa, eb
}

// A new account (created on or after November 5) gets 30% through December 7,
// tagged "promo EMERALD", case-insensitively, with no wallet credit.
func TestEmeraldNewAccountGetsDiscount(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	svc, fa, _ := emeraldSvc(t, time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC), now)
	res, err := svc.RedeemPromo(ownerCtx("a"), &pb.RedeemPromoRequest{AccountId: "a", Code: " emerald "})
	if err != nil || res.CreditedMicros != 0 {
		t.Fatalf("res=%v err=%v", res, err)
	}
	if fa.discountAccount != "a" || fa.discountBps != 3000 || fa.discountNote != "promo EMERALD" || fa.discountUntil == nil ||
		!fa.discountUntil.Equal(time.Date(2026, 12, 7, 23, 59, 59, 0, time.UTC)) {
		t.Fatalf("discount set %+v", fa)
	}
}

// Old accounts, a second use, a bigger existing discount and a late redeem
// are refused, and none of them reaches the store.
func TestEmeraldRefusals(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	newAcc := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		created time.Time
		now     time.Time
		disc    store.AccountDiscount
		code    codes.Code
		msg     string
	}{
		{"old account", time.Date(2026, 11, 4, 23, 0, 0, 0, time.UTC), now, store.AccountDiscount{}, codes.FailedPrecondition, "new accounts"},
		{"used", newAcc, now, store.AccountDiscount{Bps: 3000, Note: "promo EMERALD"}, codes.AlreadyExists, "already used"},
		{"bigger discount", newAcc, now, store.AccountDiscount{Bps: 5000, Note: "partner"}, codes.FailedPrecondition, "bigger discount"},
		{"comped (free)", newAcc, now, store.AccountDiscount{Bps: store.CompBps, Until: ptrTime(time.Date(2026, 12, 1, 23, 59, 59, 0, time.UTC)), Note: "free until shutdown"}, codes.FailedPrecondition, "already free until December 1, 2026"},
		{"after the end", newAcc, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), store.AccountDiscount{}, codes.NotFound, "expired"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, fa, eb := emeraldSvc(t, c.created, c.now)
			eb.discounts = map[string]store.AccountDiscount{"a": c.disc}
			_, err := svc.RedeemPromo(ownerCtx("a"), &pb.RedeemPromoRequest{AccountId: "a", Code: "EMERALD"})
			if status.Code(err) != c.code || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("err %v, want %v containing %q", err, c.code, c.msg)
			}
			if fa.discountAccount != "" {
				t.Fatalf("a refusal reached the store: %+v", fa)
			}
		})
	}
}

// While the free plan is closed, a free-plan create is refused before anything else.
func TestFreePlanEndedRefusesCreate(t *testing.T) {
	FreePlanEnded = true
	t.Cleanup(func() { FreePlanEnded = false })
	svc, _ := newAlertSvc()
	_, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{Id: "f1", Hostname: "f1", Container: "mc_f1", RamMb: 2048, AccountId: "a", Plan: "free"})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "free plan has ended") {
		t.Fatalf("got %v", err)
	}
}

// With the free plan closed, no region advertises free slots and the waitlist
// can't be joined.
func TestFreePlanEndedHidesFreeEverywhere(t *testing.T) {
	FreePlanEnded = true
	t.Cleanup(func() { FreePlanEnded = false })
	svc, _ := newAlertSvc()
	av, err := svc.GetFreeAvailability(context.Background(), &pb.GetFreeAvailabilityRequest{})
	if err != nil || len(av.Regions) != 0 {
		t.Fatalf("availability %v err %v", av, err)
	}
	if _, err := svc.JoinFreeWaitlist(ownerCtx("a"), &pb.JoinFreeWaitlistRequest{AccountId: "a"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("waitlist join: %v", err)
	}
}

// With unpaid credit ended: new accounts start at $0, a referred account gets
// no bonus, and Earn takes no submissions.
func TestUnpaidCreditEnded(t *testing.T) {
	svc, _ := newAlertSvc()
	svc.signupCreditMicros = 1_000_000
	svc.referralRefereeBonusMicros = 500_000
	if svc.signupCredit() != 1_000_000 || svc.refereeBonus() != 500_000 {
		t.Fatal("switch off: the configured credits apply")
	}
	UnpaidCreditEnded = true
	t.Cleanup(func() { UnpaidCreditEnded = false })
	if svc.signupCredit() != 0 || svc.refereeBonus() != 0 {
		t.Fatalf("switch on: signup %d referee %d, want 0 and 0", svc.signupCredit(), svc.refereeBonus())
	}
	if _, err := svc.SubmitContribution(ownerCtx("a"), &pb.SubmitContributionRequest{AccountId: "a"}); status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "Earn program has ended") {
		t.Fatalf("earn submission: %v", err)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
