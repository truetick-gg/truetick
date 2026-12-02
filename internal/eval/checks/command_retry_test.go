package checks

import (
	"errors"
	"os/exec"
	"testing"
)

// failCmd builds a command that exits non-zero with a NON-infra code (a real
// build failure, exit 1) — portable across platforms.
func failCmd() *exec.Cmd { return exec.Command("go", "run", "./does-not-exist-xyz") }

// okCmd builds a command that exits zero — portable.
func okCmd() *exec.Cmd { return exec.Command("go", "version") }

func TestIsInfraFlake(t *testing.T) {
	if isInfraFlake(nil) {
		t.Error("nil err classified as infra flake")
	}
	if isInfraFlake(errors.New("boom")) {
		t.Error("plain error classified as infra flake")
	}
	// A real non-zero exit (build failure) must NOT be treated as an infra flake.
	err := failCmd().Run()
	if err == nil {
		t.Fatal("expected non-nil err from failing command")
	}
	if isInfraFlake(err) {
		t.Errorf("real build failure classified as infra flake (err: %v)", err)
	}
}

func TestRunWithInfraRetryRealFailureNotRetried(t *testing.T) {
	calls := 0
	mk := func() *exec.Cmd {
		calls++
		return failCmd()
	}
	_, err, retried := runWithInfraRetry(mk)
	if err == nil {
		t.Fatal("want non-nil err on real failure")
	}
	if retried {
		t.Error("real failure was retried; want no retry")
	}
	if calls != 1 {
		t.Errorf("mk called %d times, want 1 (no retry on real failure)", calls)
	}
}

func TestRunWithInfraRetrySuccessNotRetried(t *testing.T) {
	calls := 0
	mk := func() *exec.Cmd {
		calls++
		return okCmd()
	}
	_, err, retried := runWithInfraRetry(mk)
	if err != nil {
		t.Fatalf("want nil err on success, got %v", err)
	}
	if retried {
		t.Error("success path reported a retry")
	}
	if calls != 1 {
		t.Errorf("mk called %d times, want 1", calls)
	}
}
