package checks

import (
	"context"
	"testing"

	"mchost/internal/eval/task"
)

func TestCommandCheckPass(t *testing.T) {
	c := CommandCheck("true-check", "baseline", SevCritical, []string{"go", "version"})
	res := c.Run(context.Background(), &task.Candidate{Dir: "."})
	if res.Status != StatusPass {
		t.Fatalf("Status = %q, want pass (detail: %s)", res.Status, res.Detail)
	}
	if len(res.Findings) != 0 {
		t.Errorf("expected no findings, got %+v", res.Findings)
	}
}

func TestCommandCheckFailEmitsFinding(t *testing.T) {
	// `go run` of a nonexistent path exits non-zero.
	c := CommandCheck("build", "baseline", SevCritical, []string{"go", "run", "./does-not-exist-xyz"})
	res := c.Run(context.Background(), &task.Candidate{Dir: "."})
	if res.Status != StatusFail {
		t.Fatalf("Status = %q, want fail", res.Status)
	}
	if len(res.Findings) != 1 || res.Findings[0].Severity != SevCritical {
		t.Fatalf("Findings = %+v, want one Critical", res.Findings)
	}
	if res.Findings[0].Category != "baseline" {
		t.Errorf("Category = %q, want baseline", res.Findings[0].Category)
	}
}
