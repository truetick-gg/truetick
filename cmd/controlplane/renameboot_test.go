package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
	"time"

	"mchost/internal/servermove"
	"mchost/internal/store"
)

type fakeIntentLister struct {
	intents []store.RenameIntent
	err     error
}

func (f fakeIntentLister) ListRenameIntents(context.Context) ([]store.RenameIntent, error) {
	return f.intents, f.err
}

// ADR-0083, Task 16b: every unsettled rename's BOTH ids are latched at boot —
// the old id may name a container that is already mc_<new>, and the new id a
// data dir that holds the old world.
func TestRestoreRenameLatchesLatchesBothIdsOfEveryIntent(t *testing.T) {
	latch := servermove.NewInflight()
	in := []store.RenameIntent{
		{OldID: "maple", NewID: "quince", NodeID: "eu-5", StartedAt: time.Now()},
		{OldID: "alpha", NewID: "beta", NodeID: "na-1", StartedAt: time.Now()},
	}
	got, err := restoreRenameLatches(context.Background(), fakeIntentLister{intents: in}, latch)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("intents = %+v, want both handed on for RestoreHeldRenames", got)
	}
	for _, id := range []string{"maple", "quince", "alpha", "beta"} {
		if !latch.Moving(id) {
			t.Fatalf("%s not latched at boot", id)
		}
	}
}

// An unreadable list is an error for main to die on — never "no intents".
func TestRestoreRenameLatchesFailsOnAnUnreadableList(t *testing.T) {
	latch := servermove.NewInflight()
	_, err := restoreRenameLatches(context.Background(), fakeIntentLister{err: errors.New("connection refused")}, latch)
	if err == nil {
		t.Fatal("an unreadable intent list must fail the boot, not read as 'nothing held'")
	}
}

// mainStmts returns the top-level statements of func main in main.go —
// they run in order, one after another, on the boot goroutine.
func mainStmts(t *testing.T) []ast.Stmt {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "main" && fn.Recv == nil {
			return fn.Body.List
		}
	}
	t.Fatal("func main not found in main.go")
	return nil
}

// firstStmt is the index of the first top-level statement that contains a
// node matching pred anywhere inside it (closures and goroutines included: a
// statement that STARTS a goroutine doing X counts as doing X), or -1.
func firstStmt(stmts []ast.Stmt, pred func(ast.Node) bool) int {
	for i, st := range stmts {
		found := false
		ast.Inspect(st, func(n ast.Node) bool {
			if found || n == nil {
				return false
			}
			if pred(n) {
				found = true
				return false
			}
			return true
		})
		if found {
			return i
		}
	}
	return -1
}

// callOf matches a call to recv.name (recv "" = a plain function name).
func callOf(recv, name string) func(ast.Node) bool {
	return func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		switch fn := c.Fun.(type) {
		case *ast.Ident:
			return recv == "" && fn.Name == name
		case *ast.SelectorExpr:
			x, ok := fn.X.(*ast.Ident)
			return ok && fn.Sel.Name == name && (recv == "*" || x.Name == recv)
		}
		return false
	}
}

func isGo(n ast.Node) bool { _, ok := n.(*ast.GoStmt); return ok }

// The boot restore is not unit-testable as a sequence (main wires a real
// Docker engine and Postgres), so this pins it on main's own source: the
// top-level statements of main run one after another, and the statement that
// latches every held rename must come before ANY statement that could
// reconcile a server (the local controller, its first ReconcileAll), start a
// goroutine, or accept traffic (every .Serve) — and after the migrations that
// create the table. The records half (svc.RestoreHeldRenames) must follow the
// service and its latch wiring, and precede the API listener and the settler.
func TestBootLatchesHeldRenamesBeforeAnythingCanReconcileOrWake(t *testing.T) {
	stmts := mainStmts(t)
	restore := firstStmt(stmts, callOf("", "restoreRenameLatches"))
	if restore < 0 {
		t.Fatal("main never calls restoreRenameLatches")
	}
	mustBefore := func(what string, idx int) {
		t.Helper()
		if idx < 0 {
			t.Fatalf("%s not found in main — the ordering check would be vacuous", what)
		}
		if restore >= idx {
			t.Fatalf("restoreRenameLatches is statement %d, %s is statement %d — a held rename's ids must be latched first", restore, what, idx)
		}
	}
	if mig := firstStmt(stmts, callOf("store", "RunMigrations")); mig < 0 || mig >= restore {
		t.Fatalf("RunMigrations at %d, restore at %d — the intents table must exist before it is read", mig, restore)
	}
	mustBefore("the local controller (lifecycle.NewController)", firstStmt(stmts, callOf("lifecycle", "NewController")))
	mustBefore("the first ReconcileAll", firstStmt(stmts, callOf("*", "ReconcileAll")))
	mustBefore("the first goroutine", firstStmt(stmts, isGo))
	mustBefore("the first listener (.Serve)", firstStmt(stmts, callOf("*", "Serve")))
	mustBefore("the EdgeService listener (joins)", firstStmt(stmts, callOf("edgeSrv", "Serve")))

	// A failed list must stop the boot: the very next statement is the fatal.
	next, ok := stmts[restore+1].(*ast.IfStmt)
	if !ok || firstStmt(next.Body.List, callOf("log", "Fatalf")) < 0 {
		t.Fatal("the statement after restoreRenameLatches must be `if err != nil { log.Fatalf(...) }`")
	}

	records := firstStmt(stmts, callOf("svc", "RestoreHeldRenames"))
	if records < 0 {
		t.Fatal("main never calls svc.RestoreHeldRenames")
	}
	for what, idx := range map[string]int{
		"api.NewService":     firstStmt(stmts, callOf("api", "NewService")),
		"svc.SetRenameLatch": firstStmt(stmts, callOf("svc", "SetRenameLatch")),
		"svc.SetNameStore":   firstStmt(stmts, callOf("svc", "SetNameStore")),
	} {
		if idx < 0 || idx >= records {
			t.Fatalf("%s at %d, RestoreHeldRenames at %d — the records need the wired service", what, idx, records)
		}
	}
	// The settler's operator alert is wired before the settler runs.
	if alert, settler := firstStmt(stmts, callOf("svc", "SetRenameAlert")), firstStmt(stmts, callOf("svc", "SettleHeldRenames")); alert < 0 || alert >= settler {
		t.Fatalf("SetRenameAlert at %d, the settler at %d — a pair stuck held must be able to page", alert, settler)
	}
	for what, idx := range map[string]int{
		"the settler goroutine":   firstStmt(stmts, callOf("svc", "SettleHeldRenames")),
		"the API listener (gsrv)": firstStmt(stmts, callOf("gsrv", "Serve")),
	} {
		if idx < 0 || records >= idx {
			t.Fatalf("RestoreHeldRenames at %d, %s at %d — the held records must exist first", records, what, idx)
		}
	}
}
