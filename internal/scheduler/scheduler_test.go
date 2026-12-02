package scheduler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

// fakeStore is a test double for the Store interface.
type fakeStore struct {
	due      []store.Schedule
	onRecord func(id string, last time.Time, status, errMsg string, next time.Time)
}

func (f *fakeStore) ListDueSchedules(_ context.Context, _ time.Time) ([]store.Schedule, error) {
	return f.due, nil
}

func (f *fakeStore) RecordScheduleRun(_ context.Context, id string, lastRunAt time.Time, status, errMsg string, nextRunAt time.Time) error {
	if f.onRecord != nil {
		f.onRecord(id, lastRunAt, status, errMsg, nextRunAt)
	}
	return nil
}

func TestExecuteRestartSkipsSleeping(t *testing.T) {
	a := Actions{
		State: func(id string) (string, bool) { return "hibernated", true },
		Restart: func(ctx context.Context, id string) error {
			t.Fatal("restart must NOT run on sleeping server")
			return nil
		},
	}
	status, _ := Execute(context.Background(), a, store.Schedule{ID: "s", ServerID: "sv", Kind: KindRestart})
	if status != "skipped" {
		t.Fatalf("status=%q want skipped", status)
	}
}

func TestExecuteRestartRunning(t *testing.T) {
	called := false
	a := Actions{
		State:   func(id string) (string, bool) { return "running", true },
		Restart: func(ctx context.Context, id string) error { called = true; return nil },
	}
	status, _ := Execute(context.Background(), a, store.Schedule{Kind: KindRestart})
	if status != "ok" || !called {
		t.Fatalf("status=%q called=%v", status, called)
	}
}

func TestExecuteBackupRunsWhileSleeping(t *testing.T) {
	called := false
	a := Actions{
		State:  func(id string) (string, bool) { return "hibernated", true },
		Backup: func(ctx context.Context, id string) error { called = true; return nil },
	}
	status, _ := Execute(context.Background(), a, store.Schedule{Kind: KindBackup})
	if status != "ok" || !called {
		t.Fatalf("backup should run while sleeping: status=%q called=%v", status, called)
	}
}

// A backup that declined to run is recorded as "skipped" with its reason —
// before, it read "ok" for a backup that was never taken (R-N4 B2 review, I1).
// Wrapped still counts: the reason survives, the status does not turn "failed".
func TestExecuteBackupSkippedIsRecordedAsSkipped(t *testing.T) {
	for _, err := range []error{
		Skip("another operation holds the server"),
		fmt.Errorf("scheduled backup: %w", Skip("another operation holds the server")),
	} {
		a := Actions{Backup: func(ctx context.Context, id string) error { return err }}
		status, msg := Execute(context.Background(), a, store.Schedule{Kind: KindBackup})
		if status != "skipped" || !strings.Contains(msg, "another operation holds the server") {
			t.Fatalf("%v: status=%q msg=%q, want skipped with the reason", err, status, msg)
		}
	}
}

// Only ErrSkipped is a skip: any other error from a backup is a failure.
func TestExecuteBackupErrorIsAFailure(t *testing.T) {
	a := Actions{Backup: func(ctx context.Context, id string) error { return errors.New("node unreachable") }}
	status, msg := Execute(context.Background(), a, store.Schedule{Kind: KindBackup})
	if status != "failed" || msg != "node unreachable" {
		t.Fatalf("status=%q msg=%q, want failed with the error", status, msg)
	}
}

func TestExecuteCommandFailedRecordsError(t *testing.T) {
	a := Actions{
		State:      func(id string) (string, bool) { return "running", true },
		RunCommand: func(ctx context.Context, id, cmd string) error { return context.DeadlineExceeded },
	}
	status, msg := Execute(context.Background(), a, store.Schedule{Kind: KindCommand, Command: "say hi"})
	if status != "failed" || msg == "" {
		t.Fatalf("status=%q msg=%q", status, msg)
	}
}

func TestTickAdvancesNextRun(t *testing.T) {
	now := time.Date(2026, 6, 25, 3, 30, 0, 0, time.UTC)
	rec := struct {
		next   time.Time
		status string
	}{}
	fs := &fakeStore{due: []store.Schedule{{ID: "s1", Kind: KindBackup, CronExpr: "0 4 * * *", NextRunAt: now.Add(-time.Minute)}}}
	fs.onRecord = func(id string, last time.Time, status, errMsg string, next time.Time) {
		rec.next = next
		rec.status = status
	}
	a := Actions{State: func(string) (string, bool) { return "running", true }, Backup: func(context.Context, string) error { return nil }}
	w := NewWorker(fs, a, time.Minute, func() time.Time { return now })
	w.tick(context.Background())
	if rec.status != "ok" {
		t.Fatalf("status=%q", rec.status)
	}
	want := time.Date(2026, 6, 25, 4, 0, 0, 0, time.UTC) // NextRun("0 4 * * *", now)
	if !rec.next.Equal(want) {
		t.Fatalf("next=%v want %v", rec.next, want)
	}
}
