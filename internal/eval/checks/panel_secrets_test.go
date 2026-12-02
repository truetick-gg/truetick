package checks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/eval/task"
)

// writeCand builds a candidate dir with the given files and an allowlist.
func writeCand(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["web/public-env-allowlist.txt"] = "# test allowlist\nNEXT_PUBLIC_DISCORD_INVITE\nNEXT_PUBLIC_PADDLE_PRICE_\n"
	for path, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestPanelSecretsFlagsSecretInClientComponent(t *testing.T) {
	dir := writeCand(t, map[string]string{
		"web/components/Bad.tsx": "\"use client\";\nconst k = process.env.MCHOST_API_KEY;\n",
	})
	cand := &task.Candidate{
		Dir:   dir,
		Files: []task.FileChange{{Path: "web/components/Bad.tsx", Status: "A"}},
	}
	res := PanelSecrets().Run(context.Background(), cand)
	if res.Status != StatusFail || len(res.Findings) != 1 || res.Findings[0].Severity != SevCritical {
		t.Fatalf("res = %+v, want one Critical fail", res)
	}
}

func TestPanelSecretsAllowsSecretInServerCode(t *testing.T) {
	dir := writeCand(t, map[string]string{
		"web/lib/api.ts": "const k = process.env.MCHOST_API_KEY; // server-only module\n",
	})
	cand := &task.Candidate{
		Dir:   dir,
		Files: []task.FileChange{{Path: "web/lib/api.ts", Status: "M"}},
	}
	if res := PanelSecrets().Run(context.Background(), cand); res.Status != StatusPass {
		t.Fatalf("server-side secret flagged: %+v", res.Findings)
	}
}

func TestPanelSecretsFlagsUnlistedNextPublic(t *testing.T) {
	dir := writeCand(t, map[string]string{
		"web/app/page.tsx": "export default function P() { return <div>{process.env.NEXT_PUBLIC_TOTALLY_NEW}</div>; }\n",
	})
	diff := "diff --git a/web/app/page.tsx b/web/app/page.tsx\n" +
		"--- a/web/app/page.tsx\n+++ b/web/app/page.tsx\n@@ -1 +1 @@\n" +
		"+export default function P() { return <div>{process.env.NEXT_PUBLIC_TOTALLY_NEW}</div>; }\n"
	cand := &task.Candidate{
		Dir:   dir,
		Files: []task.FileChange{{Path: "web/app/page.tsx", Status: "M"}},
		Diff:  diff,
	}
	res := PanelSecrets().Run(context.Background(), cand)
	if res.Status != StatusFail || len(res.Findings) != 1 || res.Findings[0].Severity != SevImportant {
		t.Fatalf("res = %+v, want one Important fail", res)
	}
}

func TestPanelSecretsAllowsListedAndPrefixedNextPublic(t *testing.T) {
	dir := writeCand(t, map[string]string{
		"web/app/page.tsx": "const a = process.env.NEXT_PUBLIC_DISCORD_INVITE; const b = process.env.NEXT_PUBLIC_PADDLE_PRICE_5;\n",
	})
	diff := "diff --git a/web/app/page.tsx b/web/app/page.tsx\n" +
		"--- a/web/app/page.tsx\n+++ b/web/app/page.tsx\n@@ -1 +1 @@\n" +
		"+const a = process.env.NEXT_PUBLIC_DISCORD_INVITE; const b = process.env.NEXT_PUBLIC_PADDLE_PRICE_5;\n"
	cand := &task.Candidate{
		Dir:   dir,
		Files: []task.FileChange{{Path: "web/app/page.tsx", Status: "M"}},
		Diff:  diff,
	}
	if res := PanelSecrets().Run(context.Background(), cand); res.Status != StatusPass {
		t.Fatalf("allowlisted vars flagged: %+v", res.Findings)
	}
}

func TestPanelSecretsIgnoresNonWebAndDeleted(t *testing.T) {
	dir := writeCand(t, map[string]string{})
	cand := &task.Candidate{
		Dir: dir,
		Files: []task.FileChange{
			{Path: "internal/api/server.go", Status: "M"},
			{Path: "web/components/Gone.tsx", Status: "D"},
		},
	}
	if res := PanelSecrets().Run(context.Background(), cand); res.Status != StatusPass {
		t.Fatalf("res = %+v, want pass", res)
	}
}
