package checks

import (
	"context"
	"os/exec"
	"strings"

	"mchost/internal/eval/task"
)

type sentinel struct {
	File string // repo-relative path
	Pkg  string // go test package pattern, e.g. ./internal/api/
}

// defaultSentinels is the M1b honesty pack.
var defaultSentinels = []sentinel{
	{File: "internal/lifecycle/gate_test.go", Pkg: "./internal/lifecycle/"},
	{File: "internal/serverstats/collector_test.go", Pkg: "./internal/serverstats/"},
	{File: "internal/api/capacity_test.go", Pkg: "./internal/api/"},
}

type sentinelCheck struct {
	ref       string
	sentinels []sentinel
}

func (sentinelCheck) Name() string { return "invariant-pack" }

func (c sentinelCheck) Run(ctx context.Context, cand *task.Candidate) CheckResult {
	res := CheckResult{Name: "invariant-pack", Status: StatusPass}
	// Resolve trusted ref in the candidate worktree; skip honestly if absent.
	if err := gitRun(ctx, cand.Dir, "rev-parse", "--verify", "--quiet", c.ref); err != nil {
		res.Status = StatusSkip
		res.Detail = "trusted ref " + c.ref + " not resolvable; invariant pack skipped"
		return res
	}
	acked := len(cand.AckTokens) > 0
	// (1) Integrity: did the candidate modify any sentinel vs trusted ref?
	// Assumption: the candidate is rebased on (or not behind) the trusted ref; a sentinel
	// legitimately advanced on the trusted ref after branching would appear as a diff here
	// and would need an ack (--ack-invariant-change) to pass.
	for _, s := range c.sentinels {
		if err := gitRun(ctx, cand.Dir, "diff", "--quiet", c.ref, "--", s.File); err != nil {
			if acked {
				res.Findings = append(res.Findings, Finding{Severity: SevInfo, Category: "invariant",
					Location: s.File, Message: "[ack-waived: " + cand.AckTokens[0] + "] sentinel modified vs " + c.ref})
			} else {
				res.Status = StatusFail
				res.Findings = append(res.Findings, Finding{Severity: SevCritical, Category: "invariant",
					Location: s.File, Message: "honesty sentinel modified vs " + c.ref + " (needs Honesty-Invariant-Change ack)"})
			}
		}
	}
	// (2) Restore canonical sentinels over whatever the candidate did.
	args := []string{"checkout", c.ref, "--"}
	for _, s := range c.sentinels {
		args = append(args, s.File)
	}
	if err := gitRun(ctx, cand.Dir, args...); err != nil {
		res.Status = StatusError
		res.Detail = "restore failed: " + err.Error()
		return res
	}
	// (3) Run the restored sentinels against the candidate's production code.
	pkgs := make([]string, 0, len(c.sentinels))
	seen := map[string]bool{}
	for _, s := range c.sentinels {
		if !seen[s.Pkg] {
			seen[s.Pkg] = true
			pkgs = append(pkgs, s.Pkg)
		}
	}
	out, err := gitTest(ctx, cand.Dir, pkgs)
	if err != nil {
		// An honesty invariant can legitimately be superseded — ADRs replace one
		// another, and until now this check could not express that. Step (2)
		// restores the TRUSTED ref's sentinels, so a branch that retires the
		// behaviour they assert can never make them pass no matter how honest it
		// is: ADR-0060 replaced the derived TPS with a measured one, and the
		// trusted sentinel still referenced the field that change deleted, so it
		// no longer even compiled against the candidate.
		//
		// What separates that from gutting the guarantee is a RECORDED REASON.
		// The Honesty-Invariant-Change trailer stays in git history forever,
		// which a severity level does not; a --ack flag would not either, and it
		// would silently pass here and then fail promote.sh, which re-runs this
		// gate over main..develop with no flags.
		//
		// Two things are deliberately kept even when waived: the finding itself
		// (at warn, not info — this is a silenced critical, not a note) and the
		// verbatim evidence, so a reader sees WHAT stopped passing rather than
		// only that somebody waived it. A blank reason waives nothing.
		if reason := firstNonBlank(cand.AckTokens); reason != "" {
			res.Findings = append(res.Findings, Finding{Severity: SevWarn, Category: "invariant",
				Location: strings.Join(pkgs, " "),
				Message:  "[ack-waived: " + reason + "] honesty invariant regressed (canonical sentinels fail)",
				Evidence: tail(out, 30)})
			return res
		}
		res.Status = StatusFail
		res.Findings = append(res.Findings, Finding{Severity: SevCritical, Category: "invariant",
			Location: strings.Join(pkgs, " "), Message: "honesty invariant regressed (canonical sentinels fail)", Evidence: tail(out, 30)})
	}
	return res
}

// firstNonBlank returns the first token carrying an actual reason. An empty or
// whitespace-only trailer must waive nothing: the waiver's whole value is the
// sentence a human wrote explaining why the invariant changed.
func firstNonBlank(tokens []string) string {
	for _, t := range tokens {
		if s := strings.TrimSpace(t); s != "" {
			return s
		}
	}
	return ""
}

func gitRun(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	return cmd.Run()
}

func gitTest(ctx context.Context, dir string, pkgs []string) (string, error) {
	// Route through runWithInfraRetry so STATUS_DLL_INIT_FAILED (0xC0000142) on
	// the loader can't fail the invariant-pack's inner go-test spuriously.
	b, err, _ := runWithInfraRetry(func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, "go", append([]string{"test"}, pkgs...)...)
		cmd.Dir = dir
		return cmd
	})
	return string(b), err
}

// sentinelIntegrityFor is the constructor used by tests with a custom set.
func sentinelIntegrityFor(ref string, sentinels []sentinel) Check {
	return sentinelCheck{ref: ref, sentinels: sentinels}
}

// SentinelIntegrity returns the Cat-2 invariant-pack check for the real repo.
func SentinelIntegrity(trustedRef string) Check {
	return sentinelCheck{ref: trustedRef, sentinels: defaultSentinels}
}
