package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/billing"
	"mchost/internal/cluster"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/store"
)

// slowStopAgent is an agent node whose stop takes stopTakes: a core that
// ignores SIGTERM rides out the 30 s grace (Pumpkin), a big world saves on
// shutdown. It finishes the stop either way (clustersvc NodeServer.Hibernate
// detaches it from the caller); a caller whose deadline comes first gets
// DeadlineExceeded, as gRPC gives it.
type slowStopAgent struct {
	clusterv1.NodeServiceClient
	stopTakes time.Duration
	mu        sync.Mutex
	stopped   []string
}

func (a *slowStopAgent) Hibernate(ctx context.Context, req *clusterv1.IdRequest, _ ...grpc.CallOption) (*clusterv1.Empty, error) {
	a.mu.Lock()
	a.stopped = append(a.stopped, req.Id)
	a.mu.Unlock()
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < a.stopTakes {
		return nil, status.Error(codes.DeadlineExceeded, "context deadline exceeded")
	}
	return &clusterv1.Empty{}, nil
}

// routerTo routes every server to one agent node, as main.go's router does
// for an agent-node server.
func routerTo(agent clusterv1.NodeServiceClient) *cluster.Router {
	return cluster.NewRouter(
		func(string) (string, bool) { return "eu-2", true },
		func(id string) (store.Server, bool) { return store.Server{ID: id, NodeID: "eu-2"}, true },
		map[string]cluster.NodeClient{"eu-2": cluster.NewRemoteNode(agent)},
	)
}

// meterLedger is a BillingStore over one wallet with nothing else enabled.
type meterLedger struct {
	servers []store.Server
	balance int64
}

func (l *meterLedger) ListRunningServers(context.Context) ([]store.Server, error) {
	return l.servers, nil
}
func (l *meterLedger) DebitAndLog(_ context.Context, _, _ string, amount, _ int64) (int64, error) {
	l.balance -= amount
	return l.balance, nil
}
func (l *meterLedger) GetWallet(_ context.Context, accountID string) (store.Wallet, error) {
	return store.Wallet{AccountID: accountID, BalanceMicros: l.balance}, nil
}
func (l *meterLedger) IncrFreeAwakeAndGet(context.Context, string, string, int64) (int64, error) {
	return 0, nil
}
func (l *meterLedger) SpendCap(context.Context, string) (int64, error)   { return 0, nil }
func (l *meterLedger) MonthSpend(context.Context, string) (int64, error) { return 0, nil }
func (l *meterLedger) ListActiveDiscounts(context.Context, time.Time) (map[string]int32, error) {
	return nil, nil
}

// noticeLog records onEnforceStop calls.
type noticeLog struct {
	mu  sync.Mutex
	ids []string
}

func (n *noticeLog) add(_ context.Context, _, serverID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ids = append(n.ids, serverID)
}

func (n *noticeLog) got() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.ids...)
}

// The meter stops an agent-node server whose wallet reached $0, and the stop
// takes 45 s. The owner's "$0, server stopped" notice fires only when the stop
// call returns nil; at the call's old 30 s it returned DeadlineExceeded, the
// agent finished the stop anyway, the server left the running list, and the
// notice was never sent (DELTA review 2026-09-23,
// biller-notice-lost-on-unconfirmed-stop). Through the chain main.go builds:
// billStops.hibernator(router) → cluster remote node → the agent.
func TestMeterAnnouncesAZeroBalanceStopThatTakesLongerThan30s(t *testing.T) {
	agent := &slowStopAgent{stopTakes: 45 * time.Second}
	ledger := &meterLedger{servers: []store.Server{{ID: "pump", AccountID: "acc1", RamMB: 2048, Plan: "metered", NodeID: "eu-2"}}}
	var stops billingStops
	m := billing.New(ledger, stops.hibernator(routerTo(agent)), billing.MeterConfig{Interval: time.Millisecond, RateMicrosPerGBHour: 12_000})
	var notices noticeLog
	m.SetOnEnforceStop(notices.add)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.SetOnTick(cancel) // one sweep
	m.Run(ctx)

	if len(agent.stopped) == 0 {
		t.Fatal("the meter never asked the agent to stop the server at $0")
	}
	if got := notices.got(); len(got) == 0 || got[0] != "pump" {
		t.Fatalf("stop notices = %v, want [pump]: the 45 s stop outlasted the call and the owner was never told", got)
	}
}

// A stop can outlast even the longer call: queued behind a boot that holds the
// server's lifecycle lock, it lands minutes later. The call then returns
// DeadlineExceeded, and the notice follows once the server is seen stopped
// (billing stopFollowUp, with the lookup main.go wires: billServerState).
func TestMeterAnnouncesAStopThatOutlastsTheCallOnceItLands(t *testing.T) {
	agent := &slowStopAgent{stopTakes: 5 * time.Minute}
	ledger := &meterLedger{servers: []store.Server{{ID: "pump", AccountID: "acc1", RamMB: 2048, Plan: "metered", NodeID: "eu-2"}}}
	var stops billingStops
	m := billing.New(ledger, stops.hibernator(routerTo(agent)), billing.MeterConfig{Interval: time.Millisecond, RateMicrosPerGBHour: 12_000})
	states := map[string]string{"pump": "running"}
	var statesMu sync.Mutex
	m.SetServerState(func(_ context.Context, id string) (string, bool) {
		statesMu.Lock()
		defer statesMu.Unlock()
		s, ok := states[id]
		return s, ok
	})
	var notices noticeLog
	m.SetOnEnforceStop(notices.add)
	var endSweep context.CancelFunc
	m.SetOnTick(func() { endSweep() })
	sweep := func() {
		ctx, cancel := context.WithCancel(context.Background())
		endSweep = cancel
		m.Run(ctx)
	}

	sweep()
	if got := notices.got(); len(got) != 0 {
		t.Fatalf("stop notices after the call gave up = %v, want none yet", got)
	}
	// The agent finished the stop; its report reached this node.
	statesMu.Lock()
	states["pump"] = "hibernated"
	statesMu.Unlock()
	ledger.servers = nil
	sweep()
	if got := notices.got(); len(got) != 1 || got[0] != "pump" {
		t.Fatalf("stop notices = %v, want [pump] once the stop landed", got)
	}
}

// The flat biller's twin: a flat server charged to below $0.
func TestFlatBillerAnnouncesAZeroBalanceStopThatTakesLongerThan30s(t *testing.T) {
	agent := &slowStopAgent{stopTakes: 45 * time.Second}
	ledger := &flatLedger{servers: []store.Server{{ID: "pump", AccountID: "acc1", RamMB: 16384, Plan: "flat", NodeID: "eu-2"}}, balance: 1_000_000}
	var stops billingStops
	flat := billing.NewFlatBiller(ledger, stops.hibernator(routerTo(agent)), 3_000_000)
	var notices noticeLog
	flat.SetOnEnforceStop(notices.add)
	sweepOnce(flat)

	if len(agent.stopped) != 1 {
		t.Fatalf("agent stops = %v, want the one at $0", agent.stopped)
	}
	if got := notices.got(); len(got) != 1 || got[0] != "pump" {
		t.Fatalf("stop notices = %v, want [pump]: the 45 s stop outlasted the call and the owner was never told", got)
	}
}
