package clustersvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"mchost/internal/cluster"
	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// eventually polls cond for up to 2 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func restartSpec() *clusterv1.StartRequest {
	return &clusterv1.StartRequest{Spec: cluster.SpecFromStore(store.Server{
		ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMB: 2048, Plan: "metered",
	})}
}

// The Restart RPC's twin of TestHibernateRPCFinishesAStopTheCallerStoppedWaitingFor.
// A running server's RAM resize and a scheduled restart go through it
// (cluster remoteNode.RestartSpec), and its stop ran on the caller's deadline:
// a slow stop — a core that ignores SIGTERM (Pumpkin), a big world's shutdown
// save — was cut, the controller reset the server to RUNNING, the start then
// found it running and did nothing, and the RPC answered success. The resize
// reported "applied" with the new RAM not applied, and the container that went
// down anyway was reported as a crash (DELTA review 2026-09-23,
// restart-rpc-stop-on-caller-deadline). Scaled down: the caller allows 20 ms,
// the stop needs 150 ms.
func TestRestartRPCRestartsAServerWhoseStopOutlastsTheCaller(t *testing.T) {
	as, eng := runningServer(t)
	cfg := testControllerConfig()
	// The agent's start gate is a round trip to the control plane
	// (AuthorizeWake, fail-closed): on a context that is already over it
	// refuses, and the restart would end as a stop.
	cfg.PreStart = func(ctx context.Context, _ string) error { return ctx.Err() }
	ctl := lifecycle.NewController(as, slowStopEngine{Engine: eng, stopTakes: 150 * time.Millisecond}, readyProbe{}, cfg)
	srv := clustersvc.NewNodeServer(ctl, &fakeProvisioner{}, as)

	callCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := srv.Restart(callCtx, restartSpec()); err != nil {
		t.Fatalf("Restart: %v — the caller's deadline cut the stop or the start", err)
	}
	eventually(t, "the container to be started again", func() bool { return eng.Starts("mc_s1") == 2 })
	eventually(t, "the server to be RUNNING again", func() bool {
		r, _ := as.Get("s1")
		return r.State == lifecycle.StateRunning
	})
	if r, _ := as.Get("s1"); r.RamMB != 2048 {
		t.Fatalf("RamMB after the restart = %d, want the new spec's 2048", r.RamMB)
	}
}

// A stop that really failed must not read as a restart. The controller writes
// RUNNING back after a failed stop, so the start that follows found a running
// server, did nothing, and the RPC answered success; the resize then told the
// owner the new RAM was applied.
func TestRestartRPCReportsAStopThatFailed(t *testing.T) {
	as, eng := runningServer(t)
	eng.SetStopErr("mc_s1", errors.New("docker: cannot stop container mc_s1: permission denied"))
	ctl := lifecycle.NewController(as, eng, readyProbe{}, testControllerConfig())
	srv := clustersvc.NewNodeServer(ctl, &fakeProvisioner{}, as)

	if _, err := srv.Restart(context.Background(), restartSpec()); err == nil {
		t.Fatal("Restart = nil after a failed stop: a restart that did not happen was reported as done")
	}
	if n := eng.Starts("mc_s1"); n != 1 {
		t.Fatalf("container starts = %d, want 1 (the original start only)", n)
	}
	if r, _ := as.Get("s1"); r.State != lifecycle.StateRunning {
		t.Fatalf("state after the failed stop = %v, want RUNNING (the container still runs)", r.State)
	}
}
