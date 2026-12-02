package main

import (
	"context"
	"testing"
	"time"

	"mchost/internal/lifecycle"
)

type fakeEngine struct{ started, stopped int }

func (e *fakeEngine) Create(context.Context, lifecycle.ContainerSpec) error { return nil }
func (e *fakeEngine) Remove(context.Context, string) error                  { return nil }
func (e *fakeEngine) Start(context.Context, string) error                   { e.started++; return nil }
func (e *fakeEngine) Stop(context.Context, string) error                    { e.stopped++; return nil }
func (e *fakeEngine) Status(context.Context, string) (lifecycle.ContainerStatus, error) {
	return lifecycle.ContainerStopped, nil
}
func (e *fakeEngine) Wait(context.Context, string) (int64, error)       { return 0, nil }
func (e *fakeEngine) Logs(context.Context, string, int) (string, error) { return "", nil }
func (e *fakeEngine) TailLogs(_ context.Context, _ string, since string, _ int) ([]string, string, bool, error) {
	return nil, since, true, nil
}
func (e *fakeEngine) Env(context.Context, string) (map[string]string, error) { return nil, nil }
func (e *fakeEngine) HostPort(context.Context, string, int) (int, error)     { return 0, nil }
func (e *fakeEngine) Stats(context.Context, string) (lifecycle.ContainerStats, error) {
	return lifecycle.ContainerStats{}, nil
}
func (e *fakeEngine) CPUResources(context.Context, string) (float64, int64, error)  { return 0, 0, nil }
func (e *fakeEngine) UpdateResources(context.Context, string, float64, int64) error { return nil }
func (e *fakeEngine) SendToConsole(context.Context, string, string) error           { return nil }
func (e *fakeEngine) Rename(context.Context, string, string) error                  { return nil }
func (e *fakeEngine) Binds(context.Context, string) ([]string, error)               { return nil, nil }

type alwaysReady struct{}

func (alwaysReady) Ready(context.Context, string, bool) bool { return true }

type neverReady struct{}

func (neverReady) Ready(context.Context, string, bool) bool { return false }

func TestRunBenchmarkRecordsJoinedSamples(t *testing.T) {
	eng := &fakeEngine{}
	rec := runBenchmark(context.Background(), eng, alwaysReady{}, "mc", "127.0.0.1:25575", 3,
		time.Millisecond, 50*time.Millisecond)
	if rec.SuccessRate() != 1.0 {
		t.Fatalf("success = %v, want 1.0", rec.SuccessRate())
	}
	if eng.started != 3 || eng.stopped != 3 {
		t.Fatalf("expected 3 start/stop, got %d/%d", eng.started, eng.stopped)
	}
}

func TestRunBenchmarkTimesOutWhenNeverReady(t *testing.T) {
	rec := runBenchmark(context.Background(), &fakeEngine{}, neverReady{}, "mc", "127.0.0.1:25575", 2,
		time.Millisecond, 5*time.Millisecond)
	if rec.SuccessRate() != 0.0 {
		t.Fatalf("success = %v, want 0.0 (all timeouts)", rec.SuccessRate())
	}
}
