package fleet

import (
	"context"
	"errors"
	"sync"
	"time"

	"mchost/internal/store"
)

// AutoscalerDeps are the injected closures the Autoscaler calls. Using closures
// (not *Manager directly) keeps the Autoscaler unit-testable with fakes.
type AutoscalerDeps struct {
	Provision     func(ctx context.Context, region string, d Demand) (string, error)
	Drain         func(ctx context.Context, nodeID string) error
	ListNodes     func(ctx context.Context) ([]store.Node, error)
	RunningOnNode func(nodeID string) int          // count of running (non-hibernated) servers on a node
	Logf          func(format string, args ...any) // nil → no-op
}

// AutoscalerConfig is the Autoscaler's static policy.
type AutoscalerConfig struct {
	IdleCooldown time.Duration
	MinLifetime  time.Duration
	Demand       Demand // default demand profile for pressure-provisioned nodes
}

// Autoscaler drives scale-up (pressure from admission) and scale-down
// (idle burst node sweep). It is wired into main.go by Task 3.
type Autoscaler struct {
	deps AutoscalerDeps
	cfg  AutoscalerConfig
	now  func() time.Time

	mu         sync.Mutex
	lastActive map[string]time.Time // burst node → last time it had a running server
	draining   map[string]bool      // burst node → drain in progress (lock)
	pending    map[string]bool      // region → pressure-provision in flight
}

// NewAutoscaler constructs an Autoscaler. now is injected for deterministic tests.
func NewAutoscaler(deps AutoscalerDeps, cfg AutoscalerConfig, now func() time.Time) *Autoscaler {
	if deps.Logf == nil {
		deps.Logf = func(string, ...any) {}
	}
	return &Autoscaler{
		deps: deps, cfg: cfg, now: now,
		lastActive: map[string]time.Time{},
		draining:   map[string]bool{},
		pending:    map[string]bool{},
	}
}

// NotifyPressure is called by admission when a region is at capacity. It fires
// a single provision for the region (deduped per-region locally; Provision also
// dedups). Non-fatal: budget/max-nodes/in-flight are logged, not surfaced.
func (a *Autoscaler) NotifyPressure(region string, d Demand) {
	a.mu.Lock()
	if a.pending[region] {
		a.mu.Unlock()
		return
	}
	a.pending[region] = true
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			delete(a.pending, region)
			a.mu.Unlock()
		}()
		id, err := a.deps.Provision(context.Background(), region, d)
		switch {
		case err == nil:
			a.deps.Logf("autoscaler: provisioned burst node %s in %s under pressure", id, region)
		case errors.Is(err, ErrProvisionInFlight), errors.Is(err, ErrBudgetExceeded):
			a.deps.Logf("autoscaler: pressure in %s not provisioned: %v", region, err)
		default:
			a.deps.Logf("autoscaler: pressure provision %s failed: %v", region, err)
		}
	}()
}

// SweepIdle runs one scale-down pass: drain burst nodes that are idle past the
// cooldown and older than minLifetime. Baseline nodes are never touched.
func (a *Autoscaler) SweepIdle(ctx context.Context) {
	nodes, err := a.deps.ListNodes(ctx)
	if err != nil {
		a.deps.Logf("autoscaler: sweep list nodes: %v", err)
		return
	}
	now := a.now()
	for _, nd := range nodes {
		if nd.Role != "burst" || nd.State == "terminated" {
			continue
		}
		running := a.deps.RunningOnNode(nd.ID)

		a.mu.Lock()
		if _, seen := a.lastActive[nd.ID]; !seen {
			a.lastActive[nd.ID] = nd.ProvisionedAt
		}
		if running > 0 {
			a.lastActive[nd.ID] = now
		}
		idleSince := a.lastActive[nd.ID]
		alreadyDraining := a.draining[nd.ID]
		a.mu.Unlock()

		if running > 0 || alreadyDraining {
			continue
		}
		if now.Sub(nd.ProvisionedAt) <= a.cfg.MinLifetime {
			continue
		}
		if now.Sub(idleSince) <= a.cfg.IdleCooldown {
			continue
		}

		a.mu.Lock()
		if a.draining[nd.ID] { // re-check under lock
			a.mu.Unlock()
			continue
		}
		a.draining[nd.ID] = true
		a.mu.Unlock()

		id := nd.ID
		go func() {
			var derr error
			defer func() {
				a.mu.Lock()
				delete(a.draining, id)
				if derr != nil {
					// Stalled drain (e.g. no same-region target with capacity):
					// the node reverted to cordoned. Back off one IdleCooldown
					// before the next sweep retries, instead of re-draining every
					// sweep (which would spam drain_stalled events).
					a.lastActive[id] = a.now()
				} else {
					delete(a.lastActive, id)
				}
				a.mu.Unlock()
			}()
			derr = a.deps.Drain(ctx, id)
			if derr != nil {
				a.deps.Logf("autoscaler: drain %s: %v", id, derr)
			} else {
				a.deps.Logf("autoscaler: drained idle burst node %s", id)
			}
		}()
	}
}

// Run drives SweepIdle on a ticker until ctx is cancelled.
func (a *Autoscaler) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.SweepIdle(ctx)
		}
	}
}
