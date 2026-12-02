package checks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/eval/task"
)

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGoFmtFlagsUnformatted(t *testing.T) {
	dir := t.TempDir()
	// Badly formatted (extra spaces / no gofmt alignment) but valid Go.
	writeFile(t, dir, "bad.go", "package p\nfunc  F( ){\n}\n")
	cand := &task.Candidate{Dir: dir, Files: []task.FileChange{{Status: "A", Path: "bad.go"}}}
	res := GoFmtChanged().Run(context.Background(), cand)
	if res.Status != StatusFail {
		t.Fatalf("Status = %q, want fail", res.Status)
	}
	if len(res.Findings) != 1 || res.Findings[0].Location != "bad.go" {
		t.Fatalf("Findings = %+v, want one for bad.go", res.Findings)
	}
}

func TestGoFmtAcceptsCRLFWhenOtherwiseFormatted(t *testing.T) {
	dir := t.TempDir()
	// gofmt-clean content but with CRLF line endings (core.autocrlf=true case).
	writeFile(t, dir, "ok.go", "package p\r\n\r\nfunc F() {}\r\n")
	cand := &task.Candidate{Dir: dir, Files: []task.FileChange{{Status: "A", Path: "ok.go"}}}
	res := GoFmtChanged().Run(context.Background(), cand)
	if res.Status != StatusPass {
		t.Fatalf("Status = %q, want pass (CRLF must not trip gofmt); findings=%+v", res.Status, res.Findings)
	}
}
