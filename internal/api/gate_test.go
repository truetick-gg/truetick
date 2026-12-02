package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newGateSvc builds a Service with the abuse gates wired to the given fakes and
// limits. A nil freeDiskFn defaults inside NewService to provision.FreeDiskMB.
// Returns the service and its fakeRouter (for tests that check start delegation).
func newGateSvc(fc *fakeCache, fb *fakeBilling, ctl Controller, maxServers int, minDiskMB int64, freeDiskFn func(string) (int64, error)) (*Service, *fakeRouter) {
	fr := &fakeRouter{}
	svc := NewService(fc, ctl, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, maxServers, minDiskMB, 0, "", freeDiskFn, nil, false, "", nil, 0, fr)
	return svc, fr
}

func TestCreateServerCapGate(t *testing.T) {
	ctx := ownerCtx("acme")
	// At cap -> ResourceExhausted.
	fb := &fakeBilling{count: 5}
	svc, _ := newGateSvc(&fakeCache{m: map[string]store.Server{}}, fb, &fakeCtl{}, 5, 0, nil)
	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "c", RamMb: 2048, AccountId: "acme"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("at cap: want ResourceExhausted, got %v", err)
	}
	// Below cap -> proceeds (created).
	fb2 := &fakeBilling{count: 4}
	fc := &fakeCache{m: map[string]store.Server{}}
	svc2, _ := newGateSvc(fc, fb2, &fakeCtl{}, 5, 0, nil)
	if _, err := svc2.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "c", RamMb: 2048, AccountId: "acme"}); err != nil {
		t.Fatalf("below cap: %v", err)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("below cap: server not created")
	}
}

func TestCreateServerDiskGate(t *testing.T) {
	ctx := ownerCtx("acme")
	// Free disk below the floor -> ResourceExhausted.
	lowDisk := func(string) (int64, error) { return 1000, nil }
	fc := &fakeCache{m: map[string]store.Server{}}
	svc, _ := newGateSvc(fc, &fakeBilling{}, &fakeCtl{}, 0, 2048, lowDisk)
	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "c", RamMb: 2048, AccountId: "acme"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("low disk: want ResourceExhausted, got %v", err)
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("low disk: server should not be created")
	}
	// Plenty of disk -> proceeds.
	highDisk := func(string) (int64, error) { return 100000, nil }
	fc2 := &fakeCache{m: map[string]store.Server{}}
	svc2, _ := newGateSvc(fc2, &fakeBilling{}, &fakeCtl{}, 0, 2048, highDisk)
	if _, err := svc2.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "h", Container: "c", RamMb: 2048, AccountId: "acme"}); err != nil {
		t.Fatalf("high disk: %v", err)
	}
}

func TestStartServerBalanceGate(t *testing.T) {
	ctx := ownerCtx("acme")
	// Unfunded -> FailedPrecondition mentioning "top up".
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	svc, fr := newGateSvc(fc, &fakeBilling{walletPos: false}, &fakeCtl{}, 0, 0, nil)
	_, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unfunded: want FailedPrecondition, got %v", err)
	}
	if !strings.Contains(strings.ToLower(status.Convert(err).Message()), "top up") {
		t.Fatalf("unfunded message = %q, want mention of 'top up'", status.Convert(err).Message())
	}
	if fr.started != "" {
		t.Fatalf("unfunded server was started: %q", fr.started)
	}
	// Funded -> proceeds via router.StartAsync.
	fc2 := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	svc2, fr2 := newGateSvc(fc2, &fakeBilling{walletPos: true}, &fakeCtl{}, 0, 0, nil)
	if _, err := svc2.StartServer(ctx, &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("funded: %v", err)
	}
	if fr2.started != "s1" {
		t.Fatalf("funded server not started: %q", fr2.started)
	}
}

func TestStartServerBalanceProbeError(t *testing.T) {
	ctx := ownerCtx("acme")
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	svc, _ := newGateSvc(fc, &fakeBilling{walletErr: errors.New("db down")}, &fakeCtl{}, 0, 0, nil)
	_, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("probe error: want Internal, got %v", err)
	}
}

func TestSignupCreditWired(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	const credit = 250_000
	svc := NewService(&fakeCache{m: nil}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, credit, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	if _, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: "a@x.com", Password: "password1"}); err != nil {
		t.Fatal(err)
	}
	if fa.lastCredit != credit {
		t.Fatalf("signup credit = %d, want %d", fa.lastCredit, credit)
	}
}

// A comped account (active 100 % discount) starts with an empty wallet; an
// expired comp does not.
func TestStartServerCompPassesBalanceGate(t *testing.T) {
	ctx := ownerCtx("acme")
	future := time.Now().Add(24 * time.Hour)
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	fb := &fakeBilling{walletPos: false, discounts: map[string]store.AccountDiscount{"acme": {Bps: store.CompBps, Until: &future}}}
	svc, fr := newGateSvc(fc, fb, &fakeCtl{}, 0, 0, nil)
	if _, err := svc.StartServer(ctx, &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("comped, empty wallet: %v", err)
	}
	if fr.started != "s1" {
		t.Fatalf("comped server not started: %q", fr.started)
	}

	past := time.Now().Add(-time.Hour)
	fc2 := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acme"}}}
	fb2 := &fakeBilling{walletPos: false, discounts: map[string]store.AccountDiscount{"acme": {Bps: store.CompBps, Until: &past}}}
	svc2, fr2 := newGateSvc(fc2, fb2, &fakeCtl{}, 0, 0, nil)
	if _, err := svc2.StartServer(ctx, &pb.StartServerRequest{Id: "s1"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expired comp: want FailedPrecondition, got %v", err)
	}
	if fr2.started != "" {
		t.Fatalf("expired comp started: %q", fr2.started)
	}
}
