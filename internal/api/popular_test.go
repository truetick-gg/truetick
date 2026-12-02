package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakePopular struct {
	calls int
	ids   []string
	err   error

	// deadline/hadDDL capture whatever the caller's context carried when the
	// query ran, so a test can assert Set bounds it itself instead of trusting
	// the caller's context to have a deadline at all.
	deadline time.Time
	hadDDL   bool
}

func (f *fakePopular) PopularModProjects(ctx context.Context, _ int64) ([]string, error) {
	f.calls++
	f.deadline, f.hadDDL = ctx.Deadline()
	return f.ids, f.err
}

func TestPopularModsCachesWithinTTL(t *testing.T) {
	ctx := context.Background()
	src := &fakePopular{ids: []string{"chunky"}}
	clock := time.Unix(1000, 0)
	p := newPopularMods(src, 5, time.Minute)
	p.now = func() time.Time { return clock }

	if got := p.Set(ctx); !got["chunky"] {
		t.Fatalf("first call: want chunky present, got %v", got)
	}
	if got := p.Set(ctx); !got["chunky"] {
		t.Fatalf("cached call: want chunky present, got %v", got)
	}
	if src.calls != 1 {
		t.Fatalf("within TTL: want 1 upstream call, got %d", src.calls)
	}

	clock = clock.Add(2 * time.Minute)
	src.ids = []string{"chunky", "grimac"}
	if got := p.Set(ctx); !got["grimac"] {
		t.Fatalf("after TTL: want refreshed set, got %v", got)
	}
	if src.calls != 2 {
		t.Fatalf("after TTL: want 2 upstream calls, got %d", src.calls)
	}
}

// A badge is decoration; a failure to compute it must never fail a search or
// silently invent membership. Both directions are asserted: a first-ever
// failure yields an empty (not nil) set, and a later failure keeps serving the
// last good answer rather than blanking every badge on one bad query.
func TestPopularModsFailsSoft(t *testing.T) {
	ctx := context.Background()
	src := &fakePopular{err: errors.New("db down")}
	clock := time.Unix(1000, 0)
	p := newPopularMods(src, 5, time.Minute)
	p.now = func() time.Time { return clock }

	got := p.Set(ctx)
	if got == nil {
		t.Fatal("first-ever failure: want empty non-nil map, got nil")
	}
	if len(got) != 0 {
		t.Fatalf("first-ever failure: want empty set, got %v", got)
	}

	src.err = nil
	src.ids = []string{"chunky"}
	clock = clock.Add(2 * time.Minute)
	if got := p.Set(ctx); !got["chunky"] {
		t.Fatalf("recovery: want chunky, got %v", got)
	}

	src.err = errors.New("db down again")
	clock = clock.Add(2 * time.Minute)
	if got := p.Set(ctx); !got["chunky"] {
		t.Fatalf("failure after a good fetch: want last good set kept, got %v", got)
	}
}

// A failed fetch must be cached like any other answer. Set holds its mutex
// across the whole store call, so without negative caching, every caller that
// queues up behind it during an outage re-issues the same query against a
// database that is already failing — a retry storm, not a degradation.
func TestPopularModsFailureNotRetriedWithinTTL(t *testing.T) {
	ctx := context.Background()
	src := &fakePopular{err: errors.New("db down")}
	clock := time.Unix(1000, 0)
	p := newPopularMods(src, 5, time.Minute)
	p.now = func() time.Time { return clock }

	if got := p.Set(ctx); len(got) != 0 {
		t.Fatalf("first failure: want empty set, got %v", got)
	}
	if src.calls != 1 {
		t.Fatalf("first failure: want 1 upstream call, got %d", src.calls)
	}

	// Still failing, well within the TTL: must not query again — the failure
	// itself was cached.
	clock = clock.Add(10 * time.Second)
	if got := p.Set(ctx); len(got) != 0 {
		t.Fatalf("within TTL after a failure: want the empty set kept, got %v", got)
	}
	if src.calls != 1 {
		t.Fatalf("within TTL after a failure: want 1 upstream call (negative-cached), got %d", src.calls)
	}

	// Past the TTL: the still-ongoing outage is retried, not assumed fixed.
	clock = clock.Add(time.Minute)
	p.Set(ctx)
	if src.calls != 2 {
		t.Fatalf("after TTL: want a second upstream call, got %d", src.calls)
	}
}

// The RPC context Set is handed is the caller's own: cp() in the panel aborts
// its fetch via AbortSignal.timeout, and grpc-gateway propagates that HTTP
// cancellation straight into the RPC context. One user navigating away must
// not be treated like a database outage and cached as a "failure" for a full
// TTL — the very next call, even inside the same TTL window, must still reach
// upstream.
func TestPopularModsCancellationNotNegativeCached(t *testing.T) {
	src := &fakePopular{err: context.Canceled}
	clock := time.Unix(1000, 0)
	p := newPopularMods(src, 5, time.Minute)
	p.now = func() time.Time { return clock }

	ctx, cancelCaller := context.WithCancel(context.Background())
	cancelCaller()

	got := p.Set(ctx)
	if len(got) != 0 {
		t.Fatalf("cancelled call: want empty set, got %v", got)
	}
	if src.calls != 1 {
		t.Fatalf("cancelled call: want 1 upstream call, got %d", src.calls)
	}

	// Still well within the TTL, but with a fresh, uncancelled context this
	// time. If the cancellation above had been negative-cached like a real
	// failure, this would return the stale empty set without touching the
	// store again.
	src.err = nil
	src.ids = []string{"chunky"}
	clock = clock.Add(10 * time.Second)
	if got := p.Set(context.Background()); !got["chunky"] {
		t.Fatalf("after cancellation, within TTL: want a fresh upstream query, got %v", got)
	}
	if src.calls != 2 {
		t.Fatalf("after cancellation, within TTL: want 2 upstream calls (not negative-cached), got %d", src.calls)
	}
}

// Set holds its own mutex across the store call (see popular.go's doc
// comment), so an unbounded query would stall every concurrent caller queued
// behind it — not just the one that hit the slow query. Set must not trust
// the caller's context alone for that bound.
//
// The deadline is measured against a timestamp taken AFTER Set returns, never
// before it (see the identical reasoning on TestAddServerModBoundsTheCompatCheck
// in mods_test.go): measuring from "before" gives the assertion zero margin by
// construction, since elapsed real time during the call inflates the observed
// budget above the constant it's supposed to bound.
func TestPopularModsBoundsTheQuery(t *testing.T) {
	ctx := context.Background()
	src := &fakePopular{ids: []string{"chunky"}}
	p := newPopularMods(src, 5, time.Minute)

	p.Set(ctx)
	after := time.Now()

	if !src.hadDDL {
		t.Fatal("query ran on a context with no deadline")
	}
	if budget := src.deadline.Sub(after); budget > popularSetTimeout {
		t.Fatalf("budget = %v, want <= %v", budget, popularSetTimeout)
	}
}
