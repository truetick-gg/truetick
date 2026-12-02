package api

import (
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// newRamCeilingSvc builds a Service with a fakeAdmin whose AccountMaxRam returns
// the given ceiling. All other fakes are minimal no-ops so CreateServer can
// proceed to the RAM-ceiling check.
func newRamCeilingSvc(ceiling int32) *Service {
	fa := &fakeAdmin{
		roles:  map[string]string{"acct-ram": "user"},
		maxRam: ceiling,
	}
	return NewService(
		&fakeCache{m: map[string]store.Server{}},
		&fakeCtl{},
		&fakeBilling{},
		&fakeProv{},
		&fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}},
		nil, // mods
		&fakeBackupStore{},
		nil, // catalog
		fa,
		&fakeMembers{},
		0,   // maxServersPerAccount
		0,   // minFreeDiskMB
		0,   // signupCreditMicros
		"",  // dataRoot
		nil, // freeDiskFn
		nil, // mailer
		false,
		"",  // publicBaseURL
		nil, // cpuTiers
		0,   // backupRetention
		&fakeRouter{},
	)
}

func TestCreateServerEnforcesRamCeiling(t *testing.T) {
	const testAccount = "acct-ram"
	ctx := ownerCtx(testAccount)

	// --- over hard max (57344) → InvalidArgument ---
	svc := newRamCeilingSvc(16384)
	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id:        "s-hardmax",
		Hostname:  "h1.test",
		AccountId: testAccount,
		RamMb:     59392,
	})
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Fatalf("ram_mb=59392 (over hard max): want InvalidArgument, got %v (err=%v)", got, err)
	}

	// --- over account ceiling (16384) but under hard max → FailedPrecondition ---
	_, err = svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id:        "s-ceiling",
		Hostname:  "h2.test",
		AccountId: testAccount,
		RamMb:     24576,
	})
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Fatalf("ram_mb=24576 (over account ceiling 16384): want FailedPrecondition, got %v (err=%v)", got, err)
	}
}

// TestCreateServerAtRamCeilingIsAllowed verifies that a request exactly at the
// account ceiling is accepted (boundary condition).
func TestCreateServerAtRamCeilingIsAllowed(t *testing.T) {
	const testAccount = "acct-ram"
	ctx := ownerCtx(testAccount)
	svc := newRamCeilingSvc(16384)
	_, err := svc.CreateServer(ctx, &pb.CreateServerRequest{
		Id:        "s-atceil",
		Hostname:  "h3.test",
		AccountId: testAccount,
		RamMb:     16384,
	})
	if err != nil {
		t.Fatalf("ram_mb=16384 exactly at ceiling: want success, got %v", err)
	}
}

// TestCreateServerWholeNodeNeedsAdminCeiling: past the 32 GB public ladder a
// server is allowed only where an admin raised the account ceiling — the
// whole-node size (57344) succeeds at that ceiling and is refused at the
// default one.
func TestCreateServerWholeNodeNeedsAdminCeiling(t *testing.T) {
	const testAccount = "acct-ram"
	ctx := ownerCtx(testAccount)

	_, err := newRamCeilingSvc(32768).CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s-node-default", Hostname: "h4.test", AccountId: testAccount, RamMb: 57344,
	})
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Fatalf("ram_mb=57344 at ceiling 32768: want FailedPrecondition, got %v (err=%v)", got, err)
	}

	if _, err := newRamCeilingSvc(57344).CreateServer(ctx, &pb.CreateServerRequest{
		Id: "s-node", Hostname: "h5.test", AccountId: testAccount, RamMb: 57344,
	}); err != nil {
		t.Fatalf("ram_mb=57344 at admin ceiling 57344: want success, got %v", err)
	}
}
