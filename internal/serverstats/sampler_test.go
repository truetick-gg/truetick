package serverstats

import (
	"context"
	"sync"
	"testing"
	"time"
)

type fakeWriter struct {
	mu   sync.Mutex
	rows map[string]int32
}

func (w *fakeWriter) InsertPlayerSample(_ context.Context, id string, players int32) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rows == nil {
		w.rows = map[string]int32{}
	}
	w.rows[id] = players
	return nil
}

func (w *fakeWriter) PrunePlayerSamples(context.Context, int32) error { return nil }

func TestSamplerWritesRunningOnly(t *testing.T) {
	col := New(func() []ServerAddr { return []ServerAddr{{ID: "up"}, {ID: "down"}} }, nil, 60, time.Minute)
	// inject latest samples: "up" live, "down" absent (sleeping)
	col.setLatestForTest("up", Sample{Players: 5, At: time.Now(), TickLive: true})
	w := &fakeWriter{}
	s := NewSampler(col.running, col, w)
	s.sampleOnce(context.Background()) // one pass, no goroutine
	if w.rows["up"] != 5 {
		t.Fatalf("up players = %d; want 5", w.rows["up"])
	}
	if _, ok := w.rows["down"]; ok {
		t.Fatalf("sleeping server should not be sampled")
	}
}

// TestSamplerSkipsFreshNonTickLive proves that a fresh (non-stale) sample
// with TickLive:false is NOT written. This is the Vanilla/Fabric-core and
// RCON-blip case: Latest() gates only on staleness (Docker resource stats
// keep the sample fresh), but Players is fabricated (0) when tick stats
// weren't actually read. Writing it would permanently poison
// peak_players_24h/7d on the public status badge with a false "0" instead
// of the honest no-data state.
func TestSamplerSkipsFreshNonTickLive(t *testing.T) {
	col := New(func() []ServerAddr { return []ServerAddr{{ID: "vanilla"}} }, nil, 60, time.Minute)
	col.setLatestForTest("vanilla", Sample{Players: 0, At: time.Now(), TickLive: false})
	w := &fakeWriter{}
	s := NewSampler(col.running, col, w)
	s.sampleOnce(context.Background())
	if _, ok := w.rows["vanilla"]; ok {
		t.Fatalf("fresh but non-tick-live sample should not be sampled, got players=%d", w.rows["vanilla"])
	}
}
