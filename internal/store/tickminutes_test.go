package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/store/sqlc"
)

// seedTickServer creates a bare server row to hang tick-minute buckets off
// of. server_tick_minutes.server_id has no FK (mirrors server_player_samples
// / server_events) — see TestTickMinutesSurviveServerDelete.
func seedTickServer(t *testing.T, s *Store, id string) string {
	t.Helper()
	ctx := context.Background()
	srv, err := s.CreateServer(ctx, Server{
		ID: id, Hostname: id + ".host", Container: "mc_" + id, Addr: "127.0.0.1:25601",
	})
	if err != nil {
		t.Fatalf("seed server %s: %v", id, err)
	}
	return srv.ID
}

// TestTickMinutesUpsertAndPrune covers the full round-trip the brief cares
// about: upsert is a real upsert (re-aggregating the same minute updates the
// row instead of growing a second one), a nil MSPTp95 survives the round-trip
// as nil (never fabricated as 0.0), and PruneTickMinutes only removes rows
// past the retention window.
func TestTickMinutesUpsertAndPrune(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	serverID := seedTickServer(t, s, "s1")

	p95 := 59.6
	m := TickMinute{
		ServerID: serverID, Minute: time.Now().UTC().Truncate(time.Minute),
		TPS: 17.55, MSPTMean: 54.3, MSPTp95: &p95, Players: 20, Lagging: true, Samples: 12,
	}
	if err := s.UpsertTickMinute(ctx, m); err != nil {
		t.Fatalf("insert: %v", err)
	}
	m.TPS, m.Samples = 18.1, 12 // a late sample re-aggregates the same minute
	if err := s.UpsertTickMinute(ctx, m); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	rows, err := s.ListTickMinutesSince(ctx, serverID, time.Now().Add(-time.Hour), 10_000)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %d, err = %v; want exactly 1 (upsert, not a second row)", len(rows), err)
	}
	if rows[0].TPS != 18.1 || rows[0].MSPTp95 == nil || *rows[0].MSPTp95 != 59.6 {
		t.Fatalf("round-trip lost data: %+v", rows[0])
	}

	// A core with no tail must round-trip as absent, never as 0.0.
	m.Minute = m.Minute.Add(-time.Minute)
	m.MSPTp95 = nil
	if err := s.UpsertTickMinute(ctx, m); err != nil {
		t.Fatalf("insert without tail: %v", err)
	}
	rows, err = s.ListTickMinutesSince(ctx, serverID, time.Now().Add(-time.Hour), 10_000)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, r := range rows {
		if r.Minute.Equal(m.Minute) {
			found = true
			if r.MSPTp95 != nil {
				t.Fatalf("absent p95 must stay NULL, not become 0, got %v", *r.MSPTp95)
			}
		}
	}
	if !found {
		t.Fatal("the no-tail minute did not round-trip at all")
	}

	if err := s.PruneTickMinutes(ctx, 30); err != nil {
		t.Fatalf("prune: %v", err)
	}
	rows, err = s.ListTickMinutesSince(ctx, serverID, time.Now().Add(-time.Hour), 10_000)
	if err != nil {
		t.Fatalf("list after prune: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("prune removed fresh rows: %d left, want 2", len(rows))
	}
}

// TestPruneTickMinutesDeletesStaleOnly is the mirror of
// TestPrunePlayerSamplesDeletesStaleOnly: a sign inversion in the WHERE
// clause would pass a naive "no error" check but nuke live data or prune
// nothing, so this asserts on which rows survive, not just that prune ran.
// A plain 0-days-old vs. 9-days-old pair at an 8-day retention can't tell "<"
// from "<=" apart (both readings land far from the edge either way), so this
// also plants a row at the retention cutoff EXACTLY. Doing that against a
// wall-clock `now()` reliably would be flaky (the SELECT that reads the
// cutoff and the DELETE that recomputes it are, in the naive approach, two
// separate round trips a few milliseconds apart) — so both run inside one
// transaction, where plain `now()` is fixed to the transaction's start time
// and both statements see the identical instant.
func TestPruneTickMinutesDeletesStaleOnly(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	serverID := seedTickServer(t, s, "s2")

	fresh := time.Now().UTC().Truncate(time.Minute)
	const retentionDays = 8
	approxCutoff := fresh.Add(-retentionDays * 24 * time.Hour)
	justInside := approxCutoff.Add(time.Minute)   // one minute newer than the cutoff: must survive
	justOutside := approxCutoff.Add(-time.Minute) // one minute older than the cutoff: must be pruned

	seed := func(minute time.Time, tps float64) {
		t.Helper()
		if err := s.UpsertTickMinute(ctx, TickMinute{ServerID: serverID, Minute: minute, TPS: tps, MSPTMean: 40, Players: 1, Samples: 5}); err != nil {
			t.Fatalf("insert minute=%v: %v", minute, err)
		}
	}
	seed(fresh, 20)
	seed(justInside, 19)
	seed(justOutside, 5)

	// atCutoff: a row whose minute is EXACTLY `now() - retentionDays`, as
	// PruneTickMinutes' own DELETE will compute it a moment later. Retention
	// is meant to be inclusive of data exactly at the edge (keep a full N
	// days, prune only what's strictly older) — "<" must keep this row,
	// and the mutation table below proves "<=" would wrongly drop it.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit below

	var atCutoff time.Time
	if err := tx.QueryRow(ctx, "SELECT now() - make_interval(days => $1::int)", retentionDays).Scan(&atCutoff); err != nil {
		t.Fatalf("read cutoff: %v", err)
	}
	qtx := sqlc.New(tx)
	if err := qtx.UpsertTickMinute(ctx, sqlc.UpsertTickMinuteParams{
		ServerID: serverID, Minute: pgtype.Timestamptz{Time: atCutoff, Valid: true},
		Tps: 1, MsptMean: 1, Players: 1, Samples: 1,
	}); err != nil {
		t.Fatalf("insert atCutoff: %v", err)
	}
	if err := qtx.PruneTickMinutes(ctx, retentionDays); err != nil {
		t.Fatalf("prune (in tx): %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	rows, err := s.ListTickMinutesSince(ctx, serverID, fresh.Add(-30*24*time.Hour), 10_000)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("prune left %+v, want exactly 3 rows (fresh + justInside + atCutoff)", rows)
	}
	for _, r := range rows {
		if r.Minute.Equal(justOutside) {
			t.Fatalf("justOutside (one minute past the retention cutoff) survived: %+v", r)
		}
	}
	var sawFresh, sawJustInside, sawAtCutoff bool
	for _, r := range rows {
		switch {
		case r.Minute.Equal(fresh):
			sawFresh = true
		case r.Minute.Equal(justInside):
			sawJustInside = true
		case r.Minute.Equal(atCutoff):
			sawAtCutoff = true
		}
	}
	if !sawFresh || !sawJustInside {
		t.Fatalf("prune removed a row that was within retention: rows=%+v want fresh=%v and justInside=%v", rows, fresh, justInside)
	}
	if !sawAtCutoff {
		t.Fatalf("prune dropped the row exactly at the retention cutoff (want inclusive '<', not '<='): rows=%+v want atCutoff=%v", rows, atCutoff)
	}
}

// TestTickMinutesSurviveServerDelete verifies the deliberate NO-FK design
// (review correction: the original migration draft had server_id REFERENCES
// servers(id) ON DELETE CASCADE, which contradicts this table's whole reason
// to exist — "was it lagging yesterday?" is needed most for exactly the
// customer who deletes a server right after a bad, lagging night). Mirrors
// server_player_samples/server_events: history must outlive the server row.
// This asserts SURVIVAL, not cascade — read the name before "fixing" it back.
func TestTickMinutesSurviveServerDelete(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	serverID := seedTickServer(t, s, "s3")
	minute := time.Now().UTC().Truncate(time.Minute)

	if err := s.UpsertTickMinute(ctx, TickMinute{
		ServerID: serverID, Minute: minute,
		TPS: 20, MSPTMean: 40, Players: 1, Samples: 5,
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	if _, err := s.DeleteServer(ctx, serverID); err != nil {
		t.Fatalf("delete server: %v", err)
	}

	rows, err := s.ListTickMinutesSince(ctx, serverID, time.Now().Add(-time.Hour), 10_000)
	if err != nil {
		t.Fatalf("list after delete: %v", err)
	}
	if len(rows) != 1 || !rows[0].Minute.Equal(minute) {
		t.Fatalf("tick-minute history did not survive server deletion: %+v", rows)
	}
}
