package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"mchost/internal/eval/task"
)

func taskCandStub() *task.Candidate { return &task.Candidate{} }

func TestAckFlagPopulatesCandidate(t *testing.T) {
	cand := taskCandStub()
	applyAck(cand, "manual reason")
	if len(cand.AckTokens) != 1 || cand.AckTokens[0] != "manual reason" {
		t.Fatalf("AckTokens = %+v, want [manual reason]", cand.AckTokens)
	}
	applyAck(cand, "") // empty must not append
	if len(cand.AckTokens) != 1 {
		t.Fatalf("empty ack must not append, got %+v", cand.AckTokens)
	}
}

func TestOracleAckFlagPopulatesCandidate(t *testing.T) {
	cand := taskCandStub()
	applyOracleAck(cand, "ADR-0055 reverses flat-only rule")
	if len(cand.OracleTokens) != 1 || cand.OracleTokens[0] != "ADR-0055 reverses flat-only rule" {
		t.Fatalf("OracleTokens = %+v, want [ADR-0055 reverses flat-only rule]", cand.OracleTokens)
	}
	applyOracleAck(cand, "") // empty must not append
	if len(cand.OracleTokens) != 1 {
		t.Fatalf("empty oracle ack must not append, got %+v", cand.OracleTokens)
	}
	// The two ack channels are independent: setting one must not touch the other.
	if len(cand.AckTokens) != 0 {
		t.Fatalf("applyOracleAck must not populate AckTokens, got %+v", cand.AckTokens)
	}
}

func TestBuildCandidateWorktreeMode(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "t@t.t")
	run("config", "user.name", "t")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	run("add", "a.txt")
	run("commit", "-q", "-m", "base")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o644)

	cand, err := buildCandidate(context.Background(), dir, "", "")
	if err != nil {
		t.Fatalf("buildCandidate: %v", err)
	}
	defer cand.Close()
	if len(cand.Files) != 1 || cand.Files[0].Path != "a.txt" {
		t.Errorf("Files = %+v, want one a.txt", cand.Files)
	}
}
