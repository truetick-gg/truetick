package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

type fakeBilling struct {
	bal      int64
	ledger   []store.LedgerEntry
	count    int64 // CountServersByAccount return
	countErr error
	// maxServers backs AccountMaxServers, keyed by account id (task-9 per-account
	// server-cap override, ADR-0020). A missing key returns 0 = no override.
	maxServers    map[string]int32
	maxServersErr error
	freeCount     int64 // CountServersByAccountAndPlan("free") return
	freeCountErr  error
	freeUsedSecs  int64 // FreeAwakeSeconds return
	freeUsedErr   error
	// freeByNode / freeByNodeErr back CountFreeServersByNode (create-time
	// per-node existence gate, multi-node region spec §2.3, Task 3).
	freeByNode    map[string]int64
	freeByNodeErr error
	// ramByNode / ramByNodeErr back SumRamMBByNode (paid create-time
	// least-provisioned-node placement, multi-node region spec §2.3, Task 3).
	ramByNode    map[string]int64
	ramByNodeErr error
	walletPos    bool // WalletPositive return
	walletErr    error
	walletGetErr error // GetWallet return error
	promoMicros  int64
	promoErr     error
	// events backs WebhookEventExists (ADR-0045 idempotent resize charge,
	// Task 4 plumbing): eventID -> already-processed.
	events map[string]bool
	// discounts backs AccountDiscount (ADR-0076); a missing key = no discount.
	discounts    map[string]store.AccountDiscount
	discountsErr error
}

func (f *fakeBilling) GetWallet(_ context.Context, a string) (store.Wallet, error) {
	if f.walletGetErr != nil {
		return store.Wallet{}, f.walletGetErr
	}
	return store.Wallet{AccountID: a, BalanceMicros: f.bal}, nil
}
func (f *fakeBilling) TopUp(_ context.Context, a string, amt int64) (store.Wallet, error) {
	f.bal += amt
	return store.Wallet{AccountID: a, BalanceMicros: f.bal}, nil
}
func (f *fakeBilling) ListLedger(_ context.Context, _ string, _ int32) ([]store.LedgerEntry, error) {
	return f.ledger, nil
}
func (f *fakeBilling) CountServersByAccount(_ context.Context, _ string) (int64, error) {
	return f.count, f.countErr
}
func (f *fakeBilling) AccountMaxServers(_ context.Context, accountID string) (int32, error) {
	if f.maxServersErr != nil {
		return 0, f.maxServersErr
	}
	return f.maxServers[accountID], nil
}
func (f *fakeBilling) CountServersByAccountAndPlan(_ context.Context, _, _ string) (int64, error) {
	return f.freeCount, f.freeCountErr
}
func (f *fakeBilling) FreeAwakeSeconds(_ context.Context, _, _ string) (int64, error) {
	return f.freeUsedSecs, f.freeUsedErr
}
func (f *fakeBilling) CountFreeServersByNode(_ context.Context, nodeID string) (int64, error) {
	if f.freeByNodeErr != nil {
		return 0, f.freeByNodeErr
	}
	return f.freeByNode[nodeID], nil
}
func (f *fakeBilling) SumRamMBByNode(_ context.Context, nodeID string) (int64, error) {
	if f.ramByNodeErr != nil {
		return 0, f.ramByNodeErr
	}
	return f.ramByNode[nodeID], nil
}
func (f *fakeBilling) WalletPositive(_ context.Context, _ string) (bool, error) {
	return f.walletPos, f.walletErr
}
func (f *fakeBilling) RedeemPromo(_ context.Context, _, _ string) (int64, error) {
	return f.promoMicros, f.promoErr
}
func (f *fakeBilling) WebhookEventExists(_ context.Context, eventID string) (bool, error) {
	return f.events[eventID], nil
}

func (f *fakeBilling) AccountDiscount(_ context.Context, a string) (store.AccountDiscount, error) {
	if f.discountsErr != nil {
		return store.AccountDiscount{}, f.discountsErr
	}
	return f.discounts[a], nil
}

func TestBillingHandlers(t *testing.T) {
	fb := &fakeBilling{}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("default")

	w, err := svc.TopUp(ctx, &pb.TopUpRequest{AccountId: "default", AmountMicros: 1_000_000})
	if err != nil || w.BalanceMicros != 1_000_000 {
		t.Fatalf("topup: %+v %v", w, err)
	}
	g, err := svc.GetWallet(ctx, &pb.GetWalletRequest{AccountId: "default"})
	if err != nil || g.BalanceMicros != 1_000_000 {
		t.Fatalf("getwallet: %+v %v", g, err)
	}
}

// F3: GetWallet for an account with no wallet row must surface NotFound, not a
// generic Internal 500.
func TestGetWalletUnknownAccountIsNotFound(t *testing.T) {
	fb := &fakeBilling{walletGetErr: store.ErrUnknownAccount}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("ghost")

	_, err := svc.GetWallet(ctx, &pb.GetWalletRequest{AccountId: "ghost"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("GetWallet unknown account = %v, want NotFound", err)
	}
}

func TestTopUpRejectsNonPositiveAmount(t *testing.T) {
	fb := &fakeBilling{}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := context.Background()

	_, err := svc.TopUp(ctx, &pb.TopUpRequest{AccountId: "default", AmountMicros: 0})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for zero amount, got %v", err)
	}

	_, err = svc.TopUp(ctx, &pb.TopUpRequest{AccountId: "default", AmountMicros: -100})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for negative amount, got %v", err)
	}
}

func TestListLedger(t *testing.T) {
	fb := &fakeBilling{
		ledger: []store.LedgerEntry{
			{ID: 2, AccountID: "default", AmountMicros: -300_000, Kind: "accrual", ServerID: "s1"},
			{ID: 1, AccountID: "default", AmountMicros: 1_000_000, Kind: "topup"},
		},
	}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := ownerCtx("default")

	resp, err := svc.ListLedger(ctx, &pb.ListLedgerRequest{AccountId: "default", Limit: 10})
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(resp.Entries))
	}
	if resp.Entries[0].AmountMicros != -300_000 || resp.Entries[0].Kind != "accrual" || resp.Entries[0].ServerId != "s1" {
		t.Fatalf("entry[0] = %+v", resp.Entries[0])
	}
	if resp.Entries[1].AmountMicros != 1_000_000 || resp.Entries[1].Kind != "topup" {
		t.Fatalf("entry[1] = %+v", resp.Entries[1])
	}
}
