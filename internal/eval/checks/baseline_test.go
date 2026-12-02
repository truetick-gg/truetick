package checks

import (
	"context"
	"testing"

	"mchost/internal/eval/task"
)

func TestBuildGoNamesAndCategory(t *testing.T) {
	c := BuildGo()
	if c.Name() != "go-build" {
		t.Errorf("Name = %q, want go-build", c.Name())
	}
}

func TestTestGoInjectsDBURL(t *testing.T) {
	// With a bogus DB URL the command still runs `go test`; we only assert the
	// check is constructed and runs without panicking on an empty candidate dir.
	c := TestGo("postgres://bogus")
	res := c.Run(context.Background(), &task.Candidate{Dir: t.TempDir()})
	// An empty dir has no go files; `go test ./...` there fails — that's a Fail
	// with a baseline Finding, which is the contract we assert.
	if res.Status != StatusFail {
		t.Fatalf("Status = %q, want fail in empty dir", res.Status)
	}
	if len(res.Findings) != 1 || res.Findings[0].Category != "baseline" {
		t.Errorf("Findings = %+v, want one baseline finding", res.Findings)
	}
}

// DB-backed tests outside the store package cannot self-skip: the tamper check
// rejects every newly added skip call, by design. They carry the dbintegration build
// tag instead, and the gate compiles them in exactly when it has a database.
func TestTestGoTagsDBIntegrationOnlyWithADatabase(t *testing.T) {
	with := goTestArgs("postgres://x")
	if len(with) != 4 || with[0] != "test" || with[1] != "-tags" || with[2] != DBIntegrationTag || with[3] != "./..." {
		t.Errorf("with a DB: args = %v, want [test -tags %s ./...]", with, DBIntegrationTag)
	}
	without := goTestArgs("")
	if len(without) != 2 || without[0] != "test" || without[1] != "./..." {
		t.Errorf("without a DB: args = %v, want [test ./...]", without)
	}
}

// go vet needs no database, so it always sees the tagged files — otherwise a
// dbintegration test would only ever be vetted by the runs that have a DB.
func TestGoVetSeesDBIntegrationFiles(t *testing.T) {
	args := goVetArgs()
	if len(args) != 4 || args[0] != "vet" || args[1] != "-tags" || args[2] != DBIntegrationTag || args[3] != "./..." {
		t.Errorf("vet args = %v, want [vet -tags %s ./...]", args, DBIntegrationTag)
	}
}
