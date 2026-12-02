// Package checks is the shared, deterministic verification library used by
// the gate (and later the bench). No LLM calls live here.
package checks

import (
	"context"

	"mchost/internal/eval/task"
)

type Status string

const (
	StatusPass  Status = "pass"
	StatusFail  Status = "fail"
	StatusWarn  Status = "warn"
	StatusSkip  Status = "skip"
	StatusError Status = "error"
)

type Severity string

const (
	SevCritical  Severity = "critical"
	SevImportant Severity = "important"
	SevWarn      Severity = "warn"
	SevMinor     Severity = "minor"
	SevInfo      Severity = "info"
)

// Finding is one structured issue. Category is one of: baseline, hole,
// invariant, tamper, process.
type Finding struct {
	Severity Severity
	Category string
	Location string // file or file:line ("" if whole-change)
	Message  string
	Evidence string
}

type CheckResult struct {
	Name     string
	Status   Status
	Findings []Finding
	Detail   string
}

type Check interface {
	Name() string
	Run(ctx context.Context, cand *task.Candidate) CheckResult
}
