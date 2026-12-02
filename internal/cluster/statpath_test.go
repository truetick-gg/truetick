package cluster

import (
	"context"
	"testing"

	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// statPathNodeServer answers StatPath with canned values and records the id
// and path it saw. Mirrors dirSizeNodeServer's shape (dirsize_test.go) — a
// small single-RPC stub server, built via the shared newBufconnServerFor
// helper, rather than adding StatPath to the big shared fakeNodeServer
// (remote_test.go), which no other test needs to know about.
type statPathNodeServer struct {
	clusterv1.UnimplementedNodeServiceServer
	gotID   string
	gotPath string
	res     StatResult
}

func (f *statPathNodeServer) StatPath(_ context.Context, req *clusterv1.FileRefRequest) (*clusterv1.StatPathResponse, error) {
	f.gotID = req.ServerId
	f.gotPath = req.Path
	return &clusterv1.StatPathResponse{
		Files:     f.res.Files,
		Dirs:      f.res.Dirs,
		Bytes:     f.res.Bytes,
		Truncated: f.res.Truncated,
	}, nil
}

// TestRemoteNodeStatPathCarriesFields: every field of the response — including
// Truncated — survives the wire intact. A dropped Truncated would make the
// panel print an exact count for a walk that never finished.
func TestRemoteNodeStatPathCarriesFields(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  StatResult
	}{
		{"complete walk", StatResult{Files: 7, Dirs: 2, Bytes: 4096, Truncated: false}},
		{"truncated walk", StatResult{Files: 100_000, Dirs: 1_000, Bytes: 1 << 30, Truncated: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &statPathNodeServer{res: tc.res}
			cli := newBufconnServerFor(t, fake)
			rn := NewRemoteNode(cli)

			got, err := rn.StatPath(context.Background(), "s1", "world")
			if err != nil {
				t.Fatalf("StatPath: %v", err)
			}
			if fake.gotID != "s1" || fake.gotPath != "world" {
				t.Fatalf("agent saw (id=%q, path=%q), want (s1, world)", fake.gotID, fake.gotPath)
			}
			if got != tc.res {
				t.Fatalf("StatPath = %+v, want %+v", got, tc.res)
			}
		})
	}
}

// TestRemoteNodeStatPathUnimplemented: an agent too old to serve StatPath
// returns Unimplemented, which must come back as an error — never a
// zero-looking StatResult. Telling an owner a folder is empty when we simply
// could not measure it is the class of failure this project treats as a hard
// rule (same precedent as TestRemoteNodeDirSizeUnimplemented).
func TestRemoteNodeStatPathUnimplemented(t *testing.T) {
	cli := newBufconnServerFor(t, &clusterv1.UnimplementedNodeServiceServer{})
	rn := NewRemoteNode(cli)

	got, err := rn.StatPath(context.Background(), "s1", "world")
	if err == nil {
		t.Fatal("old agent (Unimplemented) returned nil error — would be recorded as an empty folder")
	}
	if got != (StatResult{}) {
		t.Fatalf("got %+v on error, want zero-value StatResult", got)
	}
}
