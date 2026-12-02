package main

import (
	"context"
	"time"
)

// freeReapFirstPassDelay is how long after process start the first free-reap
// sweep (api.Service.ReapUnusedFreeServers) runs; after it, one runs every
// freeReapEvery. The sweep used to run on a bare 24-hour ticker with no pass
// at startup, and every deploy recreates this process, so each deploy pushed
// the next sweep a full day out. Not zero, for backupFirstPassDelay's
// reasons: a reap takes its backup through the router, which knows the agent
// nodes only once main() has run nodeReg.Reconcile, and a crash-looping
// process should not start reaps it may not live to finish.
const freeReapFirstPassDelay = backupFirstPassDelay

// freeReapEvery is the free-reap sweep's cadence after its first pass. Idle
// time is counted in days, so once a day is enough.
const freeReapEvery = 24 * time.Hour

// runFreeReapSweep runs pass when start fires (in prod, freeReapFirstPassDelay
// after process start) and then once per tick, until ctx is done.
func runFreeReapSweep(ctx context.Context, start, ticks <-chan time.Time, pass func(context.Context)) {
	select {
	case <-ctx.Done():
		return
	case <-start:
		pass(ctx)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			pass(ctx)
		}
	}
}
