package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// capacityStubNode is a cluster.NodeClient whose only live method is the
// capacity read. Every other method is the embedded nil interface and panics if
// reached — nothing these tests drive should reach one.
type capacityStubNode struct {
	cluster.NodeClient
	snap  lifecycle.CapacitySnapshot
	err   error
	asked int
}

func (n *capacityStubNode) CapacitySnapshot(context.Context) (lifecycle.CapacitySnapshot, error) {
	n.asked++
	return n.snap, n.err
}

// fullSnapshot is what a node with nothing free would report.
func fullSnapshot() lifecycle.CapacitySnapshot {
	return lifecycle.CapacitySnapshot{CoresUsable: 6.5, CoresUsed: 6.5, PaidCoresUsed: 6.5, RAMUsableMB: 59488, RAMUsedMB: 59488, CpusPerServer: 1}
}

// realRouterCapSvc builds a Service over a REAL cluster.Router with one wired
// remote node, eu-3, carrying server s1 — the shape of a node nodereg keeps
// wired while it is down so it can come back on its next heartbeat
// (internal/nodereg/registry.go).
func realRouterCapSvc(node cluster.NodeClient, down func(nodeID string) bool) *Service {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a1", NodeID: "eu-3", RamMB: 16384, State: "hibernated", Plan: "flat"}}}
	r := cluster.NewRouter(
		func(id string) (string, bool) { srv, ok := fc.m[id]; return srv.NodeID, ok },
		func(id string) (store.Server, bool) { srv, ok := fc.m[id]; return srv, ok },
		map[string]cluster.NodeClient{"eu-3": node},
	)
	if down != nil {
		r.SetDownCheck(down)
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, r)
	svc.SetLocalNodeID("na-1")
	return svc
}

// realRouterFor builds a REAL cluster.Router over nodes that resolves servers
// through s's fakeCache, with the nodes listed in down reported down by the
// liveness check — for tests that must exercise the router's own ok=false
// rather than a fake's.
func realRouterFor(s *Service, nodes map[string]cluster.NodeClient, down ...string) *cluster.Router {
	fc := s.cache.(*fakeCache)
	r := cluster.NewRouter(
		func(id string) (string, bool) { srv, ok := fc.m[id]; return srv.NodeID, ok },
		func(id string) (store.Server, bool) { srv, ok := fc.m[id]; return srv, ok },
		nodes,
	)
	isDown := map[string]bool{}
	for _, id := range down {
		isDown[id] = true
	}
	r.SetDownCheck(func(id string) bool { return isDown[id] })
	return r
}

// TestGetServerCapacityFailedPreconditionWhenNodeDown: the machine hosting the
// server stopped heartbeating. nodereg keeps it wired, so the router still
// holds a client for it, and the router used to answer ok=true with whatever
// the read produced — zeros from a failed RPC — which the panel's fits()
// rendered as "At capacity — we don't oversell". A down node is an honest
// unknown: FailedPrecondition, which the panel reads as "no reading" and
// leaves Start enabled.
//
// The stub would answer "full" if it were asked. That answer must not reach
// the owner, and the node must not even be asked.
func TestGetServerCapacityFailedPreconditionWhenNodeDown(t *testing.T) {
	node := &capacityStubNode{snap: fullSnapshot()}
	svc := realRouterCapSvc(node, func(id string) bool { return id == "eu-3" })

	_, err := svc.GetServerCapacity(ownerCtx("a1"), &pb.GetServerCapacityRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition for a node that is down", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "unavailable") {
		t.Fatalf("message = %q, want it to say the reading is unavailable", status.Convert(err).Message())
	}
	if node.asked != 0 {
		t.Fatalf("the down node was asked for its capacity %d time(s), want 0", node.asked)
	}
}

// The node is not (yet) known to be down, but its read fails — the first
// NodeDownTimeout of an outage, or an agent that heartbeats while its node
// service does not answer. Same honest unknown.
func TestGetServerCapacityFailedPreconditionWhenNodeDoesNotAnswer(t *testing.T) {
	node := &capacityStubNode{err: status.Error(codes.DeadlineExceeded, "context deadline exceeded")}
	svc := realRouterCapSvc(node, nil)

	_, err := svc.GetServerCapacity(ownerCtx("a1"), &pb.GetServerCapacityRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition for a node whose read failed", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "unavailable") {
		t.Fatalf("message = %q, want it to say the reading is unavailable", status.Convert(err).Message())
	}
}

// slowCapacityRouter serves CapacityForNode from snaps, except for the nodes in
// hang: those do not answer until the test ends — all a RouterPort caller sees
// of a node whose read neither succeeds nor fails.
type slowCapacityRouter struct {
	fakeRouter
	snaps   map[string]lifecycle.CapacitySnapshot
	hang    map[string]bool
	release chan struct{}
}

func newSlowCapacityRouter(t *testing.T, snaps map[string]lifecycle.CapacitySnapshot, hang ...string) *slowCapacityRouter {
	t.Helper()
	r := &slowCapacityRouter{snaps: snaps, hang: map[string]bool{}, release: make(chan struct{})}
	for _, id := range hang {
		r.hang[id] = true
	}
	t.Cleanup(func() { close(r.release) })
	return r
}

func (r *slowCapacityRouter) CapacityForNode(nodeID string) (lifecycle.CapacitySnapshot, bool) {
	if r.hang[nodeID] {
		<-r.release
		return lifecycle.CapacitySnapshot{}, false
	}
	snap, ok := r.snaps[nodeID]
	return snap, ok
}

// withCapacityFanoutTimeout shortens the shared capacity deadline for one test.
// Safe only because no test in this package runs in parallel.
func withCapacityFanoutTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := capacityFanoutTimeout
	capacityFanoutTimeout = d
	t.Cleanup(func() { capacityFanoutTimeout = old })
}

// regionSvcWithRouter is newRegionSvc (regions_test.go) over a caller-supplied
// router.
func regionSvcWithRouter(router RouterPort, nodes []store.Node) *Service {
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, router)
	svc.SetNodeRegistry(nodes)
	return svc
}
