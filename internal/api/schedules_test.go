package api

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeScheduleStore is an in-map implementation of ScheduleStore.
type fakeScheduleStore struct {
	schedules    map[string]store.Schedule // keyed by schedule ID
	deleteCount  int
	deletedIDs   []string
	recordedRuns []recordedRun
}

type recordedRun struct {
	id        string
	lastRunAt time.Time
	status    string
	errMsg    string
	nextRunAt time.Time
}

func newFakeScheduleStore() *fakeScheduleStore {
	return &fakeScheduleStore{schedules: map[string]store.Schedule{}}
}

func (f *fakeScheduleStore) CreateSchedule(_ context.Context, sch store.Schedule) (store.Schedule, error) {
	f.schedules[sch.ID] = sch
	return sch, nil
}

func (f *fakeScheduleStore) ListSchedulesByServer(_ context.Context, serverID string) ([]store.Schedule, error) {
	var out []store.Schedule
	for _, s := range f.schedules {
		if s.ServerID == serverID {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeScheduleStore) GetSchedule(_ context.Context, id string) (store.Schedule, error) {
	s, ok := f.schedules[id]
	if !ok {
		return store.Schedule{}, status.Errorf(codes.NotFound, "schedule not found")
	}
	return s, nil
}

func (f *fakeScheduleStore) DeleteSchedule(_ context.Context, id string) error {
	f.deleteCount++
	f.deletedIDs = append(f.deletedIDs, id)
	delete(f.schedules, id)
	return nil
}

func (f *fakeScheduleStore) SetScheduleEnabled(_ context.Context, id string, enabled bool, nextRunAt time.Time) (store.Schedule, error) {
	s, ok := f.schedules[id]
	if !ok {
		return store.Schedule{}, status.Errorf(codes.NotFound, "schedule not found")
	}
	s.Enabled = enabled
	s.NextRunAt = nextRunAt
	f.schedules[id] = s
	return s, nil
}

func (f *fakeScheduleStore) RecordScheduleRun(_ context.Context, id string, lastRunAt time.Time, runStatus, errMsg string, nextRunAt time.Time) error {
	f.recordedRuns = append(f.recordedRuns, recordedRun{
		id:        id,
		lastRunAt: lastRunAt,
		status:    runStatus,
		errMsg:    errMsg,
		nextRunAt: nextRunAt,
	})
	if s, ok := f.schedules[id]; ok {
		s.LastStatus = runStatus
		s.LastError = errMsg
		t := lastRunAt
		s.LastRunAt = &t
		f.schedules[id] = s
	}
	return nil
}

// fakeScheduleRunner records the schedule passed to Run and returns canned results.
type fakeScheduleRunner struct {
	called []store.Schedule
	status string
	errMsg string
}

func (f *fakeScheduleRunner) Run(_ context.Context, s store.Schedule) (string, string) {
	f.called = append(f.called, s)
	if f.status == "" {
		return "ok", ""
	}
	return f.status, f.errMsg
}

// schedulesSvc wires a Service with fakeScheduleStore + fakeScheduleRunner.
func schedulesSvc(fc *fakeCache, ss *fakeScheduleStore, sr *fakeScheduleRunner) *Service {
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{},
		nil, &fakeAdmin{}, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetScheduleStore(ss)
	if sr != nil {
		svc.SetScheduleRunner(sr)
	}
	return svc
}

func TestCreateScheduleValidRestart(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	resp, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "restart",
		CronExpr: "0 * * * *",
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if resp.Kind != "restart" {
		t.Errorf("kind = %q, want restart", resp.Kind)
	}
	if !resp.Enabled {
		t.Error("want Enabled=true")
	}
	if resp.NextRunAt == "" {
		t.Error("NextRunAt must be set")
	}
	if len(ss.schedules) != 1 {
		t.Fatalf("store has %d schedules, want 1", len(ss.schedules))
	}
}

func TestCreateScheduleInvalidCron(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	_, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "restart",
		CronExpr: "not-a-cron",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid cron: want InvalidArgument, got %v", err)
	}
}

func TestCreateScheduleCommandEmpty(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	_, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "command",
		CronExpr: "0 * * * *",
		Command:  "   ",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty command: want InvalidArgument, got %v", err)
	}
}

func TestCreateScheduleCommandStop(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	_, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "command",
		CronExpr: "0 * * * *",
		Command:  "stop",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("stop command: want InvalidArgument, got %v", err)
	}

	// Also test /restart variant
	_, err = svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "command",
		CronExpr: "0 * * * *",
		Command:  "/restart",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("/restart command: want InvalidArgument, got %v", err)
	}
}

func TestCreateScheduleOverCap(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	// Seed 10 schedules.
	for i := 0; i < maxSchedulesPerServer; i++ {
		id := "sch-seed-" + string(rune('a'+i))
		ss.schedules[id] = store.Schedule{
			ID:       id,
			ServerID: "s1",
			Kind:     "restart",
			CronExpr: "0 * * * *",
		}
	}
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	_, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "restart",
		CronExpr: "0 * * * *",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("over cap: want FailedPrecondition, got %v", err)
	}
}

func TestListServerSchedules(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	ss.schedules["sch1"] = store.Schedule{ID: "sch1", ServerID: "s1", Kind: "restart", CronExpr: "0 * * * *", Enabled: true}
	ss.schedules["sch2"] = store.Schedule{ID: "sch2", ServerID: "s1", Kind: "backup", CronExpr: "@daily", Enabled: false}
	// A schedule for a different server — should not appear.
	ss.schedules["other"] = store.Schedule{ID: "other", ServerID: "s2", Kind: "restart", CronExpr: "0 * * * *"}
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	resp, err := svc.ListServerSchedules(ctx, &pb.ListServerSchedulesRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(resp.Schedules) != 2 {
		t.Fatalf("list: got %d schedules, want 2", len(resp.Schedules))
	}
}

func TestDeleteScheduleAntiIDOR(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	fc.put("s2", "acct", "running")
	ss := newFakeScheduleStore()
	// Schedule belongs to s2, but request uses s1 as the server ID.
	ss.schedules["sch-foreign"] = store.Schedule{ID: "sch-foreign", ServerID: "s2", Kind: "restart", CronExpr: "0 * * * *"}
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	_, err := svc.DeleteSchedule(ctx, &pb.DeleteScheduleRequest{Id: "s1", ScheduleId: "sch-foreign"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("anti-IDOR delete: want NotFound, got %v", err)
	}
	// Store.Delete must NOT have been called.
	if ss.deleteCount != 0 {
		t.Fatalf("anti-IDOR: store.DeleteSchedule was called (count=%d)", ss.deleteCount)
	}
}

func TestDeleteScheduleOwn(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	ss.schedules["sch1"] = store.Schedule{ID: "sch1", ServerID: "s1", Kind: "restart", CronExpr: "0 * * * *"}
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	resp, err := svc.DeleteSchedule(ctx, &pb.DeleteScheduleRequest{Id: "s1", ScheduleId: "sch1"})
	if err != nil {
		t.Fatalf("delete own: %v", err)
	}
	// Returns refreshed list (empty now).
	if len(resp.Schedules) != 0 {
		t.Fatalf("list after delete: %d remaining", len(resp.Schedules))
	}
	if _, exists := ss.schedules["sch1"]; exists {
		t.Fatal("schedule still in store after delete")
	}
}

func TestSetScheduleEnabledRecomputesNext(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	// Seed a disabled schedule with a zero/old NextRunAt.
	oldNext := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	ss.schedules["sch1"] = store.Schedule{
		ID:        "sch1",
		ServerID:  "s1",
		Kind:      "restart",
		CronExpr:  "0 * * * *",
		Enabled:   false,
		NextRunAt: oldNext,
	}
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	resp, err := svc.SetScheduleEnabled(ctx, &pb.SetScheduleEnabledRequest{
		Id:         "s1",
		ScheduleId: "sch1",
		Enabled:    true,
	})
	if err != nil {
		t.Fatalf("SetScheduleEnabled: %v", err)
	}
	if !resp.Enabled {
		t.Error("response Enabled should be true")
	}
	// Next must have been recomputed to a time after now (not the old 2020 value).
	if resp.NextRunAt == "" {
		t.Fatal("NextRunAt empty")
	}
	stored := ss.schedules["sch1"]
	if !stored.NextRunAt.After(oldNext) {
		t.Errorf("next not recomputed: stored NextRunAt=%v, oldNext=%v", stored.NextRunAt, oldNext)
	}
}

func TestSetScheduleEnabledAntiIDOR(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	fc.put("s2", "acct", "running")
	ss := newFakeScheduleStore()
	ss.schedules["sch-foreign"] = store.Schedule{ID: "sch-foreign", ServerID: "s2", Kind: "restart", CronExpr: "0 * * * *"}
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	_, err := svc.SetScheduleEnabled(ctx, &pb.SetScheduleEnabledRequest{
		Id:         "s1",
		ScheduleId: "sch-foreign",
		Enabled:    true,
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("anti-IDOR setEnabled: want NotFound, got %v", err)
	}
}

func TestRunScheduleNowCallsRunnerAndRecords(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	next := time.Now().Add(time.Hour).UTC()
	ss.schedules["sch1"] = store.Schedule{
		ID:        "sch1",
		ServerID:  "s1",
		Kind:      "restart",
		CronExpr:  "0 * * * *",
		Enabled:   true,
		NextRunAt: next,
	}
	runner := &fakeScheduleRunner{status: "ok"}
	svc := schedulesSvc(fc, ss, runner)
	ctx := ownerCtx("acct")

	resp, err := svc.RunScheduleNow(ctx, &pb.RunScheduleNowRequest{Id: "s1", ScheduleId: "sch1"})
	if err != nil {
		t.Fatalf("RunScheduleNow: %v", err)
	}
	// Runner must have been called.
	if len(runner.called) != 1 {
		t.Fatalf("runner not called: len=%d", len(runner.called))
	}
	if runner.called[0].ID != "sch1" {
		t.Errorf("runner called with wrong schedule: %q", runner.called[0].ID)
	}
	// RecordScheduleRun must have been recorded.
	if len(ss.recordedRuns) != 1 {
		t.Fatalf("RecordScheduleRun not called: len=%d", len(ss.recordedRuns))
	}
	rec := ss.recordedRuns[0]
	if rec.id != "sch1" {
		t.Errorf("recorded id = %q", rec.id)
	}
	if rec.status != "ok" {
		t.Errorf("recorded status = %q, want ok", rec.status)
	}
	// next_run_at must be unchanged (run-now doesn't shift the schedule).
	if !rec.nextRunAt.Equal(next) {
		t.Errorf("nextRunAt shifted: got %v, want %v", rec.nextRunAt, next)
	}
	// Response should have the last_status set.
	if resp.LastStatus != "ok" {
		t.Errorf("resp.LastStatus = %q, want ok", resp.LastStatus)
	}
}

func TestRunScheduleNowAntiIDOR(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	fc.put("s2", "acct", "running")
	ss := newFakeScheduleStore()
	ss.schedules["sch-foreign"] = store.Schedule{ID: "sch-foreign", ServerID: "s2", Kind: "restart", CronExpr: "0 * * * *"}
	runner := &fakeScheduleRunner{}
	svc := schedulesSvc(fc, ss, runner)
	ctx := ownerCtx("acct")

	_, err := svc.RunScheduleNow(ctx, &pb.RunScheduleNowRequest{Id: "s1", ScheduleId: "sch-foreign"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("anti-IDOR runNow: want NotFound, got %v", err)
	}
	if len(runner.called) != 0 {
		t.Fatal("runner should not be called for foreign schedule")
	}
}

func TestScheduleNonOwner(t *testing.T) {
	fc := newFakeCache()
	// s1 belongs to "alice", but request comes from "bob".
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "alice", State: "running"}
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("bob")

	_, err := svc.ListServerSchedules(ctx, &pb.ListServerSchedulesRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("non-owner list: want NotFound, got %v", err)
	}
}

func TestCreateScheduleCommandKindValidCommand(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	resp, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "command",
		CronExpr: "0 * * * *",
		Command:  "  say hello  ",
	})
	if err != nil {
		t.Fatalf("valid command: %v", err)
	}
	// Command must be trimmed in stored record.
	if resp.Command != "say hello" {
		t.Errorf("stored command = %q, want %q", resp.Command, "say hello")
	}
}

func TestCreateScheduleLeadingSlashRejected(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	_, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "command",
		CronExpr: "0 * * * *",
		Command:  "/say hello",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("leading slash: want InvalidArgument, got %v", err)
	}
	// store.CreateSchedule must NOT have been called.
	if len(ss.schedules) != 0 {
		t.Fatalf("store should be empty, got %d schedules", len(ss.schedules))
	}
}

func TestSetScheduleEnabledDisableKeepsNext(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	// Seed an enabled schedule with a known next_run_at.
	knownNext := time.Date(2099, 6, 1, 12, 0, 0, 0, time.UTC)
	ss.schedules["sch1"] = store.Schedule{
		ID:        "sch1",
		ServerID:  "s1",
		Kind:      "restart",
		CronExpr:  "0 * * * *",
		Enabled:   true,
		NextRunAt: knownNext,
	}
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	resp, err := svc.SetScheduleEnabled(ctx, &pb.SetScheduleEnabledRequest{
		Id:         "s1",
		ScheduleId: "sch1",
		Enabled:    false,
	})
	if err != nil {
		t.Fatalf("SetScheduleEnabled(disable): %v", err)
	}
	if resp.Enabled {
		t.Error("response Enabled should be false")
	}
	// next_run_at must remain unchanged — disable must not recompute.
	stored := ss.schedules["sch1"]
	if !stored.NextRunAt.Equal(knownNext) {
		t.Errorf("disable shifted next_run_at: got %v, want %v", stored.NextRunAt, knownNext)
	}
}

func TestCreateScheduleBackupIgnoresCommand(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	ss := newFakeScheduleStore()
	svc := schedulesSvc(fc, ss, nil)
	ctx := ownerCtx("acct")

	resp, err := svc.CreateSchedule(ctx, &pb.CreateScheduleRequest{
		Id:       "s1",
		Kind:     "backup",
		CronExpr: "@daily",
		Command:  "this-is-ignored",
	})
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	// Command must be stored as empty for non-command kinds.
	if resp.Command != "" {
		t.Errorf("backup stored command = %q, want empty", resp.Command)
	}
}
