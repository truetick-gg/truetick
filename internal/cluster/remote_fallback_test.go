package cluster

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/store"
)

// oldAgent implements only the pre-async NodeService surface: the embedded
// Unimplemented struct answers codes.Unimplemented for HibernateAsync and
// RestartAsync, exactly like a not-yet-redeployed agent box.
type oldAgent struct {
	clusterv1.UnimplementedNodeServiceServer
	hibernated []string
	restarted  []string
}

func (o *oldAgent) Hibernate(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	o.hibernated = append(o.hibernated, req.Id)
	return &clusterv1.Empty{}, nil
}

func (o *oldAgent) Restart(_ context.Context, req *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	o.restarted = append(o.restarted, req.Spec.Id)
	return &clusterv1.Empty{}, nil
}

func TestRemoteNodeAsyncFallsBackToBlockingOnOldAgent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	agent := &oldAgent{}
	clusterv1.RegisterNodeServiceServer(srv, agent)
	go srv.Serve(ln)
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	rn := NewRemoteNode(clusterv1.NewNodeServiceClient(conn))

	if err := rn.HibernateAsyncID(context.Background(), "s1"); err != nil {
		t.Fatalf("HibernateAsyncID fallback: %v", err)
	}
	if len(agent.hibernated) != 1 || agent.hibernated[0] != "s1" {
		t.Fatalf("blocking Hibernate not called: %v", agent.hibernated)
	}
	if err := rn.RestartAsyncSpec(context.Background(), store.Server{ID: "s1", RamMB: 2048}); err != nil {
		t.Fatalf("RestartAsyncSpec fallback: %v", err)
	}
	if len(agent.restarted) != 1 || agent.restarted[0] != "s1" {
		t.Fatalf("blocking Restart not called: %v", agent.restarted)
	}
}
