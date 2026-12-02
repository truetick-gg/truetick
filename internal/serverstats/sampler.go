package serverstats

import (
	"context"
	"log"
	"time"
)

// SampleWriter persists player-count samples (implemented by the store).
type SampleWriter interface {
	InsertPlayerSample(ctx context.Context, serverID string, players int32) error
	PrunePlayerSamples(ctx context.Context, days int32) error
}

// LatestReader reads the most recent live sample for a server (the Collector).
type LatestReader interface {
	Latest(id string) (Sample, bool)
}

// Sampler persists periodic player-count snapshots for peak-players tracking
// (public-status Phase 1b). Control-node only: it needs a store handle, which
// agent/edge nodes don't have.
type Sampler struct {
	running func() []ServerAddr
	metrics LatestReader
	store   SampleWriter
}

// NewSampler builds a Sampler. running lists the servers to consider each
// pass, metrics resolves each server's live sample, store persists the rows.
func NewSampler(running func() []ServerAddr, metrics LatestReader, store SampleWriter) *Sampler {
	return &Sampler{running: running, metrics: metrics, store: store}
}

// sampleOnce persists the current player count for every server that has a
// live, tick-real sample. Sleeping/stale servers are skipped (Latest returns
// ok=false past the staleness gate) — peak-players ignores them anyway, and
// it saves rows. TickLive is also required: Latest gates only on staleness,
// not on whether RCON tick stats were actually read this pass. Cores without
// tick stats (Vanilla/Fabric) and transient RCON blips leave Players at its
// zero value while Docker resource stats keep the sample fresh — writing
// that would persist a fabricated Players=0 and permanently poison
// peak_players_24h/7d on the public status badge with a false "0" instead of
// the honest no-data state.
func (s *Sampler) sampleOnce(ctx context.Context) {
	for _, sv := range s.running() {
		if smp, ok := s.metrics.Latest(sv.ID); ok && smp.TickLive {
			if err := s.store.InsertPlayerSample(ctx, sv.ID, int32(smp.Players)); err != nil {
				log.Printf("sampler: insert %s: %v", sv.ID, err)
			}
		}
	}
}

// Run samples every sampleEvery and prunes rows older than retentionDays every
// pruneEvery, until ctx is cancelled.
func (s *Sampler) Run(ctx context.Context, sampleEvery, pruneEvery time.Duration, retentionDays int32) {
	st := time.NewTicker(sampleEvery)
	pt := time.NewTicker(pruneEvery)
	defer st.Stop()
	defer pt.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-st.C:
			s.sampleOnce(ctx)
		case <-pt.C:
			if err := s.store.PrunePlayerSamples(ctx, retentionDays); err != nil {
				log.Printf("sampler: prune: %v", err)
			}
		}
	}
}
