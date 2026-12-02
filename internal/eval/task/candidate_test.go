package task

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// initRepo creates a tiny git repo with two commits and returns its dir.
// HEAD adds b.txt on top of base which has a.txt.
func initRepo(t *testing.T) (dir, base, head string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q")
	run("config", "core.autocrlf", "false")
	run("config", "user.email", "t@t.t")
	run("config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "base")
	base = trim(run("rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "b.txt")
	run("commit", "-q", "-m", "head")
	head = trim(run("rev-parse", "HEAD"))
	return dir, base, head
}

func trim(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r' || s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s
}

func TestFromDiffMaterializesAndCleansUp(t *testing.T) {
	dir, base, head := initRepo(t)
	c, err := FromDiff(context.Background(), dir, base, head)
	if err != nil {
		t.Fatalf("FromDiff: %v", err)
	}
	// The materialized worktree must contain head's file.
	if _, err := os.Stat(filepath.Join(c.Dir, "b.txt")); err != nil {
		t.Errorf("expected b.txt in materialized worktree: %v", err)
	}
	if len(c.Files) != 1 || c.Files[0].Path != "b.txt" || c.Files[0].Status != "A" {
		t.Errorf("Files = %+v, want one added b.txt", c.Files)
	}
	tmp := c.Dir
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("temp worktree not removed: %v", err)
	}
}

func TestFromWorktreeAppliesUncommitted(t *testing.T) {
	dir, _, _ := initRepo(t)
	// Make an uncommitted change.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a-changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := FromWorktree(context.Background(), dir)
	if err != nil {
		t.Fatalf("FromWorktree: %v", err)
	}
	defer c.Close()
	got, err := os.ReadFile(filepath.Join(c.Dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a-changed\n" {
		t.Errorf("materialized a.txt = %q, want the uncommitted content", string(got))
	}
	if len(c.Files) != 1 || c.Files[0].Path != "a.txt" {
		t.Errorf("Files = %+v, want one modified a.txt", c.Files)
	}
}

func TestFromBranch(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}

	// Init repo and ensure default branch is named "main".
	run("init", "-q")
	run("config", "core.autocrlf", "false")
	run("config", "user.email", "t@t.t")
	run("config", "user.name", "t")

	// Create base commit on main.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "base")
	// Rename to main if git defaulted to master.
	run("branch", "-m", "main")

	// Create feature branch with one extra commit.
	run("checkout", "-q", "-b", "feat")
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "feature.txt")
	run("commit", "-q", "-m", "feat: add feature")

	c, err := FromBranch(context.Background(), dir, "feat")
	if err != nil {
		t.Fatalf("FromBranch: %v", err)
	}

	// (a) Files contains feature.txt.
	found := false
	for _, f := range c.Files {
		if f.Path == "feature.txt" {
			found = true
		}
	}
	if !found {
		t.Errorf("Files = %+v, want feature.txt", c.Files)
	}

	// (b) Materialized dir exists and contains feature.txt.
	if _, err := os.Stat(filepath.Join(c.Dir, "feature.txt")); err != nil {
		t.Errorf("expected feature.txt in materialized dir %s: %v", c.Dir, err)
	}

	// (c) Close removes the temp dir.
	tmp := c.Dir
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("temp worktree not removed after Close: %v", err)
	}
}
