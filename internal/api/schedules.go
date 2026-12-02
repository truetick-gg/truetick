package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/scheduler"
	"mchost/internal/store"
)

const maxSchedulesPerServer = 10

// ScheduleStore is the subset of *store.Store the schedule RPCs need.
// Satisfied by *store.Store (Task 2).
type ScheduleStore interface {
	CreateSchedule(ctx context.Context, sch store.Schedule) (store.Schedule, error)
	ListSchedulesByServer(ctx context.Context, serverID string) ([]store.Schedule, error)
	GetSchedule(ctx context.Context, id string) (store.Schedule, error)
	DeleteSchedule(ctx context.Context, id string) error
	SetScheduleEnabled(ctx context.Context, id string, enabled bool, nextRunAt time.Time) (store.Schedule, error)
	RecordScheduleRun(ctx context.Context, id string, lastRunAt time.Time, runStatus, errMsg string, nextRunAt time.Time) error
}

// ScheduleRunner executes a schedule action on demand (run-now path).
// Satisfied by an adapter over scheduler.Execute.
type ScheduleRunner interface {
	Run(ctx context.Context, s store.Schedule) (status, errMsg string)
}

// SetScheduleStore wires the schedule data store (called from main.go after
// construction, mirroring SetMCVersions / SetStartupCache).
func (s *Service) SetScheduleStore(ss ScheduleStore) { s.scheduleStore = ss }

// SetScheduleRunner wires the run-now executor (called from main.go after
// construction). Used only by RunScheduleNow.
func (s *Service) SetScheduleRunner(sr ScheduleRunner) { s.scheduleRunner = sr }

// scheduleRunnerFunc adapts a function to the ScheduleRunner interface.
type scheduleRunnerFunc func(ctx context.Context, s store.Schedule) (string, string)

func (f scheduleRunnerFunc) Run(ctx context.Context, s store.Schedule) (string, string) {
	return f(ctx, s)
}

// NewScheduleRunner builds a ScheduleRunner from scheduler.Actions.
// internal/api may import internal/scheduler because scheduler imports only
// internal/store — there is no import cycle.
func NewScheduleRunner(a scheduler.Actions) ScheduleRunner {
	return scheduleRunnerFunc(func(ctx context.Context, s store.Schedule) (string, string) {
		return scheduler.Execute(ctx, a, s)
	})
}

// newScheduleID returns a 32-hex-char cryptographically-random ID.
func newScheduleID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// toPBSchedule converts a store.Schedule to the protobuf Schedule message.
// Times are formatted as RFC3339 strings; nil LastRunAt becomes "".
func toPBSchedule(sch store.Schedule) *pb.Schedule {
	lastRunAt := ""
	if sch.LastRunAt != nil {
		lastRunAt = sch.LastRunAt.UTC().Format(time.RFC3339)
	}
	return &pb.Schedule{
		Id:         sch.ID,
		ServerId:   sch.ServerID,
		Kind:       sch.Kind,
		CronExpr:   sch.CronExpr,
		Command:    sch.Command,
		Enabled:    sch.Enabled,
		NextRunAt:  sch.NextRunAt.UTC().Format(time.RFC3339),
		LastRunAt:  lastRunAt,
		LastStatus: sch.LastStatus,
		LastError:  sch.LastError,
		CreatedAt:  sch.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// ListServerSchedules returns all schedules for server r.Id.
func (s *Service) ListServerSchedules(ctx context.Context, r *pb.ListServerSchedulesRequest) (*pb.ScheduleList, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	rows, err := s.scheduleStore.ListSchedulesByServer(ctx, r.Id)
	if err != nil {
		log.Printf("ListServerSchedules: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := make([]*pb.Schedule, len(rows))
	for i, row := range rows {
		out[i] = toPBSchedule(row)
	}
	return &pb.ScheduleList{Schedules: out}, nil
}

// CreateSchedule validates and persists a new schedule for server r.Id.
func (s *Service) CreateSchedule(ctx context.Context, r *pb.CreateScheduleRequest) (*pb.Schedule, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}

	// Validate kind.
	switch r.Kind {
	case scheduler.KindRestart, scheduler.KindCommand, scheduler.KindBackup:
		// valid
	default:
		return nil, status.Errorf(codes.InvalidArgument, "kind must be restart, command, or backup")
	}

	// Validate / clean command for command kind.
	cmd := ""
	if r.Kind == scheduler.KindCommand {
		cmd = strings.TrimSpace(r.Command)
		if cmd == "" {
			return nil, status.Error(codes.InvalidArgument, "command required")
		}
		// Reject leading slash: commands are sent raw to RCON; a slash prefix
		// is a client convention, not an RCON protocol requirement.
		if strings.HasPrefix(cmd, "/") {
			return nil, status.Error(codes.InvalidArgument, "command must not start with /")
		}
		// Reject stop/restart (incl. namespaced minecraft:stop, L-5): these must go
		// through the lifecycle, not RCON.
		if isLifecycleCommand(cmd) {
			return nil, status.Error(codes.InvalidArgument, "use the Stop button: scheduled stop/restart bypasses lifecycle")
		}
		if utf8.RuneCountInString(cmd) > 256 {
			return nil, status.Error(codes.InvalidArgument, "command too long (max 256 characters)")
		}
	}
	// For restart/backup kinds, command is always stored as "".

	// Validate cron.
	if err := scheduler.ValidateCron(r.CronExpr); err != nil {
		if errors.Is(err, scheduler.ErrInvalidCron) {
			return nil, status.Errorf(codes.InvalidArgument, "invalid cron expression: %v", err)
		}
		return nil, status.Error(codes.Internal, "internal error")
	}

	// Enforce per-server cap.
	existing, err := s.scheduleStore.ListSchedulesByServer(ctx, r.Id)
	if err != nil {
		log.Printf("CreateSchedule: list %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if len(existing) >= maxSchedulesPerServer {
		return nil, status.Errorf(codes.FailedPrecondition, "schedule limit reached (%d per server)", maxSchedulesPerServer)
	}

	// Compute next run time.
	next, err := scheduler.NextRun(r.CronExpr, time.Now().UTC())
	if err != nil {
		// ValidateCron already passed, so this shouldn't happen.
		log.Printf("CreateSchedule: NextRun %q: %v", r.CronExpr, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	created, err := s.scheduleStore.CreateSchedule(ctx, store.Schedule{
		ID:        newScheduleID(),
		ServerID:  r.Id,
		Kind:      r.Kind,
		CronExpr:  r.CronExpr,
		Command:   cmd,
		Enabled:   true,
		NextRunAt: next,
	})
	if err != nil {
		log.Printf("CreateSchedule: store %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "schedule.create", r.Kind)
	return toPBSchedule(created), nil
}

// DeleteSchedule removes a schedule from server r.Id, returning the refreshed list.
func (s *Service) DeleteSchedule(ctx context.Context, r *pb.DeleteScheduleRequest) (*pb.ScheduleList, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}

	// Fetch then anti-IDOR check before deleting.
	sch, err := s.scheduleStore.GetSchedule(ctx, r.ScheduleId)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, status.Errorf(codes.NotFound, "schedule not found")
		}
		log.Printf("DeleteSchedule: get %q: %v", r.ScheduleId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if sch.ServerID != r.Id {
		// Mask: schedule belongs to a different server.
		return nil, status.Errorf(codes.NotFound, "schedule not found")
	}

	if err := s.scheduleStore.DeleteSchedule(ctx, r.ScheduleId); err != nil {
		log.Printf("DeleteSchedule: delete %q: %v", r.ScheduleId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	s.recordAudit(ctx, r.Id, "schedule.delete", "")
	// Return refreshed list.
	rows, err := s.scheduleStore.ListSchedulesByServer(ctx, r.Id)
	if err != nil {
		log.Printf("DeleteSchedule: list after delete %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := make([]*pb.Schedule, len(rows))
	for i, row := range rows {
		out[i] = toPBSchedule(row)
	}
	return &pb.ScheduleList{Schedules: out}, nil
}

// SetScheduleEnabled enables or disables a schedule. On enable, next_run_at is
// recomputed; on disable, it is preserved.
func (s *Service) SetScheduleEnabled(ctx context.Context, r *pb.SetScheduleEnabledRequest) (*pb.Schedule, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}

	sch, err := s.scheduleStore.GetSchedule(ctx, r.ScheduleId)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, status.Errorf(codes.NotFound, "schedule not found")
		}
		log.Printf("SetScheduleEnabled: get %q: %v", r.ScheduleId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if sch.ServerID != r.Id {
		return nil, status.Errorf(codes.NotFound, "schedule not found")
	}

	// Compute next: recompute only when enabling.
	next := sch.NextRunAt
	if r.Enabled {
		next, err = scheduler.NextRun(sch.CronExpr, time.Now().UTC())
		if err != nil {
			log.Printf("SetScheduleEnabled: NextRun %q: %v", sch.CronExpr, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
	}

	updated, err := s.scheduleStore.SetScheduleEnabled(ctx, r.ScheduleId, r.Enabled, next)
	if err != nil {
		log.Printf("SetScheduleEnabled: store %q: %v", r.ScheduleId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return toPBSchedule(updated), nil
}

// RunScheduleNow executes a schedule immediately without shifting its cron
// schedule (next_run_at is preserved). Returns the updated Schedule.
func (s *Service) RunScheduleNow(ctx context.Context, r *pb.RunScheduleNowRequest) (*pb.Schedule, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}

	sch, err := s.scheduleStore.GetSchedule(ctx, r.ScheduleId)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, status.Errorf(codes.NotFound, "schedule not found")
		}
		log.Printf("RunScheduleNow: get %q: %v", r.ScheduleId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if sch.ServerID != r.Id {
		return nil, status.Errorf(codes.NotFound, "schedule not found")
	}

	runStatus, errMsg := s.scheduleRunner.Run(ctx, sch)

	// Record the run — keep next_run_at unchanged (run-now doesn't shift the schedule).
	if err := s.scheduleStore.RecordScheduleRun(ctx, r.ScheduleId, time.Now().UTC(), runStatus, errMsg, sch.NextRunAt); err != nil {
		log.Printf("RunScheduleNow: record %q: %v", r.ScheduleId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}

	// Fetch the refreshed record to return accurate last_run_at / last_status.
	updated, err := s.scheduleStore.GetSchedule(ctx, r.ScheduleId)
	if err != nil {
		log.Printf("RunScheduleNow: re-get %q: %v", r.ScheduleId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "schedule.run_now", "")
	return toPBSchedule(updated), nil
}
