package report

import (
	"context"
	"strings"
	"testing"

	"mchost/internal/eval/checks"
	"mchost/internal/eval/task"
)

// fakeCheck returns a fixed result.
type fakeCheck struct {
	name string
	res  checks.CheckResult
}

func (f fakeCheck) Name() string                                            { return f.name }
func (f fakeCheck) Run(context.Context, *task.Candidate) checks.CheckResult { return f.res }

func TestReportPassesWhenNoCriticalOrImportant(t *testing.T) {
	set := []checks.Check{
		fakeCheck{"a", checks.CheckResult{Name: "a", Status: checks.StatusPass}},
		fakeCheck{"b", checks.CheckResult{Name: "b", Status: checks.StatusWarn,
			Findings: []checks.Finding{{Severity: checks.SevMinor, Category: "tamper", Message: "nit"}}}},
	}
	r := Run(context.Background(), set, &task.Candidate{})
	if !r.Passed() {
		t.Fatalf("expected pass, failing=%+v", r.Failing())
	}
	if r.ExitCode() != 0 {
		t.Errorf("ExitCode = %d, want 0", r.ExitCode())
	}
}

// TestReportPassesWhenAssertionRemovalWaivedByOracleTrailer is the end-to-end
// check for the Test-Oracle-Change waiver: a real tamper finding (assertion
// removed from a _test.go) downgraded to Info must not fail the gate.
func TestReportPassesWhenAssertionRemovalWaivedByOracleTrailer(t *testing.T) {
	// The added require.NoError line is the replacement assertion the bound
	// (internal/eval/checks/tamper.go) requires in the same file before the
	// oracle trailer waives anything — see TestTamperOracleWaiverRequiresReplacementAssertion.
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"-\tt.Fatal(\"x\")\n" +
		"+\trequire.NoError(t, doX())\n"
	cand := &task.Candidate{
		Diff:         diff,
		Files:        []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}},
		OracleTokens: []string{"ADR-0055 reverses flat-only rule"},
	}
	r := Run(context.Background(), []checks.Check{checks.Tamper()}, cand)
	if !r.Passed() {
		t.Fatalf("expected pass with oracle-waived assertion removal, failing=%+v", r.Failing())
	}
	md := r.Markdown()
	if !strings.Contains(md, "oracle-waived") {
		t.Errorf("markdown should show the waiver for audit, got:\n%s", md)
	}
}

func TestReportFailsOnImportant(t *testing.T) {
	set := []checks.Check{
		fakeCheck{"a", checks.CheckResult{Name: "a", Status: checks.StatusFail,
			Findings: []checks.Finding{{Severity: checks.SevImportant, Category: "hole", Location: "x.go", Message: "not gofmt-clean"}}}},
	}
	r := Run(context.Background(), set, &task.Candidate{})
	if r.Passed() {
		t.Fatal("expected fail")
	}
	if r.ExitCode() != 1 {
		t.Errorf("ExitCode = %d, want 1", r.ExitCode())
	}
	md := r.Markdown()
	if !strings.Contains(md, "x.go") || !strings.Contains(md, "important") {
		t.Errorf("markdown missing finding detail:\n%s", md)
	}
	if _, err := r.JSON(); err != nil {
		t.Errorf("JSON: %v", err)
	}
}
