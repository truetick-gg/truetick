package clustersvc_test

import (
	"context"
	"testing"
	"time"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// slowStopEngine is the node's Docker with a stop that takes stopTakes — a big
// world's shutdown save, or a core that ignores SIGTERM and waits out the
// whole grace (Pumpkin, cmd/controlplane agent.go). A stop whose context ends
// first fails the way the Docker client does, with the context's error.
type slowStopEngine struct {
	lifecycle.Engine
	stopTakes time.Duration
}

func (e slowStopEngine) Stop(ctx context.Context, name string) error {
	select {
	case <-time.After(e.stopTakes):
		return e.Engine.Stop(ctx, name)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A stop the control plane asks of this node through the Hibernate RPC must
// finish even when the caller's deadline runs out first. gRPC carries that
// deadline into this handler, and the stop used to run on it: the control
// node's 30 s budget for the call (cluster remoteNode.HibernateID) is shorter
// than PreStop plus the engine's 30 s SIGTERM grace, so a slow stop was cut in
// half and the controller reset the server to RUNNING — the quota sweep's (or
// a biller's) stop did not happen, and a container that went down anyway was
// later reported as a crash (final review 2026-09-23, B10). Scaled down here:
// the caller allows 20 ms, the stop needs 150 ms.
func TestHibernateRPCFinishesAStopTheCallerStoppedWaitingFor(t *testing.T) {
	ctx := context.Background()
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMB: 1024, Plan: "metered"})
	eng := lifecycle.NewFakeEngine()
	if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx, "mc_s1"); err != nil {
		t.Fatal(err)
	}
	as.SetState("s1", lifecycle.StateRunning)
	ctl := lifecycle.NewController(as, slowStopEngine{Engine: eng, stopTakes: 150 * time.Millisecond}, readyProbe{}, lifecycle.ControllerConfig{
		StartTimeout:  5 * time.Second,
		PollInterval:  time.Millisecond,
		CpusPerServer: 1,
		Cap:           lifecycle.Capacity{Cores: 8, RAMMB: 16384},
	})
	srv := clustersvc.NewNodeServer(ctl, &fakeProvisioner{}, as)

	callCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := srv.Hibernate(callCtx, &clusterv1.IdRequest{Id: "s1"}); err != nil {
		t.Fatalf("Hibernate: %v — the stop ran on the caller's deadline", err)
	}
	if r, _ := as.Get("s1"); r.State != lifecycle.StateHibernated {
		t.Fatalf("state after the stop = %v, want hibernated: the caller's deadline cut the stop and the controller reset the server", r.State)
	}
	if eng.IsRunning("mc_s1") {
		t.Fatal("the container is still running after the stop")
	}
}
