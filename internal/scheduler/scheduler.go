package scheduler

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"mchost/internal/store"
)

const (
	KindRestart = "restart"
	KindCommand = "command"
	KindBackup  = "backup"
)

// ErrSkipped marks an action that deliberately did not run — the server was
// in a state the action must not run in — as opposed to one that ran and
// failed. Execute records it as "skipped" with the reason. Before, a Backup
// action that declined to run returned nil, and the schedule read "ok" for a
// backup that was never taken (R-N4 B2 review, I1).
var ErrSkipped = errors.New("skipped")

// Skip is ErrSkipped carrying why the action did not run.
func Skip(reason string) error { return skipped(reason) }

type skipped string

func (e skipped) Error() string        { return string(e) }
func (e skipped) Is(target error) bool { return target == ErrSkipped }

type Actions struct {
	State      func(id string) (state string, ok bool)
	Restart    func(ctx context.Context, id string) error
	RunCommand func(ctx context.Context, id, cmd string) error
	Backup     func(ctx context.Context, id string) error
}

type Store interface {
	ListDueSchedules(ctx context.Context, now time.Time) ([]store.Schedule, error)
	RecordScheduleRun(ctx context.Context, id string, lastRunAt time.Time, status, errMsg string, nextRunAt time.Time) error
}

// Execute runs one schedule's action honoring scale-to-zero: restart/command
// only run on a running server (else "skipped"); backup runs whether or not
// the server is running, and is "skipped" when its action returns ErrSkipped
// (another operation holds the server, or it is being moved).
func Execute(ctx context.Context, a Actions, s store.Schedule) (string, string) {
	switch s.Kind {
	case KindBackup:
		if err := a.Backup(ctx, s.ServerID); err != nil {
			if errors.Is(err, ErrSkipped) {
				return "skipped", err.Error()
			}
			return "failed", err.Error()
		}
		return "ok", ""
	case KindRestart, KindCommand:
		state, ok := a.State(s.ServerID)
		if !ok || state != "running" {
			return "skipped", "" // never wake a sleeping server
		}
		var err error
		if s.Kind == KindRestart {
			err = a.Restart(ctx, s.ServerID)
		} else {
			err = a.RunCommand(ctx, s.ServerID, strings.TrimSpace(s.Command))
		}
		if err != nil {
			return "failed", err.Error()
		}
		return "ok", ""
	default:
		return "failed", "unknown schedule kind: " + s.Kind
	}
}

type Worker struct {
	st       Store
	actions  Actions
	interval time.Duration
	now      func() time.Time
}

func NewWorker(st Store, a Actions, interval time.Duration, now func() time.Time) *Worker {
	if now == nil {
		now = time.Now
	}
	return &Worker{st: st, actions: a, interval: interval, now: now}
}

func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	w.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick(ctx)
		}
	}
}

func (w *Worker) tick(ctx context.Context) {
	now := w.now().UTC()
	due, err := w.st.ListDueSchedules(ctx, now)
	if err != nil {
		log.Printf("scheduler: list due: %v", err)
		return
	}
	for _, s := range due {
		status, errMsg := Execute(ctx, w.actions, s)
		// Advance next_run_at after EVERY attempt (success/skip/fail) to avoid tight-loops.
		next, nerr := NextRun(s.CronExpr, now)
		if nerr != nil {
			// Corrupt expr (shouldn't happen — validated on create): park 1h out, log.
			log.Printf("scheduler: bad cron %q on schedule %s: %v", s.CronExpr, s.ID, nerr)
			next = now.Add(time.Hour)
		}
		if err := w.st.RecordScheduleRun(ctx, s.ID, now, status, errMsg, next); err != nil {
			log.Printf("scheduler: record run %s: %v", s.ID, err)
		}
	}
}
