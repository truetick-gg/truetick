package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The agent's NodeService must read container state from the SAME engine its
// lifecycle controller drives (bak-01, best-hosting review 2026-09-22):
// RestoreBackup, ResetWorld, ImportWorld and ImportServerData refuse a running
// container through clustersvc.WithContainerStatus, and with that option
// unwired only the per-server lock applies — a server a player woke before
// the restore reached this node would have its /data replaced under it.
// runAgent is not unit-testable, so this pins the wiring on agent.go's source,
// the way TestAgentWiresTheReprovisionGate pins the reprovision gate.
func TestAgentWiresContainerStatusIntoTheNodeService(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	isSel := func(e ast.Expr, x, sel string) bool {
		s, ok := e.(*ast.SelectorExpr)
		if !ok || s.Sel.Name != sel {
			return false
		}
		id, ok := s.X.(*ast.Ident)
		return ok && id.Name == x
	}
	// The engine variable the controller is built on: the second argument of
	// lifecycle.NewController(agentStore, eng, ...).
	ctlEngine := ""
	var statusArgs []ast.Expr
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch {
		case isSel(call.Fun, "lifecycle", "NewController") && len(call.Args) >= 2:
			if id, ok := call.Args[1].(*ast.Ident); ok {
				ctlEngine = id.Name
			}
		case isSel(call.Fun, "clustersvc", "WithContainerStatus") && len(call.Args) == 1:
			statusArgs = append(statusArgs, call.Args[0])
		}
		return true
	})
	if ctlEngine == "" {
		t.Fatal("agent.go: no lifecycle.NewController(store, engine, ...) call found — this test no longer knows which engine the controller drives")
	}
	if len(statusArgs) != 1 {
		t.Fatalf("agent.go wires clustersvc.WithContainerStatus %d time(s), want exactly once — without it the NodeService cannot tell a running container from a stopped one", len(statusArgs))
	}
	if !isSel(statusArgs[0], ctlEngine, "Status") {
		t.Fatalf("clustersvc.WithContainerStatus is not given %s.Status — the NodeService must ask the same engine the controller starts containers with", ctlEngine)
	}
}
