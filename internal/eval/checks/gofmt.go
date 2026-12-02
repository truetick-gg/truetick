package checks

import (
	"bytes"
	"context"
	"go/format"
	"os"
	"path/filepath"

	"mchost/internal/eval/task"
)

type goFmtCheck struct{}

func (goFmtCheck) Name() string { return "gofmt" }

func (goFmtCheck) Run(ctx context.Context, cand *task.Candidate) CheckResult {
	res := CheckResult{Name: "gofmt", Status: StatusPass}
	for _, rel := range cand.ChangedGoFiles() {
		raw, err := os.ReadFile(filepath.Join(cand.Dir, rel))
		if err != nil {
			continue // deleted/unreadable: not our concern here
		}
		// Normalize CRLF->LF so a CRLF checkout (core.autocrlf=true) is not
		// reported as unformatted.
		norm := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		formatted, err := format.Source(norm)
		if err != nil {
			// Not valid Go to gofmt; go build/vet will surface the real error.
			continue
		}
		if !bytes.Equal(norm, formatted) {
			res.Status = StatusFail
			res.Findings = append(res.Findings, Finding{
				Severity: SevImportant,
				Category: "hole",
				Location: rel,
				Message:  "file is not gofmt-clean",
			})
		}
	}
	return res
}

// GoFmtChanged checks that changed .go files are gofmt-clean (CRLF-tolerant).
func GoFmtChanged() Check { return goFmtCheck{} }
