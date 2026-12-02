package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// The paid idle reaper counts from the last moment a server ran:
// SetServerState stamps last_stopped_at on the way out of running, so a server
// that ran for months and stopped today is idle from today (idle-removal
// review, C1). last_active_at keeps meaning the last start that came up, and
// a transition that never touched running stamps neither.
func TestSetServerStateStampsLastActiveLeavingRunning(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "ic1", Hostname: "ic1.host", Container: "mc_ic1", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetServerState(ctx, "ic1", "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE servers SET last_active_at = now() - interval '90 days' WHERE id = 'ic1'`); err != nil {
		t.Fatal(err)
	}
	srv, err := s.SetServerState(ctx, "ic1", "hibernated")
	if err != nil {
		t.Fatal(err)
	}
	if srv.LastStoppedAt == nil || time.Since(*srv.LastStoppedAt) > time.Minute {
		t.Fatalf("last_stopped_at = %v after leaving running; want now", srv.LastStoppedAt)
	}
	if time.Since(*srv.LastActiveAt) < 89*24*time.Hour {
		t.Fatalf("leaving running moved last_active_at to %v; it is the last start", srv.LastActiveAt)
	}
	stopped := *srv.LastStoppedAt
	srv, err = s.SetServerState(ctx, "ic1", "installing")
	if err != nil {
		t.Fatal(err)
	}
	if !srv.LastStoppedAt.Equal(stopped) {
		t.Fatalf("hibernated -> installing moved last_stopped_at to %v", srv.LastStoppedAt)
	}
}

// A plan change clears the idle warning: one reaper's warning never licenses
// the other's removal (idle-removal review, M1). start_requested_at is stamped
// only on a server that isn't running.
func TestPlanChangeClearsTheReapWarningAndStartRequests(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "ic2", Hostname: "ic2.host", Container: "mc_ic2", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetServerReapWarned(ctx, "ic2"); err != nil {
		t.Fatal(err)
	}
	srv, err := s.SetServerPlan(ctx, "ic2", "flat")
	if err != nil {
		t.Fatal(err)
	}
	if srv.ReapWarnedAt != nil {
		t.Fatalf("reap_warned_at = %v after a plan change; want cleared", srv.ReapWarnedAt)
	}
	if err := s.SetServerStartRequested(ctx, "ic2"); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "ic2")
	if srv.StartRequestedAt == nil {
		t.Fatal("start_requested_at not stamped on a stopped server")
	}
	if _, err := s.SetServerState(ctx, "ic2", "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE servers SET start_requested_at = NULL WHERE id = 'ic2'`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetServerStartRequested(ctx, "ic2"); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "ic2")
	if srv.StartRequestedAt != nil {
		t.Fatal("start_requested_at stamped on a running server")
	}
}

// Migration 0089 fills last_stopped_at for servers that stopped before it ran,
// from their last state.hibernated event (idle-removal review, C-new-2): a
// stopped server with an event gets its time; a running one, or one with no
// event, stays NULL.
func TestMigration0089FillsLastStoppedFromEvents(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	for _, id := range []string{"m1", "m2", "m3"} {
		if _, err := s.CreateServer(ctx, Server{ID: id, Hostname: id + ".host", Container: "mc_" + id, AccountID: "default", RamMB: 2048}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE servers SET state = CASE id WHEN 'm2' THEN 'running' ELSE 'hibernated' END, last_stopped_at = NULL`); err != nil {
		t.Fatal(err)
	}
	stop := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	for i, row := range []struct{ server, kind string }{{"m1", "state.running"}, {"m1", "state.hibernated"}, {"m2", "state.hibernated"}} {
		at := stop.Add(time.Duration(i-1) * time.Hour)
		if _, err := s.pool.Exec(ctx, `INSERT INTO server_events (id, server_id, account_id, kind, created_at) VALUES ($1, $2, 'default', $3, $4)`,
			"ev"+string(rune('a'+i)), row.server, row.kind, at); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile("migrations/0089_start_requested_at.sql")
	if err != nil {
		t.Fatal(err)
	}
	up := strings.Split(string(raw), "-- +goose Down")[0]
	fill := up[strings.Index(up, "UPDATE servers s SET last_stopped_at"):]
	if _, err := s.pool.Exec(ctx, fill); err != nil {
		t.Fatal(err)
	}
	m1, _ := s.GetServer(ctx, "m1")
	if m1.LastStoppedAt == nil || !m1.LastStoppedAt.Equal(stop) {
		t.Fatalf("m1 last_stopped_at = %v, want %v (its last state.hibernated)", m1.LastStoppedAt, stop)
	}
	for _, id := range []string{"m2", "m3"} {
		if srv, _ := s.GetServer(ctx, id); srv.LastStoppedAt != nil {
			t.Fatalf("%s last_stopped_at = %v, want NULL (running, or no event)", id, srv.LastStoppedAt)
		}
	}
}
