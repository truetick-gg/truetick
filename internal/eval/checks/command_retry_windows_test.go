//go:build windows

package checks

import (
	"os/exec"
	"strconv"
	"testing"
)

// exitCmd builds a Windows command that exits with the given code. `cmd /c exit
// N` sets the process exit status to N as a DWORD, so `ExitCode()` reads it back
// exactly (verified: 3221225794 round-trips). This is how the retry tests
// reproduce the 0xC0000142 infra flake without depending on the real flake — and
// the infra code only survives a process exit on Windows (POSIX masks to 8 bits),
// which is also the only platform the gate runs on, so these tests are
// build-constrained to windows rather than skipped at runtime.
func exitCmd(code int) func() *exec.Cmd {
	return func() *exec.Cmd {
		return exec.Command("cmd", "/c", "exit "+strconv.Itoa(code))
	}
}

func TestRunWithInfraRetryFlakeIsRetried(t *testing.T) {
	calls := 0
	mk := func() *exec.Cmd {
		calls++
		if calls == 1 {
			return exitCmd(infraExitCode)() // first attempt: infra flake
		}
		return exitCmd(0)() // retry: clean
	}
	_, err, retried := runWithInfraRetry(mk)
	if err != nil {
		t.Fatalf("retry after infra flake should succeed, got %v", err)
	}
	if !retried {
		t.Error("infra flake was not retried")
	}
	if calls != 2 {
		t.Errorf("mk called %d times, want 2 (one flake + one retry)", calls)
	}
}

// TestRunWithInfraRetryPersistentFlakeStillFails is the gate's load-bearing
// safety case: a flake on BOTH attempts must still surface as a failure — the
// retry is single-shot, never a loop that could mask a persistent problem.
func TestRunWithInfraRetryPersistentFlakeStillFails(t *testing.T) {
	calls := 0
	mk := func() *exec.Cmd {
		calls++
		return exitCmd(infraExitCode)() // flakes on every attempt
	}
	_, err, retried := runWithInfraRetry(mk)
	if err == nil {
		t.Fatal("persistent infra flake returned nil err; gate would wrongly pass")
	}
	if !isInfraFlake(err) {
		t.Errorf("final err should still be the infra ExitError, got %v", err)
	}
	if !retried {
		t.Error("retried flag false on a persistent flake")
	}
	if calls != 2 {
		t.Errorf("mk called %d times, want exactly 2 (one retry, no loop)", calls)
	}
}
