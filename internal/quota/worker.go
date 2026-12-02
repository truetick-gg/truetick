package quota

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// ServerView is the minimal record the sweep needs. RamMB and OverrideMB feed the
// per-server effective-cap resolution (per-server-disk-quota).
type ServerView struct {
	ID            string
	AccountID     string // owner account; only needed for the forensic quota.stop event
	State         string // "running" etc.
	QuotaExceeded bool
	RamMB         int   // for the per-tier cap lookup
	OverrideMB    int64 // admin override (MB); 0 = use per-tier/global default
}

// Store is the persistence the sweep depends on. SetQuotaExceeded and
// SetServerDiskUsage are expected to be write-through (cache + store) so the
// start/bake gate and the panel display see updates without a staleness window.
type Store interface {
	ListServers(ctx context.Context) ([]ServerView, error)
	SetQuotaExceeded(ctx context.Context, id string, exceeded bool) error
	SetServerDiskUsage(ctx context.Context, id string, mb int64) error
}

// Hibernator stops a server. It must stop it ON THE NODE THAT RUNS IT (in prod:
// cluster.Router.Hibernate), for the same reason dirSize must measure there: the
// control node's own lifecycle controller only reaches its own Docker daemon,
// and for a server on an agent node its stop fails (the container is not there)
// while the server keeps running.
type Hibernator interface {
	Hibernate(ctx context.Context, id string) error
}

// Worker enforces a per-server /data size cap that scales with the server's RAM
// tier (or an admin override): it measures running and already-flagged servers,
// records their usage for the panel, hibernates+flags any over their effective
// cap, stops again any flagged server it still finds running over its cap (a
// stop that did not take), and clears the flag for a flagged server that has
// shrunk back under. nil dirSize, or globalDefault<=0 with no tiers, disables
// the sweep.
type Worker struct {
	store Store
	hib   Hibernator
	// dirSize measures the server's data dir ON THE NODE THAT OWNS IT (in prod:
	// cluster.Router.DirSizeMB). exists=false means "that node holds no data dir
	// for this server" — NOT a zero-byte server — and, like an error, yields no
	// measurement at all. Measuring the control node's own filesystem here was
	// the 2026-07-26 bug (see tick).
	dirSize       func(ctx context.Context, serverID string) (mb int64, exists bool, err error)
	diskTiers     lifecycle.DiskTiers
	globalDefault int64
	interval      time.Duration
	onTick        func() // dead-man-switch hook fired at end of a successful sweep (ADR-0030)

	// Events, when non-nil, receives a forensic quota.stop event on each trip
	// (Task 3, admin forensics). nil (the default) disables recording — the
	// agent-side worker (if any) never has a store to record into.
	Events interface {
		RecordServerEvent(ctx context.Context, e store.ServerEvent) error
	}
}

// SetOnTick wires a dead-man-switch hook fired at the end of each SUCCESSFUL
// sweep (ADR-0030). A disabled or aborted sweep does not fire it. nil = off.
func (w *Worker) SetOnTick(fn func()) { w.onTick = fn }

func New(store Store, hib Hibernator, dirSize func(context.Context, string) (int64, bool, error), diskTiers lifecycle.DiskTiers, globalDefault int64, interval time.Duration) *Worker {
	return &Worker{store: store, hib: hib, dirSize: dirSize, diskTiers: diskTiers.Sorted(), globalDefault: globalDefault, interval: interval}
}

// capFor resolves the effective disk cap (MB) for one server: an admin override
// wins; otherwise the per-tier value (round-up), falling back to globalDefault.
func (w *Worker) capFor(s ServerView) int64 {
	if s.OverrideMB > 0 {
		return s.OverrideMB
	}
	return w.diskTiers.DiskForRAM(s.RamMB, w.globalDefault)
}

func (w *Worker) tick(ctx context.Context) {
	if w.dirSize == nil || (w.globalDefault <= 0 && len(w.diskTiers) == 0) {
		return
	}
	servers, err := w.store.ListServers(ctx)
	if err != nil {
		log.Printf("quota: list: %v", err)
		return
	}
	for _, s := range servers {
		// Measure only what can change/recover: running servers (may grow) and
		// already-flagged ones (may have been cleaned up). Hibernated-unflagged
		// servers don't grow — skip the expensive walk.
		if s.State != "running" && !s.QuotaExceeded {
			continue
		}
		effCap := w.capFor(s)
		if effCap <= 0 { // no enforceable cap for this server (e.g. global off, no tier)
			continue
		}
		mb, exists, err := w.dirSize(ctx, s.ID)
		if err != nil {
			log.Printf("quota: size %s: %v", s.ID, err)
			continue
		}
		if !exists {
			// The owning node reports no data dir for this server: a container
			// mid-provision, a server just deleted there, or a node/registry
			// disagreement. Whatever the cause, we measured nothing — so record
			// nothing and enforce nothing. Persisting the accompanying 0 was the
			// 2026-07-26 bug: the sweep asked the CONTROL node's filesystem
			// about every server, and the 17 of 23 living on agent nodes each
			// got a fabricated "0 MB" written through to the panel (honesty
			// invariant) while their quota silently stopped being enforced
			// (0 is never over cap).
			log.Printf("quota: server %s has no data dir on its owning node — no measurement recorded", s.ID)
			continue
		}
		_ = w.store.SetServerDiskUsage(ctx, s.ID, mb) // write-through for the panel display
		over := mb > effCap
		switch {
		case over && !s.QuotaExceeded:
			// Flag first: the start gate refuses a flagged server, so nothing can
			// wake it back up between the stop and the next sweep.
			if err := w.store.SetQuotaExceeded(ctx, s.ID, true); err != nil {
				log.Printf("quota: flag %s: %v", s.ID, err)
			}
			detail := fmt.Sprintf("usage %d MB > quota %d MB", mb, effCap)
			if err := w.hib.Hibernate(ctx, s.ID); stopUnconfirmed(err) {
				// The call gave up waiting; the node may still be stopping the
				// server. The case below stops it again next sweep if not.
				log.Printf("quota: server %s over cap (%d > %d MB) — flagged, stop not confirmed (the call timed out; the node may still be stopping it, the next sweep stops it again if it runs): %v", s.ID, mb, effCap, err)
				detail += "; stop not confirmed: " + err.Error()
			} else if err != nil {
				// Not swallowed: the flag is set but the server is still running.
				// The case below retries the stop on every sweep until it takes.
				log.Printf("quota: server %s over cap (%d > %d MB) — flagged, stop FAILED (retried every sweep): %v", s.ID, mb, effCap, err)
				detail += "; stop failed: " + err.Error()
			} else {
				log.Printf("quota: server %s over cap (%d > %d MB) — flagged + stopped", s.ID, mb, effCap)
			}
			w.recordStop(ctx, s, detail)
		case over && s.QuotaExceeded && s.State == "running":
			// Flagged yet running: the start gate refuses a flagged server, so this
			// is a stop that never took — before the retry, one failed stop (moss-smp,
			// eu-4, 2026-09-13: the control node asked its OWN Docker about an
			// agent-node container) left the server writing to a shared disk for
			// 22 hours while the panel said "Server stopped".
			if err := w.hib.Hibernate(ctx, s.ID); stopUnconfirmed(err) {
				log.Printf("quota: server %s still running over cap (%d > %d MB) while flagged — stop retry not confirmed (the call timed out; the node may still be stopping it): %v", s.ID, mb, effCap, err)
			} else if err != nil {
				log.Printf("quota: server %s still running over cap (%d > %d MB) while flagged — stop retry failed: %v", s.ID, mb, effCap, err)
			} else {
				log.Printf("quota: server %s still running over cap (%d > %d MB) while flagged — stopped on retry", s.ID, mb, effCap)
				// The trip's event says the stop failed. Record when it took: that
				// is when enforcement began. The next sweep finds the server
				// stopped, so a stop records this once; a retry that fails again
				// records nothing, or the timeline would repeat every sweep.
				w.recordStop(ctx, s, fmt.Sprintf("usage %d MB > quota %d MB; stopped on retry", mb, effCap))
			}
		case !over && s.QuotaExceeded:
			if err := w.store.SetQuotaExceeded(ctx, s.ID, false); err != nil {
				log.Printf("quota: clear flag %s: %v", s.ID, err)
			} else {
				log.Printf("quota: server %s back under cap (%d MB) — flag cleared", s.ID, mb)
			}
		}
	}
	// Dead-man-switch: the sweep ran to completion — signal liveness (ADR-0030).
	if w.onTick != nil {
		w.onTick()
	}
}

// stopUnconfirmed reports whether a stop's error means only that the call gave
// up waiting. A stop on an agent node can outlast the control node's budget
// for the call (hibernateCallTimeout, 2 min, cluster remoteNode.HibernateID):
// PreStop plus a 30 s SIGTERM grace, bounded agent-side at 90 s. The agent finishes such a stop on its own budget
// (clustersvc NodeServer.Hibernate, final review 2026-09-23), so the timeout
// is neither a confirmed stop nor a failed one; the next sweep sees which.
func stopUnconfirmed(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded
}

// recordStop records a forensic quota.stop event for s on the admin timeline
// (nil Events = off). A failure to record is logged, never fatal to the sweep.
func (w *Worker) recordStop(ctx context.Context, s ServerView, detail string) {
	if w.Events == nil {
		return
	}
	if err := w.Events.RecordServerEvent(ctx, store.ServerEvent{
		ServerID: s.ID, AccountID: s.AccountID, Kind: "quota.stop",
		Detail: detail,
	}); err != nil {
		log.Printf("forensic event quota.stop %s: %v", s.ID, err)
	}
}

func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	w.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick(ctx)
		}
	}
}
