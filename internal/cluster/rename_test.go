package cluster

import (
	"context"
	"errors"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
)

func TestLocalNodeRenameServerCallsProvisionerWithoutLocks(t *testing.T) {
	prov := &fakeProv{}
	n := NewLocalNode(&fakeCtrl{}, prov, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	if err := n.RenameServer(context.Background(), "maple", "quince"); err != nil {
		t.Fatal(err)
	}
	if len(prov.renamed) != 1 || prov.renamed[0] != "maple->quince" {
		t.Fatalf("provisioner renames = %v", prov.renamed)
	}
}

// I2 (fix round 1): localNode returns the provisioner's error AS IS — the
// lifecycle aliases in internal/provision make errors.Is work without any
// remapping needed on this (local) leg.
func TestLocalNodeRenameServerReturnsProvisionerErrorUnchanged(t *testing.T) {
	prov := &fakeProv{renameErr: lifecycle.ErrRenameConflict}
	n := NewLocalNode(&fakeCtrl{}, prov, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	err := n.RenameServer(context.Background(), "a", "b")
	if !errors.Is(err, lifecycle.ErrRenameConflict) {
		t.Fatalf("errors.Is(err, lifecycle.ErrRenameConflict) = false; err = %v", err)
	}
}

// The unknown node is ErrUnknownNode (matchable): api.RenameServer treats it
// as a refusal that touched nothing — no node was ever called — instead of an
// unexplained failure that would hold the server frozen.
func TestRouterRenameServerOnNodeUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	if err := r.RenameServerOnNode(context.Background(), "nope", "a", "b"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

func TestRemoteNodeRenameServerUnimplementedIsUnsupported(t *testing.T) {
	_, cli := newBufconnServer(t) // fakeNodeServer embeds UnimplementedNodeServiceServer
	rn := NewRemoteNode(cli)
	if err := rn.RenameServer(context.Background(), "a", "b"); !errors.Is(err, ErrRenameUnsupported) {
		t.Fatalf("err = %v, want ErrRenameUnsupported", err)
	}
}

// newRenameErrClient spins a bufconn NodeService backed by errNodeServer
// (remote_test.go), which answers RenameServer with retErr — the same
// pattern TestRemoteNodeStartAsyncSpecRemapsCapacityError uses for the
// capacity-error remap, applied here to RenameServer's own code set (I2).
func newRenameErrClient(t *testing.T, retErr error) clusterv1.NodeServiceClient {
	t.Helper()
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	clusterv1.RegisterNodeServiceServer(srv, &errNodeServer{retErr: retErr})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop() })

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("bufconn dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return clusterv1.NewNodeServiceClient(conn)
}

// I2 (fix round 1): the remote leg must map each of RenameServer's distinct
// gRPC codes back onto the SAME lifecycle sentinel the agent handler mapped
// FROM, so errors.Is works identically to the local leg.
func TestRemoteNodeRenameServerRemapsCodesToLifecycleSentinels(t *testing.T) {
	cases := []struct {
		name     string
		code     codes.Code
		sentinel error
	}{
		{"FailedPrecondition -> ErrRenameRunning", codes.FailedPrecondition, lifecycle.ErrRenameRunning},
		{"AlreadyExists -> ErrRenameConflict", codes.AlreadyExists, lifecycle.ErrRenameConflict},
		{"Aborted -> ErrRenameStaging", codes.Aborted, lifecycle.ErrRenameStaging},
		{"NotFound -> ErrRenameNotFound", codes.NotFound, lifecycle.ErrRenameNotFound},
		{"DataLoss -> ErrRenameConflictMidway", codes.DataLoss, lifecycle.ErrRenameConflictMidway},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cli := newRenameErrClient(t, status.Error(c.code, c.sentinel.Error()))
			rn := NewRemoteNode(cli)
			err := rn.RenameServer(context.Background(), "a", "b")
			if !errors.Is(err, c.sentinel) {
				t.Fatalf("errors.Is(err, %v) = false; err = %v", c.sentinel, err)
			}
		})
	}
}

// Task 16b item 6: the two conflicts must stay apart across the wire — the
// control reads a pre-check conflict as an untouched refusal (released) and a
// midway one as possibly split (held when the reverse fails).
func TestRemoteNodeRenameServerKeepsTheTwoConflictsApart(t *testing.T) {
	pre := NewRemoteNode(newRenameErrClient(t, status.Error(codes.AlreadyExists, "x"))).RenameServer(context.Background(), "a", "b")
	if errors.Is(pre, lifecycle.ErrRenameConflictMidway) {
		t.Fatalf("AlreadyExists read as the midway conflict: %v", pre)
	}
	mid := NewRemoteNode(newRenameErrClient(t, status.Error(codes.DataLoss, "x"))).RenameServer(context.Background(), "a", "b")
	if errors.Is(mid, lifecycle.ErrRenameConflict) {
		t.Fatalf("DataLoss read as the untouched pre-check conflict: %v", mid)
	}
}
