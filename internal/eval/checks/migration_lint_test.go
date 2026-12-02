package checks

import (
	"context"
	"testing"

	"mchost/internal/eval/task"
)

func migCand(path, diff string, acks ...string) *task.Candidate {
	return &task.Candidate{
		Files:     []task.FileChange{{Path: path, Status: "A"}},
		Diff:      diff,
		AckTokens: acks,
	}
}

const destructiveMig = "diff --git a/internal/store/migrations/0040_drop_legacy.sql b/internal/store/migrations/0040_drop_legacy.sql\n" +
	"new file mode 100644\n" +
	"--- /dev/null\n" +
	"+++ b/internal/store/migrations/0040_drop_legacy.sql\n" +
	"@@ -0,0 +1,4 @@\n" +
	"+-- +goose Up\n" +
	"+ALTER TABLE servers DROP COLUMN legacy_flag;\n" +
	"+-- +goose Down\n" +
	"+ALTER TABLE servers ADD COLUMN legacy_flag boolean;\n"

const additiveMig = "diff --git a/internal/store/migrations/0041_add_notes.sql b/internal/store/migrations/0041_add_notes.sql\n" +
	"new file mode 100644\n" +
	"--- /dev/null\n" +
	"+++ b/internal/store/migrations/0041_add_notes.sql\n" +
	"@@ -0,0 +1,4 @@\n" +
	"+-- +goose Up\n" +
	"+CREATE TABLE notes (id bigint PRIMARY KEY);\n" +
	"+-- +goose Down\n" +
	"+DROP TABLE notes;\n"

func TestMigrationLintFlagsDestructiveUp(t *testing.T) {
	res := MigrationLint().Run(context.Background(),
		migCand("internal/store/migrations/0040_drop_legacy.sql", destructiveMig))
	if res.Status != StatusFail {
		t.Fatalf("Status = %q, want fail", res.Status)
	}
	if len(res.Findings) != 1 || res.Findings[0].Severity != SevImportant {
		t.Fatalf("Findings = %+v, want one Important", res.Findings)
	}
}

func TestMigrationLintAllowsDropInDownSection(t *testing.T) {
	res := MigrationLint().Run(context.Background(),
		migCand("internal/store/migrations/0041_add_notes.sql", additiveMig))
	if res.Status != StatusPass {
		t.Fatalf("Status = %q, want pass: %+v", res.Status, res.Findings)
	}
}

func TestMigrationLintAckWaives(t *testing.T) {
	res := MigrationLint().Run(context.Background(),
		migCand("internal/store/migrations/0040_drop_legacy.sql", destructiveMig, "contract phase per plan"))
	if res.Status != StatusPass {
		t.Fatalf("Status = %q, want pass when acked", res.Status)
	}
	if len(res.Findings) != 1 || res.Findings[0].Severity != SevInfo {
		t.Fatalf("Findings = %+v, want one Info ack-waived", res.Findings)
	}
}

func TestMigrationLintIgnoresCommentsAndOtherFiles(t *testing.T) {
	comment := "diff --git a/internal/store/migrations/0042_x.sql b/internal/store/migrations/0042_x.sql\n" +
		"new file mode 100644\n" +
		"--- /dev/null\n" +
		"+++ b/internal/store/migrations/0042_x.sql\n" +
		"@@ -0,0 +1,2 @@\n" +
		"+-- +goose Up\n" +
		"+-- NOTE: we will DROP COLUMN old_name in a later contract release\n"
	res := MigrationLint().Run(context.Background(),
		migCand("internal/store/migrations/0042_x.sql", comment))
	if res.Status != StatusPass {
		t.Fatalf("comment flagged: %+v", res.Findings)
	}
	// non-migration file with scary SQL in it — ignored
	other := &task.Candidate{
		Files: []task.FileChange{{Path: "internal/store/query.sql", Status: "M"}},
		Diff: "diff --git a/internal/store/query.sql b/internal/store/query.sql\n" +
			"--- a/internal/store/query.sql\n+++ b/internal/store/query.sql\n@@ -1 +1 @@\n+-- name: DropIt :exec\n+DROP TABLE bad;\n",
	}
	if res := MigrationLint().Run(context.Background(), other); res.Status != StatusPass {
		t.Fatalf("non-migration file flagged: %+v", res.Findings)
	}
}

func TestMigrationLintIgnoresTrailingCommentAfterDDL(t *testing.T) {
	mig := "diff --git a/internal/store/migrations/0043_add.sql b/internal/store/migrations/0043_add.sql\n" +
		"new file mode 100644\n" +
		"--- /dev/null\n" +
		"+++ b/internal/store/migrations/0043_add.sql\n" +
		"@@ -0,0 +1,2 @@\n" +
		"+-- +goose Up\n" +
		"+ALTER TABLE servers ADD COLUMN thing TEXT; -- replaces the old DROP COLUMN workaround\n"
	res := MigrationLint().Run(context.Background(),
		migCand("internal/store/migrations/0043_add.sql", mig))
	if res.Status != StatusPass {
		t.Fatalf("trailing comment flagged: %+v", res.Findings)
	}
}
