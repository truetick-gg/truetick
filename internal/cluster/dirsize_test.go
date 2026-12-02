package cluster

import (
	"context"
	"errors"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// newBufconnServerFor is newBufconnServer's generic sibling: it serves the
// caller's own NodeServiceServer implementation instead of the shared
// fakeNodeServer, so a test can stand up a stub answering just one RPC.
func newBufconnServerFor(t *testing.T, impl clusterv1.NodeServiceServer) clusterv1.NodeServiceClient {
	t.Helper()
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	clusterv1.RegisterNodeServiceServer(srv, impl)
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

// dirSizeNodeServer answers DirSize with canned values and records the id it saw.
type dirSizeNodeServer struct {
	clusterv1.UnimplementedNodeServiceServer
	gotID  string
	usedMB int64
	exists bool
}

func (f *dirSizeNodeServer) DirSize(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.DirSizeResp, error) {
	f.gotID = req.Id
	return &clusterv1.DirSizeResp{UsedMb: f.usedMB, Exists: f.exists}, nil
}

// TestLocalNodeDirSizeUsesInjectedMeasurer: the local node measures through the
// injected closure (in prod: provision.DirSizeMB over <dataRoot>/<id>).
func TestLocalNodeDirSizeUsesInjectedMeasurer(t *testing.T) {
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	var gotID string
	n.SetDirSize(func(id string) (int64, bool, error) {
		gotID = id
		return 4242, true, nil
	})

	mb, exists, err := n.DirSizeMB(context.Background(), "s1")
	if err != nil {
		t.Fatalf("DirSizeMB: %v", err)
	}
	if gotID != "s1" {
		t.Fatalf("measurer got id %q, want s1", gotID)
	}
	if mb != 4242 || !exists {
		t.Fatalf("got (%d, %v), want (4242, true)", mb, exists)
	}
}

// TestLocalNodeDirSizeUnconfigured: with no measurer wired, the node must
// report an ERROR, not a zero. A zero here would be recorded as real usage.
func TestLocalNodeDirSizeUnconfigured(t *testing.T) {
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())

	mb, exists, err := n.DirSizeMB(context.Background(), "s1")
	if err == nil {
		t.Fatal("unconfigured local node returned nil error — a missing measurer must never look like a 0 MB measurement")
	}
	if mb != 0 || exists {
		t.Fatalf("got (%d, %v), want (0, false)", mb, exists)
	}
}

// TestRemoteNodeDirSizeCarriesExists: both fields survive the wire. The exists
// flag is the whole point — a remote 0 must be distinguishable from "no dir".
func TestRemoteNodeDirSizeCarriesExists(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usedMB int64
		exists bool
	}{
		{"measured", 25143, true},
		{"absent", 0, false},
		{"genuinely empty", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &dirSizeNodeServer{usedMB: tc.usedMB, exists: tc.exists}
			cli := newBufconnServerFor(t, fake)
			rn := NewRemoteNode(cli)

			mb, exists, err := rn.DirSizeMB(context.Background(), "s1")
			if err != nil {
				t.Fatalf("DirSizeMB: %v", err)
			}
			if fake.gotID != "s1" {
				t.Fatalf("agent got id %q, want s1", fake.gotID)
			}
			if mb != tc.usedMB || exists != tc.exists {
				t.Fatalf("got (%d, %v), want (%d, %v)", mb, exists, tc.usedMB, tc.exists)
			}
		})
	}
}

// TestRemoteNodeDirSizeUnimplemented: an agent too old to serve DirSize returns
// an error, which the sweep treats as "unknown" — never as zero.
func TestRemoteNodeDirSizeUnimplemented(t *testing.T) {
	cli := newBufconnServerFor(t, &clusterv1.UnimplementedNodeServiceServer{})
	rn := NewRemoteNode(cli)

	mb, exists, err := rn.DirSizeMB(context.Background(), "s1")
	if err == nil {
		t.Fatal("old agent (Unimplemented) returned nil error — would be recorded as a 0 MB measurement")
	}
	if mb != 0 || exists {
		t.Fatalf("got (%d, %v), want (0, false)", mb, exists)
	}
}

// TestRouterDirSizeRoutesToOwningNode is the regression this whole change
// exists for: before it, the control node measured its OWN filesystem for a
// server living on an agent node and recorded the resulting 0.
func TestRouterDirSizeRoutesToOwningNode(t *testing.T) {
	naNode := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	euNode := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	// The control node has no data dir for the EU server: its measurer reports
	// "absent", exactly as prod's filesystem does.
	naNode.SetDirSize(func(string) (int64, bool, error) { return 0, false, nil })
	euNode.SetDirSize(func(id string) (int64, bool, error) {
		if id != "srv-eu" {
			return 0, false, nil
		}
		return 25143, true, nil
	})

	r := NewRouter(
		func(id string) (string, bool) {
			if id == "srv-eu" {
				return "eu-1", true
			}
			return "na-1", true
		},
		emptySpecOf,
		map[string]NodeClient{"na-1": naNode, "eu-1": euNode},
	)

	mb, exists, err := r.DirSizeMB(context.Background(), "srv-eu")
	if err != nil {
		t.Fatalf("DirSizeMB srv-eu: %v", err)
	}
	if !exists || mb != 25143 {
		t.Fatalf("got (%d, %v), want (25143, true) — measured on the OWNING node", mb, exists)
	}
}

// TestRouterDirSizeUnknownNode: a server whose node has no client must error,
// so the caller records nothing.
func TestRouterDirSizeUnknownNode(t *testing.T) {
	r := NewRouter(
		func(string) (string, bool) { return "ghost-1", true },
		emptySpecOf,
		map[string]NodeClient{},
	)

	mb, exists, err := r.DirSizeMB(context.Background(), "s1")
	if !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
	if mb != 0 || exists {
		t.Fatalf("got (%d, %v), want (0, false)", mb, exists)
	}
}
