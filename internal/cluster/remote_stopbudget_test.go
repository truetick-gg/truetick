package cluster

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/store"
)

// deadlineClient is an agent's NodeService that records how long each call's
// context had left when the call arrived.
type deadlineClient struct {
	clusterv1.NodeServiceClient
	hibernateLeft, restartLeft time.Duration
}

func left(ctx context.Context) time.Duration {
	dl, ok := ctx.Deadline()
	if !ok {
		return time.Duration(1<<63 - 1)
	}
	return time.Until(dl)
}

func (c *deadlineClient) Hibernate(ctx context.Context, _ *clusterv1.IdRequest, _ ...grpc.CallOption) (*clusterv1.Empty, error) {
	c.hibernateLeft = left(ctx)
	return &clusterv1.Empty{}, nil
}

func (c *deadlineClient) Restart(ctx context.Context, _ *clusterv1.StartRequest, _ ...grpc.CallOption) (*clusterv1.Empty, error) {
	c.restartLeft = left(ctx)
	return &clusterv1.Empty{}, nil
}

// A Hibernate call waits out the agent's whole stop — its PreStop (the RCON
// save flush) and then the stop itself, bounded by AgentStopBudget — so the
// caller gets the stop's real outcome. At 30 s it gave up on every stop that
// outlasts PreStop plus the 30 s SIGTERM grace (a core that ignores SIGTERM,
// a big world's shutdown save): the billers' "$0, server stopped" notice, the
// spend-cap and free-grant notices were skipped for a stop that completed
// anyway, and the quota sweep saw only "unconfirmed" (DELTA review 2026-09-23).
func TestRemoteHibernateWaitsOutTheAgentsWholeStop(t *testing.T) {
	cli := &deadlineClient{}
	if err := NewRemoteNode(cli).HibernateID(context.Background(), "s1"); err != nil {
		t.Fatalf("HibernateID: %v", err)
	}
	if want := agentPreStopWorst + AgentStopBudget; cli.hibernateLeft < want {
		t.Fatalf("Hibernate call budget = %v, want at least the agent's PreStop plus its stop budget (%v)", cli.hibernateLeft.Round(time.Second), want)
	}
}

// A Restart call (a running server's RAM resize, a scheduled restart) waits
// out the agent's stop and then the start's synchronous half.
func TestRemoteRestartWaitsOutTheAgentsStopAndStart(t *testing.T) {
	cli := &deadlineClient{}
	if err := NewRemoteNode(cli).RestartSpec(context.Background(), store.Server{ID: "s1"}); err != nil {
		t.Fatalf("RestartSpec: %v", err)
	}
	if want := agentPreStopWorst + AgentStopBudget + AgentStartBudget; cli.restartLeft < want {
		t.Fatalf("Restart call budget = %v, want at least the agent's PreStop, stop and start budgets (%v)", cli.restartLeft.Round(time.Second), want)
	}
}
