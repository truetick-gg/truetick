package api

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func TestAdminSetAccountMaxRamValidation(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()

	// Values that must be rejected: <2048, not a multiple of 2048, >57344.
	bad := []int32{0, 1024, 3000, 59392, 65536}
	for _, mb := range bad {
		if _, err := svc.AdminSetAccountMaxRam(ctx, &pb.AdminSetAccountMaxRamRequest{AccountId: "a", MaxRamMb: mb}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("max_ram_mb=%d must be InvalidArgument, got %v", mb, err)
		}
	}

	// Missing account_id must also be InvalidArgument.
	if _, err := svc.AdminSetAccountMaxRam(ctx, &pb.AdminSetAccountMaxRamRequest{AccountId: "", MaxRamMb: 4096}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty account_id must be InvalidArgument")
	}

	// Non-admin caller must be PermissionDenied.
	if _, err := svc.AdminSetAccountMaxRam(platformCtx("nobody"), &pb.AdminSetAccountMaxRamRequest{AccountId: "a", MaxRamMb: 32768}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin must be PermissionDenied")
	}

	// Valid call: boundary values 2048 and 57344 (a whole node) must succeed.
	for _, mb := range []int32{2048, 4096, 16384, 24576, 32768, 57344} {
		if _, err := svc.AdminSetAccountMaxRam(ctx, &pb.AdminSetAccountMaxRamRequest{AccountId: "a", MaxRamMb: mb}); err != nil {
			t.Fatalf("max_ram_mb=%d must succeed, got %v", mb, err)
		}
	}
}

func TestAdminSetAccountMaxRamReturnsCeiling(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()

	out, err := svc.AdminSetAccountMaxRam(ctx, &pb.AdminSetAccountMaxRamRequest{AccountId: "acc-x", MaxRamMb: 24576})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.MaxRamMb != 24576 {
		t.Fatalf("MaxRamMb = %d, want 24576", out.MaxRamMb)
	}
	if fa.maxRam != 24576 {
		t.Fatalf("fakeAdmin.maxRam = %d, want 24576", fa.maxRam)
	}
}

func TestGetAccountLimitsReturnsCeiling(t *testing.T) {
	const callerAcct = "acc-limits"
	fa := &fakeAdmin{maxRam: 24576}
	svc := newAdminSvc(fa)
	// ownerCtx sets x-account-id and x-actor-kind: account; requireMemberOf("member")
	// passes because the caller declares it acts for the whole account.
	ctx := ownerCtx(callerAcct)

	out, err := svc.GetAccountLimits(ctx, &pb.GetAccountLimitsRequest{AccountId: callerAcct})
	if err != nil {
		t.Fatalf("GetAccountLimits: %v", err)
	}
	if out.MaxRamMb != 24576 {
		t.Fatalf("MaxRamMb = %d, want 24576", out.MaxRamMb)
	}
}

func TestGetAccountLimitsDefaultCeiling(t *testing.T) {
	// When no per-account ceiling has been set, fakeAdmin returns 16384.
	const callerAcct = "acc-default"
	fa := &fakeAdmin{} // maxRam==0 → fakeAdmin returns 16384
	svc := newAdminSvc(fa)
	ctx := ownerCtx(callerAcct)

	out, err := svc.GetAccountLimits(ctx, &pb.GetAccountLimitsRequest{AccountId: callerAcct})
	if err != nil {
		t.Fatalf("GetAccountLimits: %v", err)
	}
	if out.MaxRamMb != 16384 {
		t.Fatalf("MaxRamMb = %d, want 16384 (default)", out.MaxRamMb)
	}
}

func TestGetAccountLimitsRejectsMismatchedAccount(t *testing.T) {
	// Caller asserting a different account must be PermissionDenied.
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := ownerCtx("acc-A")

	if _, err := svc.GetAccountLimits(ctx, &pb.GetAccountLimitsRequest{AccountId: "acc-B"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("account mismatch must be PermissionDenied, got %v", err)
	}
}

// TestAdminSetAccountMaxServersValidation mirrors
// TestAdminSetAccountMaxRamValidation (final review #3, 2026-08-16):
// AdminSetAccountMaxServers is a straight mirror of AdminSetAccountMaxRam,
// minus the RAM tier bounds — there is no hardware-driven tier ladder for a
// server count, so the only invariant is "non-negative" (0 = clear the
// override), the same shape AdminSetServerDiskQuota already uses.
func TestAdminSetAccountMaxServersValidation(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()

	if _, err := svc.AdminSetAccountMaxServers(ctx, &pb.AdminSetAccountMaxServersRequest{AccountId: "a", MaxServers: -1}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("negative max_servers must be InvalidArgument, got %v", err)
	}
	if _, err := svc.AdminSetAccountMaxServers(ctx, &pb.AdminSetAccountMaxServersRequest{AccountId: "", MaxServers: 8}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty account_id must be InvalidArgument")
	}
	if _, err := svc.AdminSetAccountMaxServers(platformCtx("nobody"), &pb.AdminSetAccountMaxServersRequest{AccountId: "a", MaxServers: 8}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin must be PermissionDenied")
	}
	// 0 (clear the override) and a positive value must both succeed.
	for _, n := range []int32{0, 1, 8, 100} {
		if _, err := svc.AdminSetAccountMaxServers(ctx, &pb.AdminSetAccountMaxServersRequest{AccountId: "a", MaxServers: n}); err != nil {
			t.Fatalf("max_servers=%d must succeed, got %v", n, err)
		}
	}
}

func TestAdminSetAccountMaxServersReturnsCeiling(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()

	out, err := svc.AdminSetAccountMaxServers(ctx, &pb.AdminSetAccountMaxServersRequest{AccountId: "acc-x", MaxServers: 8})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.MaxServers != 8 {
		t.Fatalf("MaxServers = %d, want 8", out.MaxServers)
	}
	if fa.maxServers != 8 {
		t.Fatalf("fakeAdmin.maxServers = %d, want 8", fa.maxServers)
	}
}

// TestGetAccountLimitsIncludesMaxServers proves GetAccountLimits reads the
// SAME override AdminSetAccountMaxServers writes (via Billing.AccountMaxServers,
// unchanged) — an admin control with no way to show the current value would
// be a worse mirror of AdminMaxRamForm's own UX than the one this task ships.
func TestGetAccountLimitsIncludesMaxServers(t *testing.T) {
	const callerAcct = "acc-limits-servers"
	fa := &fakeAdmin{}
	fb := &fakeBilling{maxServers: map[string]int32{callerAcct: 8}}
	svc := newAdminSvcWithBilling(fa, fb)
	ctx := ownerCtx(callerAcct)

	out, err := svc.GetAccountLimits(ctx, &pb.GetAccountLimitsRequest{AccountId: callerAcct})
	if err != nil {
		t.Fatalf("GetAccountLimits: %v", err)
	}
	if out.MaxServers != 8 {
		t.Fatalf("MaxServers = %d, want 8", out.MaxServers)
	}
}

func TestGetAccountLimitsReportsEffectiveDiscount(t *testing.T) {
	const acct = "acc-disc"
	future := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	fb := &fakeBilling{discounts: map[string]store.AccountDiscount{
		acct: {Bps: 5000, Until: &future, Note: "by admin@truetick.gg 2026-09-02: partner: ELM SMP"},
	}}
	svc := newAdminSvcWithBilling(&fakeAdmin{}, fb)
	svc.now = func() time.Time { return time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC) }

	out, err := svc.GetAccountLimits(ownerCtx(acct), &pb.GetAccountLimitsRequest{AccountId: acct})
	if err != nil {
		t.Fatalf("GetAccountLimits: %v", err)
	}
	if out.DiscountBps != 5000 || out.DiscountUntil == nil || !out.DiscountUntil.AsTime().Equal(future) || out.DiscountNote == "" {
		t.Fatalf("limits = %+v, want bps 5000 + until + note", out)
	}
}

func TestGetAccountLimitsHidesExpiredDiscount(t *testing.T) {
	const acct = "acc-disc-old"
	past := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	fb := &fakeBilling{discounts: map[string]store.AccountDiscount{acct: {Bps: 5000, Until: &past, Note: "old"}}}
	svc := newAdminSvcWithBilling(&fakeAdmin{}, fb)
	svc.now = func() time.Time { return time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC) }

	out, err := svc.GetAccountLimits(ownerCtx(acct), &pb.GetAccountLimitsRequest{AccountId: acct})
	if err != nil {
		t.Fatalf("GetAccountLimits: %v", err)
	}
	if out.DiscountBps != 0 || out.DiscountUntil != nil || out.DiscountNote != "" {
		t.Fatalf("expired discount leaked: %+v", out)
	}
}

func TestListLedgerCarriesListAmount(t *testing.T) {
	const acct = "acc-ledger-list"
	list := int64(-400_000)
	fb := &fakeBilling{ledger: []store.LedgerEntry{
		{ID: 2, AccountID: acct, Kind: "flat", AmountMicros: -200_000, ListAmountMicros: &list},
		{ID: 1, AccountID: acct, Kind: "topup", AmountMicros: 10_000_000},
	}}
	svc := newAdminSvcWithBilling(&fakeAdmin{}, fb)
	out, err := svc.ListLedger(ownerCtx(acct), &pb.ListLedgerRequest{AccountId: acct})
	if err != nil {
		t.Fatalf("ListLedger: %v", err)
	}
	if out.Entries[0].ListAmountMicros == nil || *out.Entries[0].ListAmountMicros != -400_000 {
		t.Fatalf("flat row list = %v, want -400000", out.Entries[0].ListAmountMicros)
	}
	if out.Entries[1].ListAmountMicros != nil {
		t.Fatalf("topup row must have no list amount")
	}
}
