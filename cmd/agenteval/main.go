// Command agenteval runs the deterministic verification gate over a change.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"mchost/internal/eval/checks"
	"mchost/internal/eval/report"
	"mchost/internal/eval/task"
)

func main() { os.Exit(run(os.Args)) }

func run(args []string) int {
	if len(args) < 2 || args[1] != "gate" {
		fmt.Fprintln(os.Stderr, "usage: agenteval gate [--worktree dir] [--diff base..head] [--branch name] [--json] [--db URL] [--trusted-ref ref] [--ack-invariant-change reason] [--ack-test-oracle reason]")
		return 2
	}
	fs := flag.NewFlagSet("gate", flag.ExitOnError)
	worktree := fs.String("worktree", ".", "repo dir for uncommitted-change mode")
	diff := fs.String("diff", "", "base..head range")
	branch := fs.String("branch", "", "branch to verify against main")
	asJSON := fs.Bool("json", false, "emit JSON instead of markdown")
	db := fs.String("db", os.Getenv("TEST_DATABASE_URL"), "TEST_DATABASE_URL for store-integration tests")
	trustedRef := fs.String("trusted-ref", "main", "canonical ref for sentinel restore/integrity")
	ack := fs.String("ack-invariant-change", "", "acknowledge an intentional honesty-invariant/harness change (worktree mode)")
	ackOracle := fs.String("ack-test-oracle", "", "acknowledge an intentional test-oracle change: an assertion removed from a test because the rule it enforced was reversed (worktree mode)")
	fs.Parse(args[2:]) //nolint:errcheck // ExitOnError

	ctx := context.Background()
	cand, err := buildCandidate(ctx, *worktree, *diff, *branch)
	if err != nil {
		fmt.Fprintln(os.Stderr, "candidate:", err)
		return 2
	}
	defer cand.Close()

	applyAck(cand, *ack)
	applyOracleAck(cand, *ackOracle)
	r := report.Run(ctx, checks.DefaultGate(checks.GateConfig{TestDBURL: *db, TrustedRef: *trustedRef}), cand)
	if *asJSON {
		out, err := r.JSON()
		if err != nil {
			fmt.Fprintln(os.Stderr, "json:", err)
			return 2
		}
		fmt.Println(string(out))
	} else {
		fmt.Print(r.Markdown())
	}
	return r.ExitCode()
}

// applyAck appends a non-empty CLI ack reason to the candidate's ack tokens
// (worktree mode has no commit trailer to carry it).
func applyAck(cand *task.Candidate, reason string) {
	if reason != "" {
		cand.AckTokens = append(cand.AckTokens, reason)
	}
}

// applyOracleAck appends a non-empty CLI test-oracle-change reason to the
// candidate's oracle tokens (worktree mode has no commit trailer to carry
// it). Mirrors applyAck but targets OracleTokens, which waives only
// assertion-removal findings (see task.Candidate.OracleTokens).
func applyOracleAck(cand *task.Candidate, reason string) {
	if reason != "" {
		cand.OracleTokens = append(cand.OracleTokens, reason)
	}
}

// buildCandidate selects the materialization mode from flags.
func buildCandidate(ctx context.Context, repoDir, diff, branch string) (*task.Candidate, error) {
	switch {
	case branch != "":
		return task.FromBranch(ctx, repoDir, branch)
	case diff != "":
		parts := strings.SplitN(diff, "..", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("--diff must be base..head, got %q", diff)
		}
		return task.FromDiff(ctx, repoDir, parts[0], parts[1])
	default:
		return task.FromWorktree(ctx, repoDir)
	}
}
