package main

import "context"

// diagnosticRetentionDays is how long a lag diagnosis (server_diagnostics,
// migration 0071) is kept. Design doc §3 states retention as a requirement
// and leaves only this number open; §8 lists it as the open question this
// constant closes.
//
// 30 days, for two reasons that are not "copy the neighbour":
//
//   - It must not outlive the tick history it annotates. The diagnostics
//     card lives directly under TickHistoryPanel and its snapshots appear as
//     clickable markers on that chart, whose minute buckets are pruned at 30
//     days (buckets.Run(ctx, 30) in main.go). A diagnosis older than that is
//     a marker on a chart that can no longer show the dip it explains.
//   - It must not be much shorter either. The whole premise of the automatic
//     snapshot (§2) is that the typical complaint arrives AFTER the fact —
//     the owner writes in days later — so a window measured in days would
//     throw away the evidence in exactly the case the feature exists for.
//
// The row is heavier than a tick minute (two jsonb blobs), which is why §3
// says this retention is its own rather than inherited. Volume is not the
// binding constraint though: the write rate is capped by the cooldowns in
// §5, at most one row per server per 5 minutes and one AUTO row per node per
// 10 minutes (autoDiagCfg in main.go, manualDiagnosticCooldown in
// internal/api/diagnostics.go), against a tick-minute table taking 1440 rows
// per server per day unconditionally.
const diagnosticRetentionDays int32 = 30

// dailyPruner is the slice of *store.Store the daily retention sweep uses.
// Declared as an interface so dailyPrune is testable without a database:
// what needs a gate here is not the SQL (each Prune* has its own store test)
// but the CONDUCTING — store.PruneDiagnostics shipped with no caller at all,
// which no store-level test can detect.
type dailyPruner interface {
	DeleteOldNotifications(ctx context.Context, days int32) error
	DeleteExpiredLinkCodes(ctx context.Context) error
	PruneServerEvents(ctx context.Context, days int) (int64, error)
	PruneDiagnostics(ctx context.Context, days int32) error
}

// dailyPrune runs one pass of the retention sweep over every table that
// grows without a bound of its own. Best-effort by design: each failure is
// logged and the sweep continues, because the pass only runs every 24h and
// aborting on the first error would leave every later table unpruned for a
// full day over what is most plausibly a transient DB blip.
//
// logf is injected rather than calling log.Printf directly so a test can
// count failures without asserting on global log output.
func dailyPrune(ctx context.Context, p dailyPruner, logf func(string, ...any)) {
	if err := p.DeleteOldNotifications(ctx, 30); err != nil {
		logf("prune notifications: %v", err)
	}
	if err := p.DeleteExpiredLinkCodes(ctx); err != nil {
		logf("prune link codes: %v", err)
	}
	if n, err := p.PruneServerEvents(ctx, 90); err != nil {
		logf("prune server_events: %v", err)
	} else if n > 0 {
		logf("pruned %d server_events older than 90d", n)
	}
	if err := p.PruneDiagnostics(ctx, diagnosticRetentionDays); err != nil {
		logf("prune server_diagnostics: %v", err)
	}
}
