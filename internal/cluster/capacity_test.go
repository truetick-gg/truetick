package cluster

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// capacityAgent is an agent whose GetCapacity is scripted per test: it answers,
// fails with a fixed error, or never answers at all.
type capacityAgent struct {
	clusterv1.UnimplementedNodeServiceServer
	// err, when set, is what GetCapacity returns instead of a snapshot.
	err error
	// release, when set, makes GetCapacity block until it is closed — a
	// black-holed agent: no answer and no error, however long the caller
	// waits. It deliberately ignores the RPC's own context, as a box that died
	// without a FIN does.
	release chan struct{}
	calls   atomic.Int64
	// deadlineIn records how long the call had left when the handler ran; 0 =
	// the call carried no deadline at all.
	deadlineIn atomic.Int64
}

func (a *capacityAgent) GetCapacity(ctx context.Context, _ *clusterv1.Empty) (*clusterv1.CapacitySnapshot, error) {
	a.calls.Add(1)
	if dl, ok := ctx.Deadline(); ok {
		a.deadlineIn.Store(int64(time.Until(dl)))
	}
	if a.release != nil {
		<-a.release
	}
	if a.err != nil {
		return nil, a.err
	}
	return &clusterv1.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 1, RamUsableMb: 59488, CpusPerServer: 1}, nil
}

// agentClient serves agent over bufconn and returns a client for it.
func agentClient(t *testing.T, agent *capacityAgent) clusterv1.NodeServiceClient {
	t.Helper()
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	clusterv1.RegisterNodeServiceServer(srv, agent)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	if agent.release != nil {
		// Registered after srv.Stop, so it runs first (t.Cleanup is LIFO):
		// the blocked handler must be let go before the server is stopped.
		t.Cleanup(func() { close(agent.release) })
	}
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

// mustCapacity reads n's capacity and fails the test if the read itself
// failed — for tests about what a SUCCESSFUL read carries.
func mustCapacity(t *testing.T, n NodeClient) lifecycle.CapacitySnapshot {
	t.Helper()
	snap, err := n.CapacitySnapshot(context.Background())
	if err != nil {
		t.Fatalf("CapacitySnapshot: %v", err)
	}
	return snap
}

// routerOverAgent wires agent into a Router as remote node "eu-1".
func routerOverAgent(t *testing.T, agent *capacityAgent) *Router {
	t.Helper()
	return NewRouter(
		func(string) (string, bool) { return "eu-1", true },
		func(string) (store.Server, bool) { return store.Server{}, false },
		map[string]NodeClient{"eu-1": NewRemoteNode(agentClient(t, agent))},
	)
}

// TestCapacityForNodeTimesOut: an agent that never answers GetCapacity — a
// half-open connection, a box that died without closing its sockets — must not
// hold the caller. The read used to run on context.Background() with no
// deadline, so every path that asks (ListRegions, GetFleetStats, a sleeping
// server's page, capwatch) waited for as long as the kernel kept
// retransmitting. The acceptance bound is 3 s; the production deadline sits
// below it.
func TestCapacityForNodeTimesOut(t *testing.T) {
	r := routerOverAgent(t, &capacityAgent{release: make(chan struct{})})

	type answer struct {
		ok   bool
		took time.Duration
	}
	done := make(chan answer, 1)
	start := time.Now()
	go func() {
		_, ok := r.CapacityForNode("eu-1")
		done <- answer{ok: ok, took: time.Since(start)}
	}()
	select {
	case a := <-done:
		if a.ok {
			t.Fatal("an agent that never answered was reported as a capacity reading (ok=true)")
		}
		if a.took > 3*time.Second {
			t.Fatalf("CapacityForNode took %v, want no longer than 3s", a.took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CapacityForNode is still waiting on an agent that never answers after 5s — the capacity read has no deadline")
	}
}

// TestCapacityForNodeFailedReadIsNotOK: a read that FAILED is not a reading.
// The remote leg used to swallow the error and hand back an all-zero snapshot
// with ok=true, which the panel's fits() reads as "0 cores usable" and renders
// as "At capacity — we don't oversell" for a machine that is merely
// unreachable.
func TestCapacityForNodeFailedReadIsNotOK(t *testing.T) {
	r := routerOverAgent(t, &capacityAgent{err: status.Error(codes.Unavailable, "connection refused")})
	if snap, ok := r.CapacityForNode("eu-1"); ok {
		t.Fatalf("a failed GetCapacity was reported as a reading: ok=true, snap=%+v", snap)
	}
}

// The remote leg hands the failure to its caller instead of a zero snapshot:
// the error is the only thing that tells "no answer" apart from "a machine
// with nothing free".
func TestRemoteNodeCapacitySnapshotReturnsTheError(t *testing.T) {
	cli := agentClient(t, &capacityAgent{err: status.Error(codes.Unavailable, "connection refused")})
	if _, err := NewRemoteNode(cli).CapacitySnapshot(context.Background()); status.Code(err) != codes.Unavailable {
		t.Fatalf("err = %v, want the agent's Unavailable passed through", err)
	}
}

// The bound belongs to the remote leg itself, so it holds for a caller that has
// no deadline of its own — Router.CapacityForNode takes no context and passes
// context.Background().
func TestRemoteNodeCapacitySnapshotCarriesItsOwnDeadline(t *testing.T) {
	agent := &capacityAgent{}
	if _, err := NewRemoteNode(agentClient(t, agent)).CapacitySnapshot(context.Background()); err != nil {
		t.Fatalf("CapacitySnapshot: %v", err)
	}
	left := time.Duration(agent.deadlineIn.Load())
	if left <= 0 || left > CapacityTimeout {
		t.Fatalf("the agent saw %v left on the call, want a deadline within CapacityTimeout (%v)", left, CapacityTimeout)
	}
}

// askedNode counts capacity reads on top of captureNode's no-op NodeClient.
type askedNode struct {
	*captureNode
	snap  lifecycle.CapacitySnapshot
	asked int
}

func (n *askedNode) CapacitySnapshot(context.Context) (lifecycle.CapacitySnapshot, error) {
	n.asked++
	return n.snap, nil
}

// TestCapacityForNodeSkipsADownNode: nodereg keeps a "down" node wired so it
// can come back on its next heartbeat, so the router still holds a client for
// it. Its capacity is unknown, and asking costs a black-holed agent's caller
// the full CapacityTimeout — so it is not asked at all. The down node here
// would answer "full" if it were: that stale answer must not reach anyone.
func TestCapacityForNodeSkipsADownNode(t *testing.T) {
	down := &askedNode{captureNode: &captureNode{}, snap: lifecycle.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 6.5, RAMUsableMB: 59488, RAMUsedMB: 59488}}
	up := &askedNode{captureNode: &captureNode{}, snap: lifecycle.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 1, RAMUsableMB: 59488}}
	r := NewRouter(
		func(string) (string, bool) { return "", false },
		func(string) (store.Server, bool) { return store.Server{}, false },
		map[string]NodeClient{"eu-1": down, "eu-2": up},
	)
	r.SetDownCheck(func(id string) bool { return id == "eu-1" })

	if snap, ok := r.CapacityForNode("eu-1"); ok {
		t.Fatalf("a node the liveness check calls down was read as capacity: %+v", snap)
	}
	if down.asked != 0 {
		t.Fatalf("the down node was asked %d time(s), want 0", down.asked)
	}
	if snap, ok := r.CapacityForNode("eu-2"); !ok || snap.CoresUsed != 1 {
		t.Fatalf("a live node's reading was lost: ok=%v snap=%+v", ok, snap)
	}
}

// The in-process node is this very process: it has no heartbeat to miss, so a
// liveness predicate that has never heard from it (the control node never
// heartbeats to itself) must not blank its capacity out.
func TestCapacityForNodeNeverSkipsTheInProcessNode(t *testing.T) {
	local := NewLocalNode(&fakeCtrl{}, &fakeProv{}, nil, nil, nil, nil, nil, "")
	r := NewRouter(
		func(string) (string, bool) { return "", false },
		func(string) (store.Server, bool) { return store.Server{}, false },
		map[string]NodeClient{"na-1": local},
	)
	r.SetDownCheck(func(string) bool { return true })
	if _, ok := r.CapacityForNode("na-1"); !ok {
		t.Fatal("the in-process node's capacity was dropped by the liveness check")
	}
}
