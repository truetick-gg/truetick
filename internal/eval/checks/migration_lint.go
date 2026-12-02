package checks

import (
	"context"
	"regexp"
	"strings"

	"mchost/internal/eval/task"
)

// destructiveSQL matches contract-phase DDL that must not ship in the same
// release as the code switch (docs/conventions/migrations.md).
var destructiveSQL = regexp.MustCompile(`(?i)\b(DROP\s+TABLE|DROP\s+COLUMN|RENAME\s+COLUMN|ALTER\s+TABLE\s+\S+\s+RENAME\b)`)

type migrationLint struct{}

func (migrationLint) Name() string { return "migration-lint" }

func (migrationLint) Run(ctx context.Context, cand *task.Candidate) CheckResult {
	res := CheckResult{Name: "migration-lint", Status: StatusPass}
	byPath := map[string]FileDiff{}
	for _, d := range ParseUnifiedDiff(cand.Diff) {
		byPath[d.Path] = d
	}
	acked := len(cand.AckTokens) > 0
	for _, fc := range cand.Files {
		if fc.Status == "D" ||
			!strings.HasPrefix(fc.Path, "internal/store/migrations/") ||
			!strings.HasSuffix(fc.Path, ".sql") {
			continue
		}
		d, ok := byPath[fc.Path]
		if !ok {
			continue
		}
		inDown := false
		for _, line := range d.Added {
			trimmed := strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(trimmed, "-- +goose Down"):
				inDown = true
			case strings.HasPrefix(trimmed, "-- +goose Up"):
				inDown = false
			}
			// Down sections legitimately drop what Up created; comments are not DDL.
			if inDown || strings.HasPrefix(trimmed, "--") {
				continue
			}
			code := line
			if i := strings.Index(code, "--"); i >= 0 {
				code = code[:i] // strip trailing comment ("--" inside string literals accepted as lint simplification)
			}
			if !destructiveSQL.MatchString(code) {
				continue
			}
			if acked {
				res.Findings = append(res.Findings, Finding{
					Severity: SevInfo, Category: "invariant", Location: fc.Path,
					Message:  "[ack-waived: " + cand.AckTokens[0] + "] destructive DDL in Up-migration",
					Evidence: trimmed,
				})
			} else {
				res.Status = StatusFail
				res.Findings = append(res.Findings, Finding{
					Severity: SevImportant, Category: "invariant", Location: fc.Path,
					Message: "destructive DDL in Up-migration breaks expand/contract " +
						"(docs/conventions/migrations.md): contract ships in a LATER release. " +
						"Intentional contract phase → ack with Honesty-Invariant-Change trailer.",
					Evidence: trimmed,
				})
			}
		}
	}
	return res
}

// MigrationLint flags contract-phase DDL (DROP/RENAME) added in Up-migrations.
func MigrationLint() Check { return migrationLint{} }
