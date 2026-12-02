package clustersvc

import (
	"context"
	"time"

	"mchost/internal/lifecycle"
)

// BoundStops wraps an agent's engine so that each container stop runs under
// budget, counted from the moment that stop starts (cmd/controlplane agent.go
// wires cluster.AgentStopBudget). Every other engine call passes through.
//
// The bound lives here, at the stop itself, because nothing earlier knows when
// the stop starts: the lifecycle controller first takes the server's lock, a
// plain mutex that a boot's readiness loop holds for up to the start timeout (4
// min, 10 min modded), then runs PreStop. A budget taken when the Hibernate RPC
// arrived (NodeServer.Hibernate, until the DELTA review of 2026-09-23) was
// spent on that wait, so a stop that queued behind a boot ran on an expired
// context, failed at once, and the controller wrote RUNNING back
// (hibernate-budget-consumed-by-lock-wait).
//
// A caller's own deadline or cancellation, if it is shorter, still applies:
// the NodeService handlers detach their stops from the RPC's first
// (context.WithoutCancel), so a caller that stops waiting no longer cuts them.
func BoundStops(eng lifecycle.Engine, budget time.Duration) lifecycle.Engine {
	return stopBudgetEngine{Engine: eng, budget: budget}
}

type stopBudgetEngine struct {
	lifecycle.Engine
	budget time.Duration
}

func (e stopBudgetEngine) Stop(ctx context.Context, container string) error {
	ctx, cancel := context.WithTimeout(ctx, e.budget)
	defer cancel()
	return e.Engine.Stop(ctx, container)
}
