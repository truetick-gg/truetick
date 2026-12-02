package store

import (
	"context"
	"testing"
	"time"

	"mchost/internal/store/sqlc"
)

// TestDiagnosticUnmeasuredStaysNull is the load-bearing test of this table.
// A snapshot where throttling was NOT measured must read back as absent, not
// as a clean zero: a fabricated 0% would clear the platform of blame on a
// measurement nobody took.
func TestDiagnosticUnmeasuredStaysNull(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	in := Diagnostic{
		ID: "d1", ServerID: "s1", NodeID: "eu-3",
		CoreType: "PAPER", MCVersion: "1.21.11", Kind: "auto", Depth: "counters",
		PlatformAbsent: "node did not answer",
	}
	if err := st.InsertDiagnostic(ctx, in); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, ok, err := st.GetDiagnostic(ctx, "d1")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got.ThrottledPct != nil {
		t.Fatalf("throttled_pct = %v, want nil — an unmeasured block came back as a number", *got.ThrottledPct)
	}
	if got.PlatformAbsent != "node did not answer" {
		t.Fatalf("absent reason = %q, want it preserved verbatim", got.PlatformAbsent)
	}
}

// TestDiagnosticMeasuredZeroSurvives is the other half: a REAL zero must come
// back as a real zero. If both a nil and a measured 0 read back the same, the
// table cannot tell "clean" from "unknown" and the whole card is untrustworthy.
func TestDiagnosticMeasuredZeroSurvives(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	zero := 0.0
	in := Diagnostic{
		ID: "d2", ServerID: "s1", NodeID: "eu-3",
		CoreType: "PAPER", MCVersion: "1.21.11", Kind: "manual", Depth: "counters",
		ThrottledPct: &zero,
	}
	if err := st.InsertDiagnostic(ctx, in); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, ok, err := st.GetDiagnostic(ctx, "d2")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got.ThrottledPct == nil {
		t.Fatal("a measured 0%% came back as absent — clean and unknown collapsed into one")
	}
	if *got.ThrottledPct != 0 {
		t.Fatalf("throttled_pct = %v, want 0", *got.ThrottledPct)
	}
}

// TestDiagnosticWindowSecondsRoundTrips is migration 0072's own load-bearing
// test, same shape as the two above: a measured window (a real diagnose.
// Platform.WindowSeconds reading) must survive the round trip as a real
// number, and a row whose platform block never ran must come back with a
// nil window, never a fabricated 0 — "no window was measured" and "the
// window was exactly zero seconds" are different claims.
func TestDiagnosticWindowSecondsRoundTrips(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()

	window := 5.043
	pct := 4.2
	measured := Diagnostic{
		ID: "d3", ServerID: "s1", NodeID: "eu-3",
		CoreType: "PAPER", MCVersion: "1.21.11", Kind: "auto", Depth: "counters",
		ThrottledPct: &pct, WindowSeconds: &window,
	}
	if err := st.InsertDiagnostic(ctx, measured); err != nil {
		t.Fatalf("insert measured: %v", err)
	}
	got, ok, err := st.GetDiagnostic(ctx, "d3")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got.WindowSeconds == nil {
		t.Fatal("a measured window came back absent")
	}
	if *got.WindowSeconds != window {
		t.Fatalf("window_seconds = %v, want %v", *got.WindowSeconds, window)
	}

	absent := Diagnostic{
		ID: "d4", ServerID: "s1", NodeID: "eu-3",
		CoreType: "PAPER", MCVersion: "1.21.11", Kind: "auto", Depth: "counters",
		PlatformAbsent: "node did not answer",
	}
	if err := st.InsertDiagnostic(ctx, absent); err != nil {
		t.Fatalf("insert absent: %v", err)
	}
	got2, ok, err := st.GetDiagnostic(ctx, "d4")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got2.WindowSeconds != nil {
		t.Fatalf("window_seconds = %v, want nil — an absent platform block produced a measured window", *got2.WindowSeconds)
	}
}

// TestPruneDiagnosticsDeletesStaleOnly mirrors TestPruneTickMinutesDeletesStaleOnly
// for server_diagnostics (migration 0071). A prune is destructive and
// irreversible, and a sign inversion in the WHERE clause passes a naive "no
// error" check while either nuking live rows or pruning nothing — so this
// asserts on WHICH rows survive.
//
// The at-the-cutoff row is planted and pruned inside ONE transaction for the
// reason the tick-minute test spells out: plain now() is fixed to the
// transaction's start, so the SELECT that reads the cutoff and the DELETE
// that recomputes it see the identical instant. Against a wall clock across
// two round trips this is a coin flip.
//
// server_diagnostics has no FK to servers (design doc §3: the customer who
// deletes a server right after a bad night is exactly the one whose evidence
// a CASCADE would erase), so the rows below need no seeded server.
func TestPruneDiagnosticsDeletesStaleOnly(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()

	const retentionDays = 8

	seedAt := func(id string, createdAt time.Time) {
		t.Helper()
		if _, err := st.pool.Exec(ctx,
			`INSERT INTO server_diagnostics (id, server_id, node_id, core_type, mc_version, kind, depth, created_at, platform_absent, content_absent)
			 VALUES ($1, 's1', 'eu-3', 'PAPER', '1.21.11', 'auto', 'counters', $2, '', '')`,
			id, createdAt); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	now := time.Now().UTC()
	approxCutoff := now.Add(-retentionDays * 24 * time.Hour)
	seedAt("fresh", now)
	seedAt("just-inside", approxCutoff.Add(time.Hour))   // newer than the cutoff: survives
	seedAt("just-outside", approxCutoff.Add(-time.Hour)) // older: pruned

	// A row EXACTLY at now() - retentionDays. Retention keeps a full N days
	// and prunes only what is strictly older, so "<" must keep this row —
	// the mutation to "<=" would drop it, and no wall-clock pair of rows
	// could tell the two operators apart.
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit below

	var atCutoff time.Time
	if err := tx.QueryRow(ctx, "SELECT now() - make_interval(days => $1::int)", retentionDays).Scan(&atCutoff); err != nil {
		t.Fatalf("read cutoff: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO server_diagnostics (id, server_id, node_id, core_type, mc_version, kind, depth, created_at, platform_absent, content_absent)
		 VALUES ('at-cutoff', 's1', 'eu-3', 'PAPER', '1.21.11', 'auto', 'counters', $1, '', '')`,
		atCutoff); err != nil {
		t.Fatalf("seed at-cutoff: %v", err)
	}
	// The generated query, not a hand-written copy of it — a copy would keep
	// passing while the real DELETE's operator drifted.
	if err := sqlc.New(tx).PruneDiagnostics(ctx, retentionDays); err != nil {
		t.Fatalf("prune (in tx): %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	rows, err := st.ListDiagnostics(ctx, "s1", 100)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	got := map[string]bool{}
	for _, r := range rows {
		got[r.ID] = true
	}
	for _, id := range []string{"fresh", "just-inside", "at-cutoff"} {
		if !got[id] {
			t.Fatalf("row %q was pruned but is inside the retention window; survivors = %v", id, got)
		}
	}
	if got["just-outside"] {
		t.Fatalf("row older than the retention window survived the prune; survivors = %v", got)
	}
}

// TestPruneDiagnosticsThroughTheStoreMethod exercises the exported method
// itself (the test above drives the same generated query through a
// transaction so it can pin the boundary). This is what dailyPrune calls.
func TestPruneDiagnosticsThroughTheStoreMethod(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()

	seedAt := func(id string, createdAt time.Time) {
		t.Helper()
		if _, err := st.pool.Exec(ctx,
			`INSERT INTO server_diagnostics (id, server_id, node_id, core_type, mc_version, kind, depth, created_at, platform_absent, content_absent)
			 VALUES ($1, 's1', 'eu-3', 'PAPER', '1.21.11', 'auto', 'counters', $2, '', '')`,
			id, createdAt); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	seedAt("recent", time.Now().UTC())
	seedAt("ancient", time.Now().UTC().Add(-40*24*time.Hour))

	if err := st.PruneDiagnostics(ctx, 30); err != nil {
		t.Fatalf("PruneDiagnostics: %v", err)
	}
	rows, err := st.ListDiagnostics(ctx, "s1", 100)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "recent" {
		t.Fatalf("survivors = %+v, want only the recent row", rows)
	}
}
