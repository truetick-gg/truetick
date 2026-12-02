package lifecycle

import (
	"context"
	"log"
	"time"
)

// Reprovisioner recreates a server's missing container. World data lives in
// the per-server bind mount, so recreation is lossless. Implemented in main
// over provision.Provisioner + registry.Cache.
//
// Contract: called with the server's per-server lifecycle mutex HELD. The
// implementation must not call back into Controller (or anything that takes
// the same per-server lock) — the mutex is non-reentrant and that would
// self-deadlock. It may block joins to that server for the duration (e.g. an
// image pull), so it must honor ctx cancellation.
type Reprovisioner interface {
	Reprovision(ctx context.Context, id string) error
}

// WithServerLock runs fn while holding the server's per-server lock,
// serializing it against transitions (EnsureRunning/Hibernate) and the
// reconciler. The API layer wraps create/delete in it so a reconcile tick
// cannot interleave with a half-created or half-deleted server. fn must not
// call back into the controller (non-reentrant mutex).
func (c *controller) WithServerLock(id string, fn func() error) error {
	l := c.lockFor(id)
	l.Lock()
	defer l.Unlock()
	return fn()
}

// ReconcileAll forces each server's persisted state back into agreement with
// the actual container state (decision matrix in ADR-0016). It runs once at
// boot — before any traffic or billing — and then periodically.
func (c *controller) ReconcileAll(ctx context.Context, servers []ServerRecord, reprov Reprovisioner) {
	for _, s := range servers {
		if c.cfg.NodeID != "" && s.NodeID != c.cfg.NodeID {
			continue // remote-node servers are the owning agent's responsibility
		}
		c.reconcileOne(ctx, s.ID, reprov)
	}
}

func (c *controller) reconcileOne(ctx context.Context, id string, reprov Reprovisioner) {
	l := c.lockFor(id)
	if !l.TryLock() {
		return // transition in flight — it owns the state
	}
	defer l.Unlock()
	// A move or a held rename owns this id (ADR-0083, Task 16 fix C1): a held
	// rename leaves mc_<id> missing on purpose — the node already renamed it —
	// and ContainerMissing → Reprovision here would boot an empty world on a
	// fresh port. The latch is released when the operation settles; the next
	// tick reconciles as usual.
	if c.cfg.Moving != nil && c.cfg.Moving(id) {
		return
	}

	b, ok := c.store.Get(id) // re-read under the lock; the caller's snapshot may be stale
	if !ok {
		return
	}

	switch {
	case b.State == StateInstalling || b.State == StateInstallFailed:
		// Install states are owned by the Installer, not the reconciler.
		if c.cfg.InstallActive != nil && c.cfg.InstallActive(id) {
			return // live install in this process — leave it alone
		}
		if b.State == StateInstalling {
			// Orphaned by a control-plane restart (no in-process installer).
			// Remove the defunct SETUP_ONLY container too: install_failed is
			// excluded from capacity accounting, so a lingering container would
			// hold a CPU/RAM slot the node believes is free (anti-oversell
			// violation). Best-effort — log and continue if removal fails.
			log.Printf("reconcile: server %s: orphaned install -> install_failed", id)
			if err := c.eng.Remove(ctx, b.Container); err != nil {
				log.Printf("reconcile: server %s: remove orphaned install container: %v", id, err)
			}
			c.store.SetState(id, StateInstallFailed)
		}
		// install_failed: stays put until the user retries or deletes.

	default:
		st, err := c.eng.Status(ctx, b.Container)
		if err != nil {
			log.Printf("reconcile: server %s: container status: %v", id, err)
			return
		}

		switch {
		case st == ContainerMissing:
			// DB row without a container: recreate it (bind-mounted data survives).
			log.Printf("reconcile: server %s: db=%s container=missing -> reprovision", id, b.State.DBString())
			if err := reprov.Reprovision(ctx, id); err != nil {
				log.Printf("reconcile: server %s: reprovision: %v", id, err)
				return // state unchanged; retried next tick
			}
			if b.State != StateHibernated {
				c.store.SetState(id, StateHibernated)
			}

		case b.State == StateRunning && st == ContainerRunning,
			b.State == StateHibernated && st == ContainerStopped,
			b.State == StateStartFailed && st == ContainerStopped:
			// consistent — nothing to do (start_failed+stopped is the expected
			// post-latch state; do not force it back to hibernated)

		case b.State == StateHibernated && st == ContainerRunning:
			// Rogue container: holds node resources outside capacity accounting
			// and billing — the honesty invariant requires stopping it.
			log.Printf("reconcile: server %s: db=hibernated container=running -> stop rogue container", id)
			if err := c.eng.Stop(ctx, b.Container); err != nil {
				log.Printf("reconcile: server %s: stop rogue: %v", id, err)
			}

		default:
			// Stuck transient state (starting/stopping) or running with a dead
			// container: force back to hibernated, stopping the container if alive.
			// Policy (ADR-0016): never promote to running — an unattended running
			// server is never registered with the idle monitor and would bill forever.
			log.Printf("reconcile: server %s: db=%s container=%s -> hibernated", id, b.State.DBString(), st)
			// A server the store calls RUNNING whose container is gone did not
			// stop on request — it crashed (OOM-kill, plugin abort, host reboot).
			// Report it once, with the evidence, before the state is repaired.
			if b.State == StateRunning && st == ContainerStopped && c.cfg.OnCrashDetected != nil {
				// st is a snapshot taken above; the container could come back to
				// life before Wait is called (e.g. an operator runs `docker start`
				// while diagnosing the crash), which would otherwise block Wait
				// until it next stops. Bound it with its own timeout, independent
				// of ctx (production threads context.Background() here with no
				// deadline) — this call runs inside the non-reentrant per-server
				// lock, so blocking here wedges reconciliation for every server on
				// the node and any later wake-on-join/Start for this one.
				wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				code, err := c.eng.Wait(wctx, b.Container)
				cancel()
				if err != nil {
					log.Printf("reconcile: server %s: crash wait: %v (reporting unknown exit code)", id, err)
					code = -1 // unknown — never block the lock or the reconcile loop on this
				}
				// Same reasoning as the Wait call above: bound this independently
				// of ctx (production threads context.Background() with no
				// deadline). dockerEngine.Logs has no ctx.Done() arm — it calls
				// ContainerLogs then stdcopy.StdCopy to EOF — so a wedged dockerd
				// would otherwise block it forever while holding the non-reentrant
				// per-server lock, stalling reconciliation for every server on the
				// node. An empty tail on timeout is honest.
				lctx, lcancel := context.WithTimeout(ctx, 5*time.Second)
				tail, err := c.eng.Logs(lctx, b.Container, 30)
				lcancel()
				if err != nil {
					log.Printf("reconcile: server %s: crash logs: %v", id, err)
				}
				c.cfg.OnCrashDetected(id, code, tail)
			}
			if st == ContainerRunning {
				if err := c.eng.Stop(ctx, b.Container); err != nil {
					log.Printf("reconcile: server %s: stop: %v", id, err)
					return // container may still be running; retried next tick
				}
			}
			c.store.SetState(id, StateHibernated)
		}
	}
}
