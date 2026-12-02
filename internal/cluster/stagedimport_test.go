package cluster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/store"
)

// stagingNodeServer is an agent as far as a two-phase world import goes (R-N4
// B7b): it records the staged upload and the ids committed and discarded.
type stagingNodeServer struct {
	clusterv1.UnimplementedNodeServiceServer
	stagedID             string
	staged               []byte
	committed, discarded []string
	commitBudget         time.Duration
}

func (f *stagingNodeServer) StageWorldImport(stream grpc.ClientStreamingServer[clusterv1.WorldChunk, clusterv1.Empty]) error {
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch v := msg.Msg.(type) {
		case *clusterv1.WorldChunk_Header:
			f.stagedID = v.Header.ServerId
		case *clusterv1.WorldChunk_Data:
			f.staged = append(f.staged, v.Data...)
		}
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

func (f *stagingNodeServer) CommitWorldImport(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	f.committed = append(f.committed, req.Id)
	if dl, ok := ctx.Deadline(); ok {
		f.commitBudget = time.Until(dl)
	}
	return &clusterv1.Empty{}, nil
}

func (f *stagingNodeServer) DiscardWorldImport(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	f.discarded = append(f.discarded, req.Id)
	return &clusterv1.Empty{}, nil
}

func newStagingNode(t *testing.T) (*stagingNodeServer, NodeClient) {
	t.Helper()
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	fake := &stagingNodeServer{}
	clusterv1.RegisterNodeServiceServer(srv, fake)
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
	return fake, NewRemoteNode(clusterv1.NewNodeServiceClient(conn))
}

// The agent gets the header and the whole upload, then the commit and the
// discard by id; the commit, which removes the old data dir, gets a restore's
// budget rather than rpcCtx's 30 seconds.
func TestRemoteNodeWorldImportInTwoPhases(t *testing.T) {
	fake, rn := newStagingNode(t)
	ctx := context.Background()
	payload := strings.Repeat("world-archive ", chunkSize/8) // more than one chunk
	if err := rn.StageWorldImport(ctx, "s1", strings.NewReader(payload)); err != nil {
		t.Fatalf("StageWorldImport: %v", err)
	}
	if fake.stagedID != "s1" || string(fake.staged) != payload {
		t.Fatalf("the agent staged %d bytes for %q, want all %d for s1", len(fake.staged), fake.stagedID, len(payload))
	}
	if err := rn.CommitWorldImport(ctx, "s1"); err != nil {
		t.Fatalf("CommitWorldImport: %v", err)
	}
	if err := rn.DiscardWorldImport(ctx, "s2"); err != nil {
		t.Fatalf("DiscardWorldImport: %v", err)
	}
	if !reflect.DeepEqual(fake.committed, []string{"s1"}) || !reflect.DeepEqual(fake.discarded, []string{"s2"}) {
		t.Fatalf("committed %v, discarded %v", fake.committed, fake.discarded)
	}
	if fake.commitBudget < time.Minute {
		t.Fatalf("the commit had %v to remove the old data dir — want a restore's budget", fake.commitBudget)
	}
}

// On this node the phases go straight to the backup manager: the upload is
// spooled whole, and past the cap the manager is never reached.
func TestLocalNodeWorldImportInTwoPhases(t *testing.T) {
	fb := &fakeBackups{}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	ctx := context.Background()
	if err := n.StageWorldImport(ctx, "s1", bytes.NewReader([]byte("world-archive"))); err != nil {
		t.Fatalf("StageWorldImport: %v", err)
	}
	if string(fb.stagedContent) != "world-archive" {
		t.Fatalf("staged %q", fb.stagedContent)
	}
	if err := n.CommitWorldImport(ctx, "s1"); err != nil || fb.committed != "s1" {
		t.Fatalf("CommitWorldImport: %v (committed %q)", err, fb.committed)
	}
	if err := n.DiscardWorldImport(ctx, "s1"); err != nil || fb.discarded != "s1" {
		t.Fatalf("DiscardWorldImport: %v (discarded %q)", err, fb.discarded)
	}

	fb2 := &fakeBackups{}
	n2 := NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb2, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	err := n2.StageWorldImport(ctx, "s1", &sizedReader{size: importWorldCap + 1})
	if err == nil || !strings.Contains(err.Error(), "exceeds 512 MiB cap") {
		t.Fatalf("an upload past the cap: %v, want the cap named", err)
	}
	if fb2.stagedContent != nil {
		t.Fatal("an upload past the cap reached the backup manager")
	}
}

// A move that began after an import was staged must not strand the staged
// files: the discard goes through while the server moves (the stage and the
// commit are refused — TestRouterMutationsRefusedWhileMoving).
func TestDiscardWorldImportGoesThroughAMove(t *testing.T) {
	nc := &captureNode{}
	r := movingTestRouter(t, nc)
	r.SetMovingCheck(func(string) bool { return true })
	if err := r.DiscardWorldImport(context.Background(), "na-1", "s1"); err != nil {
		t.Fatalf("DiscardWorldImport during a move: %v", err)
	}
	if !reflect.DeepEqual(nc.calls, []string{"DiscardWorldImport"}) {
		t.Fatalf("node calls = %v, want the discard", nc.calls)
	}
}

// The import stays on the node it was staged on (B7b review, M1): the stage
// answers that node, the commit goes there only while the server is still
// there, and the discard goes there by name — even once the server resolves
// elsewhere, or not at all (deleted during the upload).
func TestRouterWorldImportStaysOnItsNode(t *testing.T) {
	a, b := &captureNode{}, &captureNode{}
	cur, known := "na-1", true
	r := NewRouter(
		func(string) (string, bool) { return cur, known },
		mapSpecOf(map[string]store.Server{"s1": {ID: "s1"}}),
		map[string]NodeClient{"na-1": a, "na-2": b},
	)
	ctx := context.Background()
	node, err := r.StageWorldImport(ctx, "s1", strings.NewReader("x"))
	if err != nil || node != "na-1" {
		t.Fatalf("StageWorldImport = %q, %v; want na-1", node, err)
	}

	cur = "na-2" // moved during the upload
	if err := r.CommitWorldImport(ctx, node, "s1"); !errors.Is(err, ErrStagedElsewhere) {
		t.Fatalf("commit after a move: %v, want ErrStagedElsewhere", err)
	}
	if err := r.DiscardWorldImport(ctx, node, "s1"); err != nil {
		t.Fatalf("discard after a move: %v", err)
	}
	if !reflect.DeepEqual(a.calls, []string{"StageWorldImport", "DiscardWorldImport"}) || len(b.calls) != 0 {
		t.Fatalf("na-1 calls %v, na-2 calls %v — want stage and discard on na-1, nothing on na-2", a.calls, b.calls)
	}

	known = false // deleted during the upload
	if err := r.DiscardWorldImport(ctx, node, "s1"); err != nil {
		t.Fatalf("discard for a deleted server: %v", err)
	}
	if err := r.CommitWorldImport(ctx, node, "s1"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("commit for a deleted server: %v, want ErrUnknownNode", err)
	}
	if err := r.DiscardWorldImport(ctx, "na-9", "s1"); err == nil {
		t.Fatal("discard on an unknown node: want an error")
	}

	cur, known = "na-1", true
	if err := r.CommitWorldImport(ctx, node, "s1"); err != nil {
		t.Fatalf("commit on the staged node: %v", err)
	}
	if got := a.calls[len(a.calls)-1]; got != "CommitWorldImport" {
		t.Fatalf("na-1's last call = %q, want the commit", got)
	}
}
