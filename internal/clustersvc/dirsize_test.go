package clustersvc_test

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// TestNodeServerDirSizeUnconfigured: a node with no measurer wired answers
// Unimplemented. The control side records an error as "unknown" — the one
// thing it must never do is treat the absence of a measurer as 0 MB.
func TestNodeServerDirSizeUnconfigured(t *testing.T) {
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore())

	_, err := n.DirSize(context.Background(), &clusterv1.IdRequest{Id: "s1"})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("code = %v, want Unimplemented (err=%v)", status.Code(err), err)
	}
}

// TestNodeServerDirSizeMeasures: with a measurer wired, both the size and the
// exists flag come straight from it.
func TestNodeServerDirSizeMeasures(t *testing.T) {
	var gotID string
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore(),
		clustersvc.WithDirSize(func(id string) (int64, bool, error) {
			gotID = id
			return 25143, true, nil
		}))

	resp, err := n.DirSize(context.Background(), &clusterv1.IdRequest{Id: "elmsmp"})
	if err != nil {
		t.Fatalf("DirSize: %v", err)
	}
	if gotID != "elmsmp" {
		t.Fatalf("measurer got id %q, want elmsmp", gotID)
	}
	if resp.UsedMb != 25143 || !resp.Exists {
		t.Fatalf("got (%d, %v), want (25143, true)", resp.UsedMb, resp.Exists)
	}
}

// TestNodeServerDirSizeAbsentDir: no data dir on this node is reported as
// exists=false with a nil error — an honest "nothing here", which the caller
// must not persist as a usage figure.
func TestNodeServerDirSizeAbsentDir(t *testing.T) {
	n := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, clustersvc.NewAgentStore(),
		clustersvc.WithDirSize(func(string) (int64, bool, error) { return 0, false, nil }))

	resp, err := n.DirSize(context.Background(), &clusterv1.IdRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("DirSize: %v", err)
	}
	if resp.UsedMb != 0 || resp.Exists {
		t.Fatalf("got (%d, %v), want (0, false)", resp.UsedMb, resp.Exists)
	}
}
