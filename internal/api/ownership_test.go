package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// ownerCtx returns the context of a caller authorized for the WHOLE account —
// what an API key or the Discord bot produces. It used to carry only
// x-account-id and relied on requireMemberOf treating a missing x-user-id as
// ownership; that inference is gone, so the same meaning is now stated
// explicitly. Consequence for the ~623 call sites: this context hits
// requireMemberOf's actor-kind branch and returns before any membership or
// role lookup runs, so a test built on ownerCtx is structurally incapable of
// exercising the gate it appears to test — it can prove the request is
// allowed, never that a role check was enforced. A test that means to
// exercise a role gate must use userCtx with a role seeded in fakeMembers.
func ownerCtx(acc string) context.Context {
	return metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-account-id", acc, "x-actor-kind", actorKindAccount))
}

// panelNoUserCtx is the shape this branch closes: a panel-style caller asserting
// an account with no acting user and no declared kind. Only denial tests use it.
func panelNoUserCtx(acc string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", acc))
}

func TestStartServerRejectsNonOwner(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	ctl := &fakeCtl{}
	fr := &fakeRouter{}
	svc := NewService(fc, ctl, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", State: "hibernated"}

	// A different tenant gets NotFound (existence not leaked), and the server is
	// never started.
	_, err := svc.StartServer(ownerCtx("acc-B"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("non-owner start: want NotFound, got %v", err)
	}
	if fr.started != "" {
		t.Fatalf("non-owner start should not have started: %q", fr.started)
	}

	// The owner can start it.
	if _, err := svc.StartServer(ownerCtx("acc-A"), &pb.StartServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("owner start: %v", err)
	}
	if fr.started != "s1" {
		t.Fatalf("owner start: started=%q", fr.started)
	}
}

// ownServer decides the tenant mismatch itself, before it ever calls
// requireMemberOf, so the mask no longer depends on requireMemberOf's return
// value or internal branch order. This test does NOT exercise that
// differentiation: requireMemberOf's very first real check (after
// requireCaller) is `caller != accountID`, unconditionally, before
// x-actor-kind, x-user-id, or role are read at all — and ownServer always
// calls it with srv.AccountID, the same comparison ownServer's own hoisted
// check makes. So for every cross-tenant shape below, the OLD (pre-hoist)
// predicate — mask on PermissionDenied from a cross-tenant caller — was
// already logically equivalent to the hoist: requireMemberOf would have
// returned that PermissionDenied from its very first branch every time,
// never reaching the actor-kind fast path, the missing-acting-user denial,
// or its own account-mismatch check by a different route. Reverting the
// hoist to that old predicate leaves this test green.
//
// What this test actually pins is the OUTCOME across varied caller shapes: a
// cross-tenant caller always gets NotFound, with no distinguishable code or
// message, whichever of x-actor-kind/x-user-id it carries. The hoist's real
// value — that ownServer's masking survives a FUTURE reordering of
// requireMemberOf's internal checks (e.g., account-mismatch moved behind the
// actor-kind check) — is not something this test can catch, because that
// reordering doesn't exist today for it to exercise.
func TestGetServerMasksCrossTenantRegardlessOfReason(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", State: "hibernated"}

	cases := []struct {
		name string
		ctx  context.Context
	}{
		// Three different metadata shapes a cross-tenant caller could present.
		// requireMemberOf's account-mismatch check would answer all three the
		// same way before reading any of them — see the doc comment above.
		{"actor-kind=account", ownerCtx("acc-B")},
		{"no acting user", panelNoUserCtx("acc-B")},
		{"real user, wrong account", userCtx("acc-B", "someone")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := svc.GetServer(c.ctx, &pb.GetServerRequest{Id: "s1"})
			if status.Code(err) != codes.NotFound {
				t.Fatalf("cross-tenant (%s) = %v, want NotFound", c.name, err)
			}
		})
	}
}

func TestReadFileRejectsNonOwner(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", State: "hibernated"}

	if _, err := svc.ReadFile(ownerCtx("acc-B"), &pb.ReadFileRequest{Id: "s1", Path: "server.properties"}); status.Code(err) != codes.NotFound {
		t.Fatalf("non-owner read: want NotFound, got %v", err)
	}
}

// Account-scoped RPCs reject a caller naming an account that isn't theirs.
func TestGetWalletRejectsMismatchedCaller(t *testing.T) {
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	if _, err := svc.GetWallet(ownerCtx("acc-B"), &pb.GetWalletRequest{AccountId: "acc-A"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("GetWallet mismatched caller: want PermissionDenied, got %v", err)
	}
}

func TestCreateServerRejectsMismatchedCaller(t *testing.T) {
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	if _, err := svc.CreateServer(ownerCtx("acc-B"), &pb.CreateServerRequest{Id: "s1", AccountId: "acc-A", RamMb: 2048}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("CreateServer mismatched caller: want PermissionDenied, got %v", err)
	}
}

func TestCreateDiscordLinkCodeRejectsMismatchedCaller(t *testing.T) {
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	if _, err := svc.CreateDiscordLinkCode(ownerCtx("acc-B"), &pb.CreateDiscordLinkCodeRequest{AccountId: "acc-A"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("CreateDiscordLinkCode mismatched caller: want PermissionDenied, got %v", err)
	}
}

// A missing caller (no x-account-id metadata) is PermissionDenied — the gateway
// always forwards one, so its absence means an unauthenticated path.
func TestServerScopedRPCRequiresCaller(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc-A", State: "hibernated"}

	if _, err := svc.GetServer(context.Background(), &pb.GetServerRequest{Id: "s1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no caller: want PermissionDenied, got %v", err)
	}
}
