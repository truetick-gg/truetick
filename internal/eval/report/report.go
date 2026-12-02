// Package report aggregates CheckResults into a gate verdict and renders it.
package report

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"mchost/internal/eval/checks"
	"mchost/internal/eval/task"
)

// Report holds the collected results from a gate run.
type Report struct {
	Results []checks.CheckResult `json:"results"`
}

// Run executes every check against the candidate and collects the results.
func Run(ctx context.Context, set []checks.Check, cand *task.Candidate) Report {
	var r Report
	for _, c := range set {
		r.Results = append(r.Results, c.Run(ctx, cand))
	}
	return r
}

// Failing returns Critical+Important findings (the ones that fail the gate).
func (r Report) Failing() []checks.Finding {
	var out []checks.Finding
	for _, res := range r.Results {
		for _, f := range res.Findings {
			if f.Severity == checks.SevCritical || f.Severity == checks.SevImportant {
				out = append(out, f)
			}
		}
	}
	return out
}

// Passed reports true iff there are no Critical or Important findings.
func (r Report) Passed() bool {
	return len(r.Failing()) == 0
}

// ExitCode returns 0 if the gate passed, 1 otherwise.
func (r Report) ExitCode() int {
	if r.Passed() {
		return 0
	}
	return 1
}

// JSON serialises the report as indented JSON.
func (r Report) JSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

// Markdown returns a human-readable gate summary.
func (r Report) Markdown() string {
	var b strings.Builder
	verdict := "PASS"
	if !r.Passed() {
		verdict = "FAIL"
	}
	fmt.Fprintf(&b, "# agenteval gate: %s\n\n", verdict)
	for _, res := range r.Results {
		fmt.Fprintf(&b, "- **%s**: %s\n", res.Name, res.Status)
		for _, f := range res.Findings {
			loc := f.Location
			if loc != "" {
				loc = " (" + loc + ")"
			}
			fmt.Fprintf(&b, "  - [%s/%s]%s %s\n", f.Severity, f.Category, loc, f.Message)
		}
	}
	return b.String()
}
