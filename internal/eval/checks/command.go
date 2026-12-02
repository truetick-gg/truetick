package checks

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"strings"

	"mchost/internal/eval/task"
)

// infraExitCode is Windows STATUS_DLL_INIT_FAILED (0xC0000142). It is a
// loader/spawn failure that happens BEFORE the child process's main runs, so
// no build/test/vet work executed on that attempt — it is not a real check
// failure. It surfaces intermittently on the gate box under load; a retry on a
// quiet box always passes. Observed on every branch merged during 2026-07.
const infraExitCode = 3221225794 // 0xC0000142

// infraRetryNote prefixes CheckResult.Detail when a check passed only after an
// infra-flake retry, so the recovery is visible in the JSON report.
const infraRetryNote = "[recovered after one infra-flake retry: exit 3221225794 / 0xC0000142]\n"

// isInfraFlake reports whether err is a subprocess exit with the infra-flake
// code — the ONLY condition under which a check is retried. A real non-zero
// exit (test failure, vet finding, build error) never matches.
func isInfraFlake(err error) bool {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode() == infraExitCode
	}
	return false
}

// runWithInfraRetry runs the command built by mk and, if it exits with the
// infra-flake code, rebuilds a fresh command (an *exec.Cmd is single-use) and
// runs it exactly once more. Returns the final combined output and error plus
// whether a retry happened (for evidence). All three go subprocess checks route
// through this so the flake can't fail an otherwise-clean gate.
func runWithInfraRetry(mk func() *exec.Cmd) (out []byte, err error, retried bool) {
	out, err = mk().CombinedOutput()
	if err == nil || !isInfraFlake(err) {
		return out, err, false
	}
	// Log to stderr so a retry is visible in a normal merge-gate run (the
	// markdown report omits CheckResult.Detail); a rising retry rate is a signal
	// the gate box is overloaded.
	log.Printf("agenteval: infra flake (exit %d / 0xC0000142), retrying check once", infraExitCode)
	out, err = mk().CombinedOutput()
	return out, err, true
}

type commandCheck struct {
	name     string
	category string
	sev      Severity
	args     []string
}

func (c commandCheck) Name() string { return c.name }

func (c commandCheck) Run(ctx context.Context, cand *task.Candidate) CheckResult {
	out, err, retried := runWithInfraRetry(func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, c.args[0], c.args[1:]...)
		cmd.Dir = cand.Dir
		return cmd
	})
	res := CheckResult{Name: c.name, Detail: string(out)}
	if retried && err == nil {
		res.Detail = infraRetryNote + res.Detail
	}
	if err == nil {
		res.Status = StatusPass
		return res
	}
	res.Status = StatusFail
	res.Findings = []Finding{{
		Severity: c.sev,
		Category: c.category,
		Message:  c.name + " failed: " + err.Error(),
		Evidence: tail(string(out), 30),
	}}
	return res
}

// CommandCheck builds a Check that runs args in the candidate worktree and
// fails (with one Finding of sev) on non-zero exit.
func CommandCheck(name, category string, sev Severity, args []string) Check {
	return commandCheck{name: name, category: category, sev: sev, args: args}
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
