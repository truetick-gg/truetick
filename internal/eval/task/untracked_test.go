package task

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFromWorktreeCoversUntracked(t *testing.T) {
	dir, _, _ := initRepo(t) // from candidate_test.go: inits repo with autocrlf=false + a.txt committed
	// Create an untracked new file (the common agent case).
	if err := os.WriteFile(filepath.Join(dir, "newpkg_file.go"), []byte("package newpkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := FromWorktree(context.Background(), dir)
	if err != nil {
		t.Fatalf("FromWorktree: %v", err)
	}
	defer c.Close()
	// The untracked file must be materialized in the throwaway worktree...
	if _, err := os.Stat(filepath.Join(c.Dir, "newpkg_file.go")); err != nil {
		t.Errorf("untracked file not materialized: %v", err)
	}
	// ...and recorded as an added change.
	found := false
	for _, f := range c.Files {
		if f.Path == "newpkg_file.go" && f.Status == "A" {
			found = true
		}
	}
	if !found {
		t.Errorf("untracked file not in Files: %+v", c.Files)
	}
}
