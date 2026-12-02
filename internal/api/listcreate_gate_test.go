package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newListCreateSvc builds a Service with members wired for gate tests.
func newListCreateSvc(roles map[string]map[string]string) *Service {
	fm := &fakeMembers{roles: roles}
	fc := &fakeCache{m: map[string]store.Server{}}
	return NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

// TestListServersGate verifies the member gate on ListServers:
//   - member of acc-1 → OK
//   - stranger (x-user-id not in roles) → NotFound
//   - caller acts for the whole account (x-actor-kind) → OK
func TestListServersGate(t *testing.T) {
	roles := map[string]map[string]string{
		"acc-1": {"m1": "member"},
	}
	svc := newListCreateSvc(roles)

	// member → OK
	_, err := svc.ListServers(userCtx("acc-1", "m1"), &pb.ListServersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("member: want nil, got %v", err)
	}

	// stranger (correct account-id, wrong user) → NotFound
	_, err = svc.ListServers(userCtx("acc-1", "ghost"), &pb.ListServersRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("stranger: want NotFound, got %v (code=%v)", err, status.Code(err))
	}

	// caller acts for the whole account (x-actor-kind) → OK
	_, err = svc.ListServers(ownerCtx("acc-1"), &pb.ListServersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("actor-kind=account: want nil, got %v", err)
	}
}

// TestCreateServerGate verifies the member gate on CreateServer:
//   - member of acc-1 → gate passes (may succeed or fail for other reasons, but
//     the gate itself does NOT produce NotFound/PermissionDenied)
//   - stranger (x-user-id not in roles) → NotFound before any side effects
//   - caller acts for the whole account (x-actor-kind) → gate passes
func TestCreateServerGate(t *testing.T) {
	roles := map[string]map[string]string{
		"acc-1": {"m1": "member"},
	}

	// stranger → NotFound (gate fires before any side effects)
	svcStranger := newListCreateSvc(roles)
	fp := svcStranger.prov.(*fakeProv)
	_, err := svcStranger.CreateServer(
		userCtx("acc-1", "ghost"),
		&pb.CreateServerRequest{Id: "s-ghost", Hostname: "h", Container: "c", RamMb: 2048, AccountId: "acc-1"},
	)
	if status.Code(err) != codes.NotFound {
		t.Fatalf("stranger: want NotFound, got %v (code=%v)", err, status.Code(err))
	}
	// no side effects
	if fp.provisioned != "" {
		t.Fatalf("stranger: server was provisioned: %q", fp.provisioned)
	}

	// member → gate passes (expect success with fakeProv)
	svcMember := newListCreateSvc(roles)
	_, err = svcMember.CreateServer(
		userCtx("acc-1", "m1"),
		&pb.CreateServerRequest{Id: "s1", Hostname: "h1", Container: "mc_s1", RamMb: 2048, AccountId: "acc-1"},
	)
	if err != nil {
		t.Fatalf("member: want nil, got %v", err)
	}

	// caller acts for the whole account (x-actor-kind) → gate passes
	svcLegacy := newListCreateSvc(roles)
	_, err = svcLegacy.CreateServer(
		ownerCtx("acc-1"),
		&pb.CreateServerRequest{Id: "s2", Hostname: "h2", Container: "mc_s2", RamMb: 2048, AccountId: "acc-1"},
	)
	if err != nil {
		t.Fatalf("actor-kind=account: want nil, got %v", err)
	}
}
