package store

import (
	"context"
	"testing"
	"time"
)

func TestSchedulesCRUD(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Create a server to own the schedules.
	srv, err := s.CreateServer(ctx, Server{ID: "sched-s1", Hostname: "sched.host", Container: "mc_sched_s1", Addr: "127.0.0.1:25700"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(24 * time.Hour)

	sch := Schedule{
		ID:        "sch-1",
		ServerID:  srv.ID,
		Kind:      "command",
		CronExpr:  "0 * * * *",
		Command:   "say hello",
		Enabled:   true,
		NextRunAt: future,
	}

	// CreateSchedule + GetSchedule round-trip.
	created, err := s.CreateSchedule(ctx, sch)
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if created.ID != sch.ID {
		t.Errorf("ID: got %q, want %q", created.ID, sch.ID)
	}
	if created.Kind != sch.Kind {
		t.Errorf("Kind: got %q, want %q", created.Kind, sch.Kind)
	}
	if created.CronExpr != sch.CronExpr {
		t.Errorf("CronExpr: got %q, want %q", created.CronExpr, sch.CronExpr)
	}
	if created.Command != sch.Command {
		t.Errorf("Command: got %q, want %q", created.Command, sch.Command)
	}
	if !created.Enabled {
		t.Error("Enabled: want true")
	}
	if created.LastRunAt != nil {
		t.Errorf("LastRunAt: want nil, got %v", created.LastRunAt)
	}
	if created.NextRunAt.IsZero() {
		t.Error("NextRunAt: want non-zero")
	}

	got, err := s.GetSchedule(ctx, sch.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.ID != sch.ID || got.ServerID != srv.ID {
		t.Errorf("GetSchedule round-trip: %+v", got)
	}

	// ListSchedulesByServer returns the created schedule.
	list, err := s.ListSchedulesByServer(ctx, srv.ID)
	if err != nil {
		t.Fatalf("ListSchedulesByServer: %v", err)
	}
	if len(list) != 1 || list[0].ID != sch.ID {
		t.Errorf("ListSchedulesByServer: got %d items, want 1 with ID %q", len(list), sch.ID)
	}
}

func TestSetScheduleEnabled(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "sched-s2", Hostname: "sched2.host", Container: "mc_sched_s2", Addr: "127.0.0.1:25701"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(time.Hour)
	laterFuture := now.Add(2 * time.Hour)

	_, err = s.CreateSchedule(ctx, Schedule{
		ID: "sch-2", ServerID: srv.ID, Kind: "command", CronExpr: "0 * * * *",
		Command: "list", Enabled: true, NextRunAt: future,
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}

	// Disable and set a new next_run_at.
	upd, err := s.SetScheduleEnabled(ctx, "sch-2", false, laterFuture)
	if err != nil {
		t.Fatalf("SetScheduleEnabled(false): %v", err)
	}
	if upd.Enabled {
		t.Error("after disable: Enabled should be false")
	}
	if !upd.NextRunAt.Equal(laterFuture) {
		t.Errorf("NextRunAt after disable: got %v, want %v", upd.NextRunAt, laterFuture)
	}

	// Re-enable.
	upd, err = s.SetScheduleEnabled(ctx, "sch-2", true, future)
	if err != nil {
		t.Fatalf("SetScheduleEnabled(true): %v", err)
	}
	if !upd.Enabled {
		t.Error("after enable: Enabled should be true")
	}
}

func TestListDueSchedules(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "sched-s3", Hostname: "sched3.host", Container: "mc_sched_s3", Addr: "127.0.0.1:25702"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	// 1. Due + enabled — should appear.
	if _, err := s.CreateSchedule(ctx, Schedule{
		ID: "due-enabled", ServerID: srv.ID, Kind: "command", CronExpr: "* * * * *",
		Command: "say due", Enabled: true, NextRunAt: past,
	}); err != nil {
		t.Fatalf("CreateSchedule due-enabled: %v", err)
	}

	// 2. Future + enabled — should NOT appear.
	if _, err := s.CreateSchedule(ctx, Schedule{
		ID: "future-enabled", ServerID: srv.ID, Kind: "command", CronExpr: "* * * * *",
		Command: "say future", Enabled: true, NextRunAt: future,
	}); err != nil {
		t.Fatalf("CreateSchedule future-enabled: %v", err)
	}

	// 3. Due + disabled — should NOT appear.
	if _, err := s.CreateSchedule(ctx, Schedule{
		ID: "due-disabled", ServerID: srv.ID, Kind: "command", CronExpr: "* * * * *",
		Command: "say disabled", Enabled: false, NextRunAt: past,
	}); err != nil {
		t.Fatalf("CreateSchedule due-disabled: %v", err)
	}

	due, err := s.ListDueSchedules(ctx, now)
	if err != nil {
		t.Fatalf("ListDueSchedules: %v", err)
	}
	if len(due) != 1 {
		t.Fatalf("ListDueSchedules: got %d results, want 1", len(due))
	}
	if due[0].ID != "due-enabled" {
		t.Errorf("ListDueSchedules: got ID %q, want due-enabled", due[0].ID)
	}
}

func TestRecordScheduleRun(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "sched-s4", Hostname: "sched4.host", Container: "mc_sched_s4", Addr: "127.0.0.1:25703"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(time.Hour)
	nextFuture := now.Add(2 * time.Hour)

	if _, err := s.CreateSchedule(ctx, Schedule{
		ID: "sch-run", ServerID: srv.ID, Kind: "command", CronExpr: "0 * * * *",
		Command: "say hi", Enabled: true, NextRunAt: future,
	}); err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}

	if err := s.RecordScheduleRun(ctx, "sch-run", now, "ok", "", nextFuture); err != nil {
		t.Fatalf("RecordScheduleRun: %v", err)
	}

	got, err := s.GetSchedule(ctx, "sch-run")
	if err != nil {
		t.Fatalf("GetSchedule after run: %v", err)
	}
	if got.LastRunAt == nil {
		t.Fatal("LastRunAt: want non-nil after run")
	}
	if !got.LastRunAt.Equal(now) {
		t.Errorf("LastRunAt: got %v, want %v", got.LastRunAt, now)
	}
	if got.LastStatus != "ok" {
		t.Errorf("LastStatus: got %q, want ok", got.LastStatus)
	}
	if got.LastError != "" {
		t.Errorf("LastError: got %q, want empty", got.LastError)
	}
	if !got.NextRunAt.Equal(nextFuture) {
		t.Errorf("NextRunAt: got %v, want %v", got.NextRunAt, nextFuture)
	}
}

func TestSchedulesCascadeDeleteOnServer(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "sched-s5", Hostname: "sched5.host", Container: "mc_sched_s5", Addr: "127.0.0.1:25704"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	future := time.Now().UTC().Add(time.Hour)
	if _, err := s.CreateSchedule(ctx, Schedule{
		ID: "sch-cascade", ServerID: srv.ID, Kind: "command", CronExpr: "0 * * * *",
		Command: "say bye", Enabled: true, NextRunAt: future,
	}); err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}

	// Confirm it exists.
	if _, err := s.GetSchedule(ctx, "sch-cascade"); err != nil {
		t.Fatalf("GetSchedule before delete: %v", err)
	}

	// Delete the server — schedule should CASCADE away.
	if _, err := s.DeleteServer(ctx, srv.ID); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}

	// GetSchedule must now return no-rows error.
	_, err = s.GetSchedule(ctx, "sch-cascade")
	if err == nil {
		t.Fatal("GetSchedule after server delete: expected error (no rows), got nil")
	}
}
