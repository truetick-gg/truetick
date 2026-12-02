package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// limitedSvc builds a Service whose account has two servers and one limited
// member scoped to the FIRST one only.
func limitedSvc(t *testing.T) (*Service, *fakeCache) {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{
		"srv-a": {ID: "srv-a", AccountID: "acc-1", State: "hibernated"},
		"srv-b": {ID: "srv-b", AccountID: "acc-1", State: "hibernated"},
	}}
	fm := &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "lim-1": "limited"},
	}}
	fm.grantServer("acc-1", "lim-1", "srv-a")
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm,
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	return svc, fc
}

// The whole feature in one assertion pair: the scoped server opens, the other
// one is indistinguishable from a server that does not exist.
func TestLimitedMemberReachesOnlyScopedServer(t *testing.T) {
	svc, _ := limitedSvc(t)

	if _, err := svc.ownServer(userCtx("acc-1", "lim-1"), "srv-a"); err != nil {
		t.Fatalf("scoped server must open: %v", err)
	}
	_, err := svc.ownServer(userCtx("acc-1", "lim-1"), "srv-b")
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unscoped server: %v, want NotFound", status.Code(err))
	}
	// Wording must be the id-not-found shape: a limited member must not be able
	// to enumerate the account's servers by reading error text.
	if got := status.Convert(err).Message(); got != `server "srv-b" not found` {
		t.Fatalf("message = %q; want the id-not-found wording", got)
	}
}

// Owner and member keep whole-account reach — the ACL must not touch them.
func TestOwnerAndMemberUnaffectedByACL(t *testing.T) {
	svc, _ := limitedSvc(t)
	for _, id := range []string{"srv-a", "srv-b"} {
		if _, err := svc.ownServer(userCtx("acc-1", "owner-1"), id); err != nil {
			t.Fatalf("owner %s: %v", id, err)
		}
		if _, err := svc.ownServer(ownerCtx("acc-1"), id); err != nil {
			t.Fatalf("api-key caller %s: %v", id, err)
		}
	}
}

// A limited member's server list is their scope, not the account's inventory.
func TestListServersScopedForLimited(t *testing.T) {
	svc, _ := limitedSvc(t)
	resp, err := svc.ListServers(userCtx("acc-1", "lim-1"), &pb.ListServersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListServers: %v", err)
	}
	if len(resp.Servers) != 1 || resp.Servers[0].Id != "srv-a" {
		t.Fatalf("limited sees %d servers (%v); want exactly srv-a", len(resp.Servers), resp.Servers)
	}
	ownerResp, err := svc.ListServers(userCtx("acc-1", "owner-1"), &pb.ListServersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("owner ListServers: %v", err)
	}
	if len(ownerResp.Servers) != 2 {
		t.Fatalf("owner sees %d servers; want 2", len(ownerResp.Servers))
	}
}

// A limited member with an EMPTY scope is a valid state (access to nothing),
// not an error and not a full listing.
func TestLimitedWithNoScopeSeesNothing(t *testing.T) {
	svc, _ := limitedSvc(t)
	fm := svc.members.(*fakeMembers)
	fm.roles["acc-1"]["lim-2"] = "limited"
	resp, err := svc.ListServers(userCtx("acc-1", "lim-2"), &pb.ListServersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListServers: %v", err)
	}
	if len(resp.Servers) != 0 {
		t.Fatalf("unscoped limited sees %d servers; want 0", len(resp.Servers))
	}
	if _, err := svc.ownServer(userCtx("acc-1", "lim-2"), "srv-a"); status.Code(err) != codes.NotFound {
		t.Fatalf("unscoped limited on srv-a: %v, want NotFound", status.Code(err))
	}
}
