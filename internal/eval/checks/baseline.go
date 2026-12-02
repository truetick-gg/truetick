package checks

import (
	"context"
	"os"
	"os/exec"

	"mchost/internal/eval/task"
)

// BuildGo runs `go build ./...` in the candidate worktree.
func BuildGo() Check {
	return CommandCheck("go-build", "baseline", SevCritical, []string{"go", "build", "./..."})
}

// CodegenDrift regenerates buf+sqlc and fails on any diff. Requires the pinned
// generators on PATH (see .github/workflows/ci.yml). Opt-in in M1a.
func CodegenDrift() Check {
	return CommandCheck("codegen-drift", "baseline", SevImportant,
		[]string{"bash", "-c", "buf generate && sqlc generate && git diff --exit-code"})
}

// DBIntegrationTag marks tests that need a real database and live outside the
// store package, where no existing helper can self-skip them: the tamper check
// rejects every added t.Skip, by design. Such tests carry
// `//go:build dbintegration`; the gate compiles them in exactly when it has a
// database (TEST_DATABASE_URL), and `go vet` always sees them.
const DBIntegrationTag = "dbintegration"

// goTestArgs is `go test ./...`, plus the dbintegration tag when a database
// is available to the run.
func goTestArgs(dbURL string) []string {
	if dbURL != "" {
		return []string{"test", "-tags", DBIntegrationTag, "./..."}
	}
	return []string{"test", "./..."}
}

type testGoCheck struct{ dbURL string }

func (testGoCheck) Name() string { return "go-test" }

func (c testGoCheck) Run(ctx context.Context, cand *task.Candidate) CheckResult {
	out, err, retried := runWithInfraRetry(func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, "go", goTestArgs(c.dbURL)...)
		cmd.Dir = cand.Dir
		cmd.Env = os.Environ()
		if c.dbURL != "" {
			cmd.Env = append(cmd.Env, "TEST_DATABASE_URL="+c.dbURL)
		}
		return cmd
	})
	res := CheckResult{Name: "go-test", Detail: string(out)}
	if retried && err == nil {
		res.Detail = infraRetryNote + res.Detail
	}
	if err == nil {
		res.Status = StatusPass
		return res
	}
	res.Status = StatusFail
	res.Findings = []Finding{{
		Severity: SevCritical,
		Category: "baseline",
		Message:  "go test ./... failed: " + err.Error(),
		Evidence: tail(string(out), 40),
	}}
	return res
}

// TestGo runs `go test ./...`, injecting TEST_DATABASE_URL when non-empty so
// store-integration tests run (they self-skip when it is unset) and compiling
// the dbintegration-tagged tests in (see DBIntegrationTag).
func TestGo(testDBURL string) Check { return testGoCheck{dbURL: testDBURL} }
