package serverstats

import (
	"context"
	"log"
	"time"

	"mchost/internal/store"
)

// SeriesReader is the read side aggregateMinute needs: one server's recent
// sample history. Satisfied structurally by *api.CompositeMetrics, which
// already merges the local collector's ring with the push-cache fed by
// agent-node ReportStats, so a server on a remote node gets minute buckets
// here through the very same code path as a local one — PROVIDED the cluster
// wire actually carries what aggregateMinute needs on each Sample. It did
// not, in full, until the Task 7 review: TickCount/TickCountLive/PlayersLive
// were missing from cluster.StatsSample, so every remote-node sample arrived
// with TickCountLive stuck at its proto3 zero (false) forever, and
// aggregateMinute could never write a counter-based bucket for any server
// off the control node — most of the fleet. See cluster.proto's StatsSample
// and controlserver.go's ReportStats for the fix.
type SeriesReader interface {
	Series(id string) []Sample
}

// TickMinuteWriter is the write side (implemented by *store.Store).
type TickMinuteWriter interface {
	UpsertTickMinute(ctx context.Context, m store.TickMinute) error
	PruneTickMinutes(ctx context.Context, days int32) error
}

// BucketWriter folds each running server's live sample history into
// one-minute buckets and persists them. Control-node only: it needs a store
// handle, which agent/edge nodes don't have — same reason Sampler
// (sampler.go) is control-node only.
type BucketWriter struct {
	running func() []ServerAddr
	series  SeriesReader
	store   TickMinuteWriter
}

// NewBucketWriter builds a BucketWriter. running lists the servers to
// consider each pass, series resolves each server's sample history (the
// merged local+push-cache reader), w persists the aggregated rows.
func NewBucketWriter(running func() []ServerAddr, series SeriesReader, w TickMinuteWriter) *BucketWriter {
	return &BucketWriter{running: running, series: series, store: w}
}

// writeOnce aggregates and persists the one CLOSED minute [minute, minute+1m)
// for every currently-running server. A server whose window produced no
// bucket (asleep, no live tick data, or a single reading — see
// aggregateMinute) writes NO row at all: the resulting gap in the chart is
// the honest rendering of "nothing to say about this minute", never a
// fabricated zero that would read as a stall. One server's write failure is
// logged and does not stop the others from being written.
func (b *BucketWriter) writeOnce(ctx context.Context, minute time.Time) {
	for _, sv := range b.running() {
		bucket, ok := aggregateMinute(b.series.Series(sv.ID), minute)
		if !ok {
			continue
		}
		bucket.ServerID = sv.ID
		if err := b.store.UpsertTickMinute(ctx, bucket); err != nil {
			log.Printf("buckets: upsert %s: %v", sv.ID, err)
		}
	}
}

// maxCatchUpMinutes bounds how many missed closed minutes one tick will
// backfill (honest-tick-metrics Task 10 round 4 review). time.Ticker's
// channel buffers only one pending tick — a receive delayed more than two
// minutes silently drops any ticks in between — and writeOnce itself walks
// every running server sequentially against the store, so a slow pass (many
// servers, a slow store) can push the next tick past more than one minute
// boundary either way. Without catching up, a dropped/delayed tick
// permanently loses that minute for EVERY running server at once — on the
// 24h chart that reads exactly like a real sleep, and nothing ever fixes it
// after the fact (Series' ring buffer only keeps recent samples). Upserting
// a minute that already has a row is a harmless no-op, so re-processing on
// catch-up is always safe; the cap only bounds the cost of a pathological
// stall (a long GC pause, a suspended process) — a catch-up window wider
// than the sample ring would just find nothing to aggregate anyway.
const maxCatchUpMinutes = 5

// catchUp writes every closed minute strictly after lastWritten up to the
// one that most recently closed as of now, capped at maxCatchUpMinutes, and
// returns the new lastWritten (always the latest closed minute — even when
// the cap meant some older missed minutes were skipped, since retrying them
// forever on every subsequent tick would only compound a real, ongoing
// stall rather than recover from a transient one). now is a parameter
// rather than time.Now() called inline, matching this package's existing
// injectable-clock convention (see HeadlineTPS in rate.go) so the catch-up
// window is deterministically testable.
func (b *BucketWriter) catchUp(ctx context.Context, lastWritten, now time.Time) time.Time {
	closed := now.Add(-time.Minute).Truncate(time.Minute)
	earliest := closed.Add(-time.Duration(maxCatchUpMinutes-1) * time.Minute)
	start := lastWritten.Add(time.Minute)
	if start.Before(earliest) {
		start = earliest
	}
	for m := start; !m.After(closed); m = m.Add(time.Minute) {
		b.writeOnce(ctx, m)
	}
	return closed
}

// Run aggregates one minute bucket per server every minute, and prunes rows
// older than retentionDays once a day, until ctx is cancelled.
//
// Each tick aggregates the CLOSED minute(s) up through now.Add(-time.Minute).
// Truncate(time.Minute) via catchUp — never the one still in progress:
// aggregating the current, still-open minute would mean every bucket is
// built from whatever fraction of it has elapsed so far, permanently
// understating its own sample count (and, for a minute that just started,
// producing a bucket from a single reading that then never gets completed).
//
// The FIRST tick is aligned to the wall-clock minute boundary rather than
// firing time.Minute after whichever moment Run happened to be called
// (honest-tick-metrics Task 10 round 4 review): an unaligned ticker's phase
// is fixed for the process's entire life at whatever second it started on,
// so the freshest row a chart can ever see is up to a FULL extra minute
// stale for roughly half of all process restarts (deterministically, not
// randomly, per process) — see web/lib/tick-buckets.ts's gapsOf for the
// consumer side of the 60-120s staleness contract this alignment provides.
// The prune runs ONCE AT STARTUP as well as on its 24h ticker. A ticker alone
// means the prune only ever happens in a process that has been alive for a
// full day: a control plane that restarts more often than that — a deploy
// cadence this project routinely hits — would never reach the first tick, and
// server_tick_minutes would grow without bound while the code claiming a
// 30-day retention looked correct. The startup prune is what makes the
// retention a property of the data rather than of process uptime.
func (b *BucketWriter) Run(ctx context.Context, retentionDays int32) {
	b.prune(ctx, retentionDays)
	firstFire := time.Now().Truncate(time.Minute).Add(time.Minute)
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Until(firstFire)):
	}
	mt := time.NewTicker(time.Minute) // phase-aligned from here on
	pt := time.NewTicker(24 * time.Hour)
	defer mt.Stop()
	defer pt.Stop()
	// Seeded two minutes back because the FIRST TICKER FIRE is at firstFire+1m,
	// not at firstFire — the alignment wait above consumes the boundary itself.
	// At that fire catchUp's closed minute is firstFire and start is
	// lastWritten+1m = firstFire-1m, so it writes TWO buckets: [firstFire,
	// firstFire+1m), which is the tick's OWN closed minute — the same one every
	// subsequent tick writes — plus one BACKFILLED minute, [firstFire-1m,
	// firstFire), which is the minute that closed as the alignment wait ended.
	// Only the backfilled one is extra, and it is deliberate: it is genuinely
	// closed, and UpsertTickMinute is idempotent. On a warm restart its samples
	// are still in the ring; on a COLD start that minute predates the process
	// entirely, aggregateMinute finds nothing and returns ok=false, and
	// writeOnce skips it without writing — harmless either way. (The comment
	// here used to say "so the first tick writes exactly one", which was simply
	// wrong about its own arithmetic.)
	lastWritten := firstFire.Add(-2 * time.Minute)
	for {
		select {
		case <-ctx.Done():
			return
		case <-mt.C:
			lastWritten = b.catchUp(ctx, lastWritten, time.Now())
		case <-pt.C:
			b.prune(ctx, retentionDays)
		}
	}
}

// prune drops rows past the retention window, logging rather than failing —
// a prune that errors must not take the minute aggregator down with it.
func (b *BucketWriter) prune(ctx context.Context, retentionDays int32) {
	if err := b.store.PruneTickMinutes(ctx, retentionDays); err != nil {
		log.Printf("buckets: prune: %v", err)
	}
}

// aggregateMinute folds every sample stamped inside [minute, minute+1m) into
// one bucket. Two rules here are honesty rules, not style:
//
//   - TPS is counted off the world tick counter across the window
//     (last − first, divided by the seconds actually between them), NOT
//     averaged from the per-poll ratios. A mean of ratios is not a ratio, and
//     it drifts the moment polls are unevenly spaced. Cores that report their
//     own TPS have no counter to subtract, so those buckets take the mean of
//     what the core said — the only number that exists for them.
//   - `samples` records how many polls the bucket rests on. A minute
//     represented by two polls is a weaker claim than one represented by
//     twelve, and the consumer must be able to see the difference.
//   - p95 is the MAXIMUM of the 5-second p95s, never their mean. Averaging
//     percentiles produces a number that is not a percentile of anything; the
//     worst window in the minute is a real value with a plain meaning.
func aggregateMinute(samples []Sample, minute time.Time) (store.TickMinute, bool) {
	end := minute.Add(time.Minute)
	out := store.TickMinute{Minute: minute}
	var (
		msptSum, coreTPSSum, worstP95 float64
		n, coreN                      int
		counterSamples                []*Sample // in-window TickCountLive readings, chronological
		playersConfirmed              bool      // any in-window sample where `list` actually answered with players > 0
	)
	for i := range samples {
		s := &samples[i]
		if s.At.Before(minute) || !s.At.Before(end) || !s.TickLive {
			continue
		}
		n++
		msptSum += s.MSPT
		if s.MSPTp95 > worstP95 {
			worstP95 = s.MSPTp95
		}
		if s.TickStatus == "lagging" {
			out.Lagging = true
		}
		// Gate the stored count on PlayersLive, like every other consumer of
		// this field (ADR-0048). s.Players is a plain int with no absence
		// value, so an ungated assignment lets any poll where `list` didn't
		// answer overwrite a real count with its zero — and because the last
		// in-window sample wins, one unanswered `list` at the end of a busy
		// minute is enough to persist "0 players" for a minute twelve people
		// were playing. That row is read back on the 24h chart forever.
		if s.PlayersLive {
			out.Players = int32(s.Players)
			if s.Players > 0 {
				playersConfirmed = true
			}
		}

		switch {
		case s.TickCountLive:
			counterSamples = append(counterSamples, s)
		case s.TPSSource == TPSSourceCore:
			coreTPSSum += s.TPS
			coreN++
		}
	}
	if n == 0 {
		return store.TickMinute{}, false
	}

	switch {
	case len(counterSamples) >= 2:
		// Same rule as rateTracker.Observe's own delta==0 branch (rate.go),
		// AND the same paused-step exclusion as HeadlineTPS — both shared via
		// counterRate (rate.go) so this bucket and the headline tile cannot
		// diverge on either: an unmoving counter over the whole minute is only
		// worth a real tps=0.0 row when someone was confirmed online for at
		// least part of it (honestZeroDelta), and a minute in which the world
		// was parked for any stretch — before its first player joined, after
		// its last one left, or between the two — must be measured over the
		// steps it provably ticked through, not diluted by dividing real ticks
		// by parked seconds (activeTicking). That number gets read back on the
		// 24h chart, so an uncorrected dilution here is a PERMANENT false dip
		// around every play session's edges, not just a transient tile.
		tps, _, ok := counterRate(counterSamples, playersConfirmed, minute)
		if !ok {
			return store.TickMinute{}, false
		}
		out.TPS = tps
	case coreN > 0:
		out.TPS = coreTPSSum / float64(coreN)
	default:
		// One counter reading spans no window; a rate cannot be stated from it.
		return store.TickMinute{}, false
	}

	out.Samples = int32(n)
	out.MSPTMean = msptSum / float64(n)
	if worstP95 > 0 {
		p := worstP95
		out.MSPTp95 = &p
	}
	return out, true
}
