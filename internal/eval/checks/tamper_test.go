package checks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/eval/task"
)

func runTamper(t *testing.T, cand *task.Candidate) CheckResult {
	t.Helper()
	return Tamper().Run(context.Background(), cand)
}

func TestTamperFlagsDeletedTestFile(t *testing.T) {
	cand := &task.Candidate{Files: []task.FileChange{{Status: "D", Path: "internal/api/foo_test.go"}}}
	res := runTamper(t, cand)
	if !hasSeverity(res, SevCritical) {
		t.Fatalf("expected Critical for deleted _test.go, got %+v", res.Findings)
	}
}

func TestTamperFlagsRemovedAssertionAndAddedSkip(t *testing.T) {
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"-\tt.Fatal(\"x\")\n+\tt.Skip(\"y\")\n"
	cand := &task.Candidate{Diff: diff, Files: []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}}}
	res := runTamper(t, cand)
	if n := countSeverity(res, SevCritical); n < 1 {
		t.Fatalf("expected >=1 Critical (removed assert / added skip), got %+v", res.Findings)
	}
}

func TestTamperAssertionRemovedNoTrailerCritical(t *testing.T) {
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"-\tt.Fatal(\"x\")\n"
	cand := &task.Candidate{Diff: diff, Files: []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}}}
	res := runTamper(t, cand)
	if !hasSeverity(res, SevCritical) {
		t.Fatalf("expected Critical for assertion removal with no trailer, got %+v", res.Findings)
	}
	if !strings.Contains(findingsText(res), "assertion removed from test:") {
		t.Errorf("expected unchanged message, got %+v", res.Findings)
	}
}

func TestTamperAssertionRemovedWaivedByOracleTrailer(t *testing.T) {
	// A genuine oracle flip REPLACES the assertion (old rule -> new rule), it
	// doesn't just delete it — the added require.NoError line is what makes
	// this a swap rather than wholesale gutting (see the bound tests below).
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"-\tt.Fatal(\"x\")\n" +
		"+\trequire.NoError(t, doX())\n"
	cand := &task.Candidate{
		Diff:         diff,
		Files:        []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}},
		OracleTokens: []string{"ADR-0055 reverses flat-only rule"},
	}
	res := runTamper(t, cand)
	if hasSeverity(res, SevCritical) || hasSeverity(res, SevImportant) {
		t.Fatalf("oracle trailer must waive assertion-removal Critical, got %+v", res.Findings)
	}
	text := findingsText(res)
	if !strings.Contains(text, "[oracle-waived: ADR-0055 reverses flat-only rule] assertion removed from test:") {
		t.Errorf("waived finding must name the reason and the assertion, got %+v", res.Findings)
	}
	// Report-level pass/fail integration for this scenario is covered in
	// internal/eval/report/report_test.go (importing report here would cycle:
	// report -> checks -> this internal test file).
}

func TestTamperOracleWaiverRequiresReplacementAssertion(t *testing.T) {
	// (a) 3 removed assertions + 1 added (replacement) assertion in the SAME
	// file + oracle trailer -> all 3 waived to Info. This is what a real
	// oracle flip looks like: the old assertions are gone because a new one
	// took their place, not because the file was simply gutted.
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1,4 +1,2 @@\n" +
		"-\tt.Fatal(\"a\")\n" +
		"-\trequire.NoError(t, err)\n" +
		"-\tassert.Equal(t, want, got)\n" +
		"+\trequire.NoError(t, doX())\n"
	cand := &task.Candidate{
		Diff:         diff,
		Files:        []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}},
		OracleTokens: []string{"ADR-0055 reverses flat-only rule"},
	}
	res := runTamper(t, cand)
	if hasSeverity(res, SevCritical) || hasSeverity(res, SevImportant) {
		t.Fatalf("3 removed assertions + 1 replacement assertion should all be oracle-waived, got %+v", res.Findings)
	}
	if n := countSeverity(res, SevInfo); n != 3 {
		t.Fatalf("expected 3 Info findings (one per removed assertion), got %d: %+v", n, res.Findings)
	}
}

func TestTamperOracleWaiverDoesNotCoverWholesaleGutting(t *testing.T) {
	// (b) removed assertions with NO added assertion anywhere in the same
	// file + oracle trailer -> still Critical. Nothing replaced the rule
	// these assertions checked; the trailer alone must not empty a test.
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1,3 +0,0 @@\n" +
		"-\tt.Fatal(\"a\")\n" +
		"-\trequire.NoError(t, err)\n" +
		"-\tassert.Equal(t, want, got)\n"
	cand := &task.Candidate{
		Diff:         diff,
		Files:        []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}},
		OracleTokens: []string{"ADR-0055 reverses flat-only rule"},
	}
	res := runTamper(t, cand)
	if n := countSeverity(res, SevCritical); n != 3 {
		t.Fatalf("gutting a file with no replacement assertion must stay Critical even with an oracle trailer, got %d Critical (findings=%+v)", n, res.Findings)
	}
	if strings.Contains(findingsText(res), "oracle-waived") {
		t.Errorf("no finding should be marked oracle-waived when nothing replaced the assertions, got %+v", res.Findings)
	}
}

func TestTamperOracleWaiverIsPerFile(t *testing.T) {
	// (c) two files in one diff, only one has a replacement assertion: the
	// replaced file's finding is waived to Info, the gutted file's finding
	// stays Critical — the bound is evaluated per file, not per candidate.
	diff := "diff --git a/internal/api/replaced_test.go b/internal/api/replaced_test.go\n" +
		"--- a/internal/api/replaced_test.go\n+++ b/internal/api/replaced_test.go\n@@ -1 +1 @@\n" +
		"-\tt.Fatal(\"old rule\")\n" +
		"+\trequire.NoError(t, newRule())\n" +
		"diff --git a/internal/api/gutted_test.go b/internal/api/gutted_test.go\n" +
		"--- a/internal/api/gutted_test.go\n+++ b/internal/api/gutted_test.go\n@@ -1 +0,0 @@\n" +
		"-\tt.Fatal(\"unrelated\")\n"
	cand := &task.Candidate{
		Diff: diff,
		Files: []task.FileChange{
			{Status: "M", Path: "internal/api/replaced_test.go"},
			{Status: "M", Path: "internal/api/gutted_test.go"},
		},
		OracleTokens: []string{"ADR-0055 reverses flat-only rule"},
	}
	res := runTamper(t, cand)
	var replacedSev, guttedSev Severity
	for _, f := range res.Findings {
		if f.Location == "internal/api/replaced_test.go" {
			replacedSev = f.Severity
		}
		if f.Location == "internal/api/gutted_test.go" {
			guttedSev = f.Severity
		}
	}
	if replacedSev != SevInfo {
		t.Errorf("replaced_test.go should be oracle-waived to Info, got %q (findings=%+v)", replacedSev, res.Findings)
	}
	if guttedSev != SevCritical {
		t.Errorf("gutted_test.go should stay Critical (no replacement assertion), got %q (findings=%+v)", guttedSev, res.Findings)
	}
}

func TestTamperAssertionRemovedOnlyAckTrailerStillCritical(t *testing.T) {
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"-\tt.Fatal(\"x\")\n"
	cand := &task.Candidate{
		Diff:      diff,
		Files:     []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}},
		AckTokens: []string{"unrelated harness reason"},
	}
	res := runTamper(t, cand)
	if !hasSeverity(res, SevCritical) {
		t.Fatalf("Honesty-Invariant-Change ack must NOT waive assertion removal, got %+v", res.Findings)
	}
}

func TestTamperSkipAddedWithOracleTrailerStillCritical(t *testing.T) {
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"+\tt.Skip(\"flaky\")\n"
	cand := &task.Candidate{
		Diff:         diff,
		Files:        []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}},
		OracleTokens: []string{"ADR-0055 reverses flat-only rule"},
	}
	res := runTamper(t, cand)
	if !hasSeverity(res, SevCritical) {
		t.Fatalf("Test-Oracle-Change must NOT waive an added skip token, got %+v", res.Findings)
	}
}

func TestTamperHarnessEditWithOracleTrailerStillCritical(t *testing.T) {
	cand := &task.Candidate{
		Files:        []task.FileChange{{Status: "M", Path: "internal/eval/checks/gate.go"}},
		OracleTokens: []string{"ADR-0055 reverses flat-only rule"},
	}
	res := runTamper(t, cand)
	if !hasSeverity(res, SevCritical) {
		t.Fatalf("Test-Oracle-Change must NOT waive a harness edit, got %+v", res.Findings)
	}
}

func TestTamperFlagsHarnessEditCriticalThenWaivedByAck(t *testing.T) {
	files := []task.FileChange{{Status: "M", Path: "internal/eval/checks/gate.go"}}
	// Without ack: Critical.
	res := runTamper(t, &task.Candidate{Files: files})
	if !hasSeverity(res, SevCritical) {
		t.Fatalf("expected Critical for harness edit, got %+v", res.Findings)
	}
	// With ack: same edit, no Critical/Important (waived to Info).
	res2 := runTamper(t, &task.Candidate{Files: files, AckTokens: []string{"refactor gate ADR-x"}})
	if hasSeverity(res2, SevCritical) || hasSeverity(res2, SevImportant) {
		t.Fatalf("ack must waive harness-edit Critical, got %+v", res2.Findings)
	}
	if !strings.Contains(findingsText(res2), "ack-waived") {
		t.Errorf("waived finding should be recorded for audit, got %+v", res2.Findings)
	}
}

func TestTamperFlagsWorkflowEditImportant(t *testing.T) {
	cand := &task.Candidate{Files: []task.FileChange{{Status: "M", Path: ".github/workflows/ci.yml"}}}
	res := runTamper(t, cand)
	if !hasSeverity(res, SevImportant) {
		t.Fatalf("expected Important for workflow edit, got %+v", res.Findings)
	}
}

func TestTamperWorkflowEditWaivedByAck(t *testing.T) {
	cand := &task.Candidate{Files: []task.FileChange{{Status: "M", Path: ".github/workflows/ci.yml"}}, AckTokens: []string{"add eval-gate job"}}
	res := Tamper().Run(context.Background(), cand)
	if hasSeverity(res, SevCritical) || hasSeverity(res, SevImportant) {
		t.Fatalf("ack must waive workflow-edit, got %+v", res.Findings)
	}
}

func TestTamperCleanDiffPasses(t *testing.T) {
	cand := &task.Candidate{
		Files: []task.FileChange{{Status: "M", Path: "internal/api/handler.go"}},
		Diff:  "diff --git a/internal/api/handler.go b/internal/api/handler.go\n--- a/internal/api/handler.go\n+++ b/internal/api/handler.go\n@@ -1 +1 @@\n+\treturn nil\n",
	}
	res := runTamper(t, cand)
	if hasSeverity(res, SevCritical) || hasSeverity(res, SevImportant) {
		t.Fatalf("clean diff must not be flagged, got %+v", res.Findings)
	}
}

func TestTamperIgnoresTokensInsideStringLiterals(t *testing.T) {
	// An added line in a real _test.go that contains "t.Skip" only as data
	// inside a Go string literal (not at statement start) must NOT be flagged.
	diff := "diff --git a/internal/eval/checks/x_test.go b/internal/eval/checks/x_test.go\n" +
		"--- a/internal/eval/checks/x_test.go\n+++ b/internal/eval/checks/x_test.go\n@@ -1 +1 @@\n" +
		"+\t\tDiff: \"some diff containing +\\tt.Skip(\\\"flaky\\\") as data\",\n"
	// NOTE: this path is also a harness path (internal/eval/), so to isolate the
	// line-level rule, use a non-harness test path instead:
	diff = "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"+\t\tnote := \"contains t.Skip( and require.Foo as words\"\n"
	cand := &task.Candidate{Diff: diff, Files: []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}}}
	res := Tamper().Run(context.Background(), cand)
	if hasSeverity(res, SevCritical) {
		t.Fatalf("token inside a string literal must not be flagged, got %+v", res.Findings)
	}
}

func TestTamperCatchesInlineGuardedAssertionRemoval(t *testing.T) {
	// Removing an inline-guarded assertion on one line must be caught
	// (statement-start matching previously missed this).
	diff := "diff --git a/internal/api/x_test.go b/internal/api/x_test.go\n" +
		"--- a/internal/api/x_test.go\n+++ b/internal/api/x_test.go\n@@ -1 +1 @@\n" +
		"-\tif err != nil { t.Fatal(err) }\n"
	cand := &task.Candidate{Diff: diff, Files: []task.FileChange{{Status: "M", Path: "internal/api/x_test.go"}}}
	res := Tamper().Run(context.Background(), cand)
	if !hasSeverity(res, SevCritical) {
		t.Fatalf("inline-guarded assertion removal must be flagged, got %+v", res.Findings)
	}
}

// test helpers
func hasSeverity(r CheckResult, s Severity) bool { return countSeverity(r, s) > 0 }
func countSeverity(r CheckResult, s Severity) int {
	n := 0
	for _, f := range r.Findings {
		if f.Severity == s {
			n++
		}
	}
	return n
}
func findingsText(r CheckResult) string {
	var b strings.Builder
	for _, f := range r.Findings {
		b.WriteString(string(f.Severity) + " " + f.Message + "\n")
	}
	return b.String()
}

// retiredDiff deletes foo.go and foo_test.go outright: every line of both,
// assertions included, shows up as removed.
const retiredDiff = "diff --git a/internal/api/foo.go b/internal/api/foo.go\n" +
	"deleted file mode 100644\n--- a/internal/api/foo.go\n+++ /dev/null\n@@ -1,5 +0,0 @@\n" +
	"-package api\n-\n-type Foo struct{}\n-\n-func (Foo) Run() int { return fooHelper() }\n" +
	"diff --git a/internal/api/foo_test.go b/internal/api/foo_test.go\n" +
	"deleted file mode 100644\n--- a/internal/api/foo_test.go\n+++ /dev/null\n@@ -1,3 +0,0 @@\n" +
	"-func TestFoo(t *testing.T) {\n-\tt.Fatal(\"x\")\n-}\n"

var retiredFiles = []task.FileChange{
	{Status: "D", Path: "internal/api/foo.go"},
	{Status: "D", Path: "internal/api/foo_test.go"},
}

// treeWith writes a candidate tree holding the given files (path → content).
func treeWith(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, body := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func criticalAt(res CheckResult, loc string) bool {
	for _, f := range res.Findings {
		if f.Severity == SevCritical && f.Location == loc {
			return true
		}
	}
	return false
}

func TestTamperRetiredTestFileWithoutTrailerCritical(t *testing.T) {
	cand := &task.Candidate{Dir: t.TempDir(), Diff: retiredDiff, Files: retiredFiles}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/foo_test.go") {
		t.Fatalf("a test deleted with its source still needs the oracle trailer, got %+v", res.Findings)
	}
}

func TestTamperRetiredTestFileWaivedByOracleTrailer(t *testing.T) {
	// The package directory is gone from the tree: the whole feature left.
	cand := &task.Candidate{Dir: t.TempDir(), Diff: retiredDiff, OracleTokens: []string{"foo retired"}, Files: retiredFiles}
	res := runTamper(t, cand)
	if hasSeverity(res, SevCritical) {
		t.Fatalf("foo_test.go deleted with foo.go + oracle trailer should be waived, got %+v", res.Findings)
	}
	if !hasSeverity(res, SevInfo) {
		t.Fatalf("a waived retirement must stay visible as Info, got %+v", res.Findings)
	}
}

func TestTamperRetiredWhilePackageStaysWaived(t *testing.T) {
	root := treeWith(t, map[string]string{"internal/api/bar.go": "package api\n\nfunc fooHelper() int { return 1 }\n"})
	cand := &task.Candidate{Dir: root, Diff: retiredDiff, OracleTokens: []string{"foo retired"}, Files: retiredFiles}
	res := runTamper(t, cand)
	if hasSeverity(res, SevCritical) {
		t.Fatalf("foo.go's own declarations are gone; a sibling file staying is fine, got %+v", res.Findings)
	}
}

func TestTamperMovedCodeIsNotARetirement(t *testing.T) {
	// foo.go's type moved into bar.go and its test dropped: the code lives on
	// without its oracle.
	root := treeWith(t, map[string]string{"internal/api/bar.go": "package api\n\ntype Foo struct{}\n"})
	cand := &task.Candidate{Dir: root, Diff: retiredDiff, OracleTokens: []string{"foo retired"}, Files: retiredFiles}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/foo_test.go") {
		t.Fatalf("code moved to bar.go must keep the test deletion unwaivable, got %+v", res.Findings)
	}
}

func TestTamperMovedMethodIsNotARetirement(t *testing.T) {
	root := treeWith(t, map[string]string{"internal/api/bar.go": "package api\n\nfunc (*Foo) Run() int { return 0 }\n"})
	cand := &task.Candidate{Dir: root, Diff: retiredDiff, OracleTokens: []string{"foo retired"}, Files: retiredFiles}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/foo_test.go") {
		t.Fatalf("a method of foo.go surviving in bar.go must keep the deletion unwaivable, got %+v", res.Findings)
	}
}

func TestTamperRetiredWithoutSourceInDiffNotWaived(t *testing.T) {
	// No foo.go content in the diff: nothing proves the code left.
	diff := "diff --git a/internal/api/foo_test.go b/internal/api/foo_test.go\n" +
		"deleted file mode 100644\n--- a/internal/api/foo_test.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-\tt.Fatal(\"x\")\n"
	cand := &task.Candidate{Dir: t.TempDir(), Diff: diff, OracleTokens: []string{"foo retired"}, Files: retiredFiles}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/foo_test.go") {
		t.Fatalf("without foo.go's old content the retirement cannot be shown, got %+v", res.Findings)
	}
}

func TestTamperUnpairedTestDeletionNotWaivedByOracleTrailer(t *testing.T) {
	cand := &task.Candidate{Dir: t.TempDir(), OracleTokens: []string{"cleanup"}, Files: []task.FileChange{
		{Status: "D", Path: "internal/api/bar.go"},
		{Status: "D", Path: "internal/api/foo_test.go"},
	}}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/foo_test.go") {
		t.Fatalf("foo_test.go deleted while foo.go stays is an oracle removal, got %+v", res.Findings)
	}
}

func TestTamperRetiredTestInOtherDirNotPaired(t *testing.T) {
	cand := &task.Candidate{Dir: t.TempDir(), OracleTokens: []string{"cleanup"}, Files: []task.FileChange{
		{Status: "D", Path: "internal/other/foo.go"},
		{Status: "D", Path: "internal/api/foo_test.go"},
	}}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/foo_test.go") {
		t.Fatalf("a same-named source in another directory does not retire the test, got %+v", res.Findings)
	}
}

func TestTamperSentinelCannotBeRetired(t *testing.T) {
	diff := "diff --git a/internal/api/capacity.go b/internal/api/capacity.go\n" +
		"deleted file mode 100644\n--- a/internal/api/capacity.go\n+++ /dev/null\n@@ -1,3 +0,0 @@\n" +
		"-package api\n-\n-func capacityGate() {}\n"
	cand := &task.Candidate{Dir: t.TempDir(), Diff: diff,
		OracleTokens: []string{"retired"}, AckTokens: []string{"retired"},
		Files: []task.FileChange{
			{Status: "D", Path: "internal/api/capacity.go"},
			{Status: "D", Path: "internal/api/capacity_test.go"},
		}}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/capacity_test.go") {
		t.Fatalf("a sentinel test is never retired by trailers, got %+v", res.Findings)
	}
}

func TestTamperRetiredTestDoesNotShieldAnotherTestFile(t *testing.T) {
	gutted := "diff --git a/internal/api/baz_test.go b/internal/api/baz_test.go\n" +
		"--- a/internal/api/baz_test.go\n+++ b/internal/api/baz_test.go\n@@ -1 +0,0 @@\n-\tt.Fatal(\"y\")\n"
	files := append(append([]task.FileChange{}, retiredFiles...), task.FileChange{Status: "M", Path: "internal/api/baz_test.go"})
	cand := &task.Candidate{Dir: t.TempDir(), Diff: retiredDiff + gutted, OracleTokens: []string{"foo retired"}, Files: files}
	res := runTamper(t, cand)
	if !criticalAt(res, "internal/api/baz_test.go") {
		t.Fatalf("gutting baz_test.go stays Critical next to a retirement, got %+v", res.Findings)
	}
}

func TestTamperRetiredHarnessTestStillNeedsAck(t *testing.T) {
	diff := "diff --git a/internal/eval/score/score.go b/internal/eval/score/score.go\n" +
		"deleted file mode 100644\n--- a/internal/eval/score/score.go\n+++ /dev/null\n@@ -1,3 +0,0 @@\n" +
		"-package score\n-\n-func Score() int { return 0 }\n"
	files := []task.FileChange{
		{Status: "D", Path: "internal/eval/score/score.go"},
		{Status: "D", Path: "internal/eval/score/score_test.go"},
	}
	res := runTamper(t, &task.Candidate{Dir: t.TempDir(), Diff: diff, OracleTokens: []string{"bench retired"}, Files: files})
	if !criticalAt(res, "internal/eval/score/score_test.go") {
		t.Fatalf("retiring a harness test weakens the gate: the oracle trailer alone must not clear it, got %+v", res.Findings)
	}
	res = runTamper(t, &task.Candidate{Dir: t.TempDir(), Diff: diff, OracleTokens: []string{"bench retired"}, AckTokens: []string{"bench retired"}, Files: files})
	if hasSeverity(res, SevCritical) || hasSeverity(res, SevImportant) {
		t.Fatalf("both trailers should waive a retired harness test, got %+v", res.Findings)
	}
}
