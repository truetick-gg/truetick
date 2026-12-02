package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// agentImportStream is the control's end of the StageWorldImport stream to an
// agent: it takes every chunk, then returns the agent's final answer.
// remoteNode.StageWorldImport uses only Send and CloseAndRecv.
type agentImportStream struct {
	grpc.ClientStream
	answer error
}

func (s *agentImportStream) Send(*clusterv1.WorldChunk) error { return nil }
func (s *agentImportStream) CloseAndRecv() (*clusterv1.Empty, error) {
	if s.answer != nil {
		return nil, s.answer
	}
	return &clusterv1.Empty{}, nil
}

// agentImportClient is an agent's NodeService as far as staging a world
// import goes.
type agentImportClient struct {
	clusterv1.NodeServiceClient
	answer error
}

func (c agentImportClient) StageWorldImport(context.Context, ...grpc.CallOption) (grpc.ClientStreamingClient[clusterv1.WorldChunk, clusterv1.Empty], error) {
	return &agentImportStream{answer: c.answer}, nil
}

// DiscardWorldImport: the route drops what a failed upload may have staged.
func (c agentImportClient) DiscardWorldImport(context.Context, *clusterv1.IdRequest, ...grpc.CallOption) (*clusterv1.Empty, error) {
	return &clusterv1.Empty{}, nil
}

// localImportNode is the control node's own NodeClient as far as staging a
// world import goes: its extraction's error, as is.
type localImportNode struct {
	cluster.NodeClient
	answer error
}

func (n localImportNode) StageWorldImport(context.Context, string, io.Reader) error { return n.answer }

// importThrough runs router.StageWorldImport for a server on node, as the
// route does, and maps the result the way the route does.
func importThrough(node cluster.NodeClient, moving bool) (int, string) {
	router := cluster.NewRouter(
		func(string) (string, bool) { return "n1", true },
		func(string) (store.Server, bool) { return store.Server{}, true },
		map[string]cluster.NodeClient{"n1": node},
	)
	router.SetMovingCheck(func(string) bool { return moving })
	_, err := router.StageWorldImport(context.Background(), "s1", strings.NewReader("PK\x03\x04..."))
	return worldImportError(err)
}

// The world-import route answers the owner with the reason a refused upload
// has, whichever node holds the server. An agent's bad-archive verdict was
// shown as "internal error" (final review 2026-09-23, B09 / api-03). The
// agent answers are what clustersvc.NodeServer.StageWorldImport returns
// (R-N4 B7b): staging does not refuse a running container — the commit does,
// under the lock (api CommitWorldImport) — and an agent built before it
// answers Unimplemented.
func TestWorldImportAnswersTheNodesRefusal(t *testing.T) {
	badZip := fmt.Errorf("%w: zip: not a valid zip file", backup.ErrBadArchive)
	cases := []struct {
		name     string
		node     cluster.NodeClient
		moving   bool
		wantCode int
		wantMsg  string
	}{
		{"agent: not updated yet", cluster.NewRemoteNode(agentImportClient{answer: status.Error(codes.Unimplemented, "unknown method StageWorldImport for service cluster.v1.NodeService")}),
			false, http.StatusServiceUnavailable, "the server's node is being updated. Try again in a few minutes"},
		// Not fixed by waiting: an agent without backups wired (B7b review, M3).
		{"agent: backups not configured", cluster.NewRemoteNode(agentImportClient{answer: status.Error(codes.Unimplemented, "backups not configured on this node")}),
			false, http.StatusInternalServerError, "internal error"},
		{"agent: bad archive", cluster.NewRemoteNode(agentImportClient{answer: status.Errorf(codes.InvalidArgument, "import archive: %v", badZip)}),
			false, http.StatusBadRequest, "invalid archive: bad archive: zip: not a valid zip file"},
		{"agent: over the extract limit", cluster.NewRemoteNode(agentImportClient{answer: status.Errorf(codes.InvalidArgument, "import archive: %v", backup.ErrTooLarge)}),
			false, http.StatusBadRequest, "invalid archive: archive exceeds decompressed size limit"},
		{"agent: over the spool cap", cluster.NewRemoteNode(agentImportClient{answer: status.Errorf(codes.ResourceExhausted, "world archive exceeds %d MiB node-side cap", 512)}),
			false, http.StatusBadRequest, "invalid archive: archive too large"},
		// Not the archive's fault: our own stream or id was malformed.
		{"agent: malformed stream", cluster.NewRemoteNode(agentImportClient{answer: status.Error(codes.InvalidArgument, "first frame must be a WorldImportHeader")}),
			false, http.StatusInternalServerError, "internal error"},
		{"agent: unreachable", cluster.NewRemoteNode(agentImportClient{answer: status.Error(codes.Unavailable, "connection refused")}),
			false, http.StatusServiceUnavailable, "node unavailable"},
		{"agent: host-side failure", cluster.NewRemoteNode(agentImportClient{answer: status.Errorf(codes.Internal, "import archive: write /srv/mc/s1.import/level.dat: no space left on device")}),
			false, http.StatusInternalServerError, "internal error"},
		{"this node: bad archive", localImportNode{answer: badZip},
			false, http.StatusBadRequest, "invalid archive: bad archive: zip: not a valid zip file"},
		{"this node: host-side failure", localImportNode{answer: fmt.Errorf("rename staging: permission denied")},
			false, http.StatusInternalServerError, "internal error"},
		{"server moving", localImportNode{},
			true, http.StatusConflict, lifecycle.ErrServerMovingBusyText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, msg := importThrough(tc.node, tc.moving)
			if code != tc.wantCode || msg != tc.wantMsg {
				t.Fatalf("answer = %d %q, want %d %q", code, msg, tc.wantCode, tc.wantMsg)
			}
		})
	}
}
