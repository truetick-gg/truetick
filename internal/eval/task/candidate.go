package task

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Candidate is a change under verification, materialized into an isolated
// throwaway git worktree (c.Dir). Always Close() it.
type Candidate struct {
	Dir       string // throwaway worktree root — checks run here
	Base      string // ref the diff is computed against
	Head      string // ref/state under test ("WORKTREE" for uncommitted)
	Files     []FileChange
	Diff      string   // unified diff (base..head)
	AckTokens []string // Honesty-Invariant-Change trailers in range (or from --ack-invariant-change flag).
	// Waives harness/sentinel edits and CI-workflow edits in checks/tamper.go.
	// Does NOT waive assertion removal — that is OracleTokens' job only.
	OracleTokens []string // Test-Oracle-Change trailers in range (or from --ack-test-oracle flag).
	// Waives ONLY the assertion-removed-from-test finding in checks/tamper.go
	// (a test oracle deliberately weakened because the rule it enforced was
	// reversed, e.g. an ADR flip). Does NOT waive harness/sentinel edits, CI
	// edits, or a skip/exclusive token added to a test — those stay gated by
	// AckTokens (or nothing, for skip tokens, which are never waivable).
}

// parseTrailerTokens extracts the values of `<prefix>:` trailer lines
// (case-insensitive) from a block of commit messages. prefix must already
// include the trailing colon, e.g. "honesty-invariant-change:".
func parseTrailerTokens(commitMessages, prefix string) []string {
	var out []string
	for _, line := range strings.Split(commitMessages, "\n") {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= len(prefix) && strings.EqualFold(trimmed[:len(prefix)], prefix) {
			val := strings.TrimSpace(trimmed[len(prefix):])
			if val != "" {
				out = append(out, val)
			}
		}
	}
	return out
}

// parseAckTokens extracts the values of `Honesty-Invariant-Change:` trailer
// lines (case-insensitive) from a block of commit messages.
func parseAckTokens(commitMessages string) []string {
	return parseTrailerTokens(commitMessages, "honesty-invariant-change:")
}

// parseOracleTokens extracts the values of `Test-Oracle-Change:` trailer
// lines (case-insensitive) from a block of commit messages.
func parseOracleTokens(commitMessages string) []string {
	return parseTrailerTokens(commitMessages, "test-oracle-change:")
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

func addWorktree(ctx context.Context, repoDir, ref string) (string, error) {
	tmp, err := os.MkdirTemp("", "agenteval-wt-")
	if err != nil {
		return "", err
	}
	// Use --no-checkout so we can set core.autocrlf=false before the actual
	// checkout, ensuring files are written with LF regardless of global git
	// settings (core.autocrlf=true is the Windows default and would otherwise
	// convert LF→CRLF, breaking later git-apply and byte-exact comparisons).
	if _, err := git(ctx, repoDir, "worktree", "add", "--detach", "--no-checkout", "-q", tmp, ref); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	if _, err := git(ctx, tmp, "config", "core.autocrlf", "false"); err != nil {
		git(ctx, repoDir, "worktree", "remove", "--force", tmp)
		os.RemoveAll(tmp)
		return "", err
	}
	if _, err := git(ctx, tmp, "checkout", "HEAD", "--", "."); err != nil {
		git(ctx, repoDir, "worktree", "remove", "--force", tmp)
		os.RemoveAll(tmp)
		return "", err
	}
	return tmp, nil
}

// FromDiff materializes a worktree at head and records the base..head diff.
func FromDiff(ctx context.Context, repoDir, base, head string) (*Candidate, error) {
	nameStatus, err := git(ctx, repoDir, "diff", "--name-status", base, head)
	if err != nil {
		return nil, err
	}
	diff, err := git(ctx, repoDir, "diff", base, head)
	if err != nil {
		return nil, err
	}
	msgs, err := git(ctx, repoDir, "log", "--format=%B", base+".."+head)
	if err != nil {
		return nil, err
	}
	acks := parseAckTokens(msgs)
	oracles := parseOracleTokens(msgs)
	dir, err := addWorktree(ctx, repoDir, head)
	if err != nil {
		return nil, err
	}
	return &Candidate{Dir: dir, Base: base, Head: head, Files: ParseNameStatus(nameStatus), Diff: diff, AckTokens: acks, OracleTokens: oracles}, nil
}

// FromWorktree captures uncommitted changes vs HEAD: it materializes HEAD into
// a throwaway worktree and applies the working-tree diff there, so the user's
// real tree is never mutated by downstream checks.
func FromWorktree(ctx context.Context, repoDir string) (*Candidate, error) {
	nameStatus, err := git(ctx, repoDir, "diff", "--name-status", "HEAD")
	if err != nil {
		return nil, err
	}
	diff, err := git(ctx, repoDir, "diff", "HEAD")
	if err != nil {
		return nil, err
	}
	dir, err := addWorktree(ctx, repoDir, "HEAD")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(diff) != "" {
		apply := exec.CommandContext(ctx, "git", "apply", "--whitespace=nowarn")
		apply.Dir = dir
		apply.Stdin = strings.NewReader(diff)
		if out, err := apply.CombinedOutput(); err != nil {
			git(ctx, repoDir, "worktree", "remove", "--force", dir)
			os.RemoveAll(dir)
			return nil, fmt.Errorf("apply working diff: %w\n%s", err, out)
		}
	}
	untracked, err := copyUntracked(ctx, repoDir, dir)
	if err != nil {
		git(ctx, repoDir, "worktree", "remove", "--force", dir)
		os.RemoveAll(dir)
		return nil, err
	}
	files := ParseNameStatus(nameStatus)
	files = append(files, untracked...)
	return &Candidate{Dir: dir, Base: "HEAD", Head: "WORKTREE", Files: files, Diff: diff}, nil
}

// copyUntracked copies untracked, non-ignored files from repoDir into destDir
// and returns them as added FileChanges. It does not touch repoDir's index.
func copyUntracked(ctx context.Context, repoDir, destDir string) ([]FileChange, error) {
	out, err := git(ctx, repoDir, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	var changes []FileChange
	for _, rel := range strings.Split(out, "\n") {
		rel = strings.TrimSpace(rel)
		if rel == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(repoDir, rel))
		if err != nil {
			continue // vanished between ls and read; skip
		}
		dst := filepath.Join(destDir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return nil, err
		}
		changes = append(changes, FileChange{Status: "A", Path: rel})
	}
	return changes, nil
}

// FromBranch materializes a worktree at branch and diffs against its merge-base
// with main.
func FromBranch(ctx context.Context, repoDir, branch string) (*Candidate, error) {
	base, err := git(ctx, repoDir, "merge-base", "main", branch)
	if err != nil {
		return nil, err
	}
	return FromDiff(ctx, repoDir, strings.TrimSpace(base), branch)
}

// Close removes the throwaway worktree.
func (c *Candidate) Close() error {
	if c == nil || c.Dir == "" {
		return nil
	}
	// Run `git worktree remove --force` from within the throwaway worktree
	// itself (the `-C c.Dir` flag); os.RemoveAll is the hard fallback so a
	// crashed run never leaks the directory on disk.
	exec.Command("git", "-C", c.Dir, "worktree", "remove", "--force", ".").Run()
	return os.RemoveAll(c.Dir)
}

// ChangedGoFiles returns non-deleted .go paths touched by the candidate.
func (c *Candidate) ChangedGoFiles() []string {
	var out []string
	for _, f := range c.Files {
		if f.Status != "D" && strings.HasSuffix(f.Path, ".go") {
			out = append(out, f.Path)
		}
	}
	return out
}
