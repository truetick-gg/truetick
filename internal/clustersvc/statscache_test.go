package clustersvc_test

import (
	"testing"
	"time"

	"mchost/internal/clustersvc"
	"mchost/internal/serverstats"
)

func TestStatsCachePutLatest(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Hour)
	c.Put("s1", serverstats.Sample{TPS: 19.5, At: time.Now()})
	got, ok := c.Latest("s1")
	if !ok || got.TPS != 19.5 {
		t.Fatalf("Latest = %+v,%v", got, ok)
	}
}

func TestStatsCacheStaleness(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Minute)
	c.Put("s1", serverstats.Sample{TPS: 20, At: time.Now().Add(-2 * time.Minute)})
	if _, ok := c.Latest("s1"); ok {
		t.Fatal("stale sample must be !ok")
	}
}

func TestStatsCacheSeriesRing(t *testing.T) {
	c := clustersvc.NewStatsCache(3, time.Hour)
	now := time.Now()
	for i := range 5 {
		c.Put("s1", serverstats.Sample{TPS: float64(i), At: now.Add(time.Duration(i) * time.Second)})
	}
	series := c.Series("s1")
	if len(series) != 3 {
		t.Fatalf("expected ring to hold 3 samples, got %d", len(series))
	}
	// Should be the last 3: TPS 2, 3, 4
	if series[0].TPS != 2 || series[1].TPS != 3 || series[2].TPS != 4 {
		t.Fatalf("unexpected ring contents: %+v", series)
	}
}

func TestStatsCacheSeriesEmpty(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Hour)
	s := c.Series("nope")
	if s != nil && len(s) != 0 {
		t.Fatalf("expected empty series for unknown id, got %+v", s)
	}
}

func TestStatsCacheLatestMissing(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Hour)
	_, ok := c.Latest("missing")
	if ok {
		t.Fatal("expected !ok for missing id")
	}
}

func TestStatsCacheMultipleServers(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Hour)
	now := time.Now()
	c.Put("s1", serverstats.Sample{TPS: 18.0, At: now})
	c.Put("s2", serverstats.Sample{TPS: 20.0, At: now})

	got1, ok1 := c.Latest("s1")
	got2, ok2 := c.Latest("s2")
	if !ok1 || got1.TPS != 18.0 {
		t.Fatalf("s1: got %+v,%v", got1, ok1)
	}
	if !ok2 || got2.TPS != 20.0 {
		t.Fatalf("s2: got %+v,%v", got2, ok2)
	}
}

// TestStatsCacheDelete verifies that Delete removes the entry from both latest
// and series, and that a subsequent Latest returns (_, false) with an empty
// series — matching the contract required for safe create/delete churn cleanup.
func TestStatsCacheDelete(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Hour)
	now := time.Now()
	c.Put("s1", serverstats.Sample{TPS: 19.5, At: now})

	// Sanity: entry is present before delete.
	if _, ok := c.Latest("s1"); !ok {
		t.Fatal("expected sample to be present before Delete")
	}

	c.Delete("s1")

	if _, ok := c.Latest("s1"); ok {
		t.Fatal("Latest must return !ok after Delete")
	}
	if s := c.Series("s1"); len(s) != 0 {
		t.Fatalf("Series must be empty after Delete, got %d samples", len(s))
	}
}

// TestStatsCacheDeleteMissingNoOp verifies that Delete of a key that was never
// inserted is a safe no-op (must not panic).
func TestStatsCacheDeleteMissingNoOp(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Hour)
	// Should not panic.
	c.Delete("never-inserted")
}

// TestStatsCacheDeleteIsolated verifies that Delete("s1") leaves s2 intact so
// independent server entries don't cross-contaminate during churn.
func TestStatsCacheDeleteIsolated(t *testing.T) {
	c := clustersvc.NewStatsCache(60, time.Hour)
	now := time.Now()
	c.Put("s1", serverstats.Sample{TPS: 18.0, At: now})
	c.Put("s2", serverstats.Sample{TPS: 20.0, At: now})

	c.Delete("s1")

	if _, ok := c.Latest("s1"); ok {
		t.Fatal("s1 must be gone after Delete")
	}
	got2, ok2 := c.Latest("s2")
	if !ok2 || got2.TPS != 20.0 {
		t.Fatalf("s2 must be unaffected; got %+v,%v", got2, ok2)
	}
}
