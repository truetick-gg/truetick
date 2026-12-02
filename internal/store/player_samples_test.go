package store

import (
	"context"
	"testing"
	"time"
)

// TestPlayerSamplesPeakAndPrune verifies InsertPlayerSample + PeakPlayersSince:
// peak is the MAX over the window, and an unknown server_id yields an honest
// 0 (not an error) — no data is not a lie.
func TestPlayerSamplesPeakAndPrune(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	const id = "srv-peak-1"

	for _, n := range []int32{2, 7, 4} {
		if err := s.InsertPlayerSample(ctx, id, n); err != nil {
			t.Fatalf("insert %d: %v", n, err)
		}
	}

	peak, err := s.PeakPlayersSince(ctx, id, time.Now().Add(-24*time.Hour))
	if err != nil || peak != 7 {
		t.Fatalf("peak = %d, err = %v; want 7", peak, err)
	}

	empty, err := s.PeakPlayersSince(ctx, "nobody", time.Now().Add(-24*time.Hour))
	if err != nil || empty != 0 {
		t.Fatalf("empty peak = %d, err = %v; want 0", empty, err)
	}
}

// TestPrunePlayerSamplesDeletesStaleOnly verifies PrunePlayerSamples actually
// deletes rows past the retention window and leaves fresher ones intact (a
// sign inversion in the WHERE clause would pass a naive "no error" check but
// nuke live data or prune nothing).
func TestPrunePlayerSamplesDeletesStaleOnly(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	const id = "srv-prune-1"

	if err := s.InsertPlayerSample(ctx, id, 3); err != nil {
		t.Fatalf("insert fresh: %v", err)
	}
	if err := s.InsertPlayerSample(ctx, id, 9); err != nil {
		t.Fatalf("insert stale: %v", err)
	}
	// Backdate the "9" row past an 8-day retention window.
	if _, err := s.pool.Exec(ctx,
		"UPDATE server_player_samples SET sampled_at = now() - interval '9 days' WHERE server_id = $1 AND players = 9",
		id); err != nil {
		t.Fatalf("backdate: %v", err)
	}

	if err := s.PrunePlayerSamples(ctx, 8); err != nil {
		t.Fatalf("prune: %v", err)
	}

	peak, err := s.PeakPlayersSince(ctx, id, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("peak after prune: %v", err)
	}
	if peak != 3 {
		t.Fatalf("prune removed the wrong row(s): peak = %d, want 3 (stale sample of 9 should be gone)", peak)
	}
}

// TestServerEventsWindowedQueries verifies ListServerEventsSince (ascending,
// window-filtered) and LastEventBefore (most recent row strictly before a
// cutoff, found=false when there is no prior history) — the two reads the
// public-status uptime-% derivation needs.
func TestServerEventsWindowedQueries(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	const id = "srv-window-1"
	now := time.Now()

	if err := s.RecordServerEvent(ctx, ServerEvent{ID: "evt-old", ServerID: id, AccountID: "acc1", Kind: "state.running"}); err != nil {
		t.Fatalf("record old: %v", err)
	}
	if err := s.RecordServerEvent(ctx, ServerEvent{ID: "evt-mid", ServerID: id, AccountID: "acc1", Kind: "state.hibernated"}); err != nil {
		t.Fatalf("record mid: %v", err)
	}
	if err := s.RecordServerEvent(ctx, ServerEvent{ID: "evt-new", ServerID: id, AccountID: "acc1", Kind: "state.running"}); err != nil {
		t.Fatalf("record new: %v", err)
	}
	backdate := func(evID string, ago time.Duration) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, "UPDATE server_events SET created_at = $1 WHERE id = $2", now.Add(-ago), evID); err != nil {
			t.Fatalf("backdate %s: %v", evID, err)
		}
	}
	backdate("evt-old", 3*time.Hour)
	backdate("evt-mid", 2*time.Hour)
	backdate("evt-new", 1*time.Hour)

	// Narrow window: only evt-new (1h ago) falls at/after a 90m-ago cutoff.
	since := now.Add(-90 * time.Minute)
	evs, err := s.ListServerEventsSince(ctx, id, since)
	if err != nil {
		t.Fatalf("list since (narrow): %v", err)
	}
	if len(evs) != 1 || evs[0].ID != "evt-new" {
		t.Fatalf("list since (narrow) = %+v; want just evt-new", evs)
	}

	// Wide window: all three, ascending (old, mid, new).
	evsAll, err := s.ListServerEventsSince(ctx, id, now.Add(-4*time.Hour))
	if err != nil {
		t.Fatalf("list since (wide): %v", err)
	}
	if len(evsAll) != 3 || evsAll[0].ID != "evt-old" || evsAll[1].ID != "evt-mid" || evsAll[2].ID != "evt-new" {
		t.Fatalf("list since (wide) order = %+v; want [evt-old evt-mid evt-new]", evsAll)
	}

	// LastEventBefore(since) is the most recent row strictly before the
	// narrow cutoff: evt-mid (2h ago), not evt-old or evt-new.
	last, found, err := s.LastEventBefore(ctx, id, since)
	if err != nil || !found || last.ID != "evt-mid" {
		t.Fatalf("last before = %+v, found = %v, err = %v; want evt-mid, true", last, found, err)
	}

	// Nothing before the earliest event -> found=false (caller falls back to
	// current server state, not a fabricated one).
	if _, found, err := s.LastEventBefore(ctx, id, now.Add(-4*time.Hour)); err != nil || found {
		t.Fatalf("want found=false for no prior history, got found=%v err=%v", found, err)
	}
}
