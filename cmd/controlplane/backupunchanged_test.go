package main

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/api"
	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/scheduler"
)

// unchangedRouter answers CreateBackup the way a node does for an automatic
// backup of files that have not changed (ADR-0107).
type unchangedRouter struct {
	api.RouterPort
	err error
}

func (r unchangedRouter) CreateBackup(context.Context, string, string) (cluster.BackupMeta, error) {
	return cluster.BackupMeta{}, r.err
}

// The daily sweep hears an unchanged server as skipped — neither a success
// (which would wipe a failing server's backoff) nor a failure (which would
// back it off and, fleet-wide, keep the dead-man switch from pinging) — from
// the local node's bare error and from an agent's status alike. Nothing is
// recorded. Any other failure stays a failure.
func TestSweepSkipsAServerWhoseFilesHaveNotChanged(t *testing.T) {
	for name, nodeErr := range map[string]error{
		"local": backup.ErrUnchanged,
		"agent": status.Error(codes.FailedPrecondition, backup.ErrUnchanged.Error()),
	} {
		st := &kindStore{}
		err := sweepBackupFunc(unchangedRouter{err: nodeErr}, st, 0, nil)(context.Background(), "s1")
		if !errors.Is(err, scheduler.ErrSkipped) || !errors.Is(err, errFilesUnchanged) {
			t.Fatalf("%s: %v, want scheduler.ErrSkipped", name, err)
		}
		if len(st.got) != 0 {
			t.Fatalf("%s: recorded %+v", name, st.got)
		}
	}
	other := status.Error(codes.FailedPrecondition, "create backup s1: container mc-s1 is running — stop the server first")
	if err := sweepBackupFunc(unchangedRouter{err: other}, &kindStore{}, 0, nil)(context.Background(), "s1"); errors.Is(err, scheduler.ErrSkipped) || err == nil {
		t.Fatalf("another precondition: %v, want it as a failure", err)
	}
}

// A schedule never asks for the automatic kind, so it never hears "unchanged"
// — but if a node said so, a schedule would report it, not hide it.
func TestScheduleDoesNotHideUnchanged(t *testing.T) {
	err := scheduledBackupFunc(unchangedRouter{err: backup.ErrUnchanged}, &kindStore{}, 0, nil)(context.Background(), "s1")
	if errors.Is(err, scheduler.ErrSkipped) {
		t.Fatal("a schedule's backup was skipped as unchanged")
	}
}
