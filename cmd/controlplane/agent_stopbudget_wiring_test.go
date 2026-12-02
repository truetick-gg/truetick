package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The agent's NodeService handlers detach their stops from the control node's
// deadline and take no budget of their own (clustersvc NodeServer.Hibernate),
// so the only bound on a stop that never returns is the engine the agent's
// controller is built with: clustersvc.BoundStops(eng, cluster.AgentStopBudget).
// Every lifecycle.NewController in agent.go must be built on that engine.
func TestAgentControllerStopsAreBoundedFromTheirStart(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	isSel := func(e ast.Expr, pkg, name string) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && id.Name == pkg
	}
	isBounded := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		return ok && isSel(call.Fun, "clustersvc", "BoundStops") && len(call.Args) == 2 &&
			isSel(call.Args[1], "cluster", "AgentStopBudget")
	}
	bounded := map[string]bool{} // variables assigned a BoundStops engine
	var engines []ast.Expr       // the engine argument of every NewController
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range n.Rhs {
				if i >= len(n.Lhs) {
					break
				}
				if id, ok := n.Lhs[i].(*ast.Ident); ok && isBounded(rhs) {
					bounded[id.Name] = true
				}
			}
		case *ast.CallExpr:
			if isSel(n.Fun, "lifecycle", "NewController") && len(n.Args) >= 2 {
				engines = append(engines, n.Args[1])
			}
		}
		return true
	})
	if len(engines) == 0 {
		t.Fatal("agent.go: no lifecycle.NewController call found")
	}
	for _, e := range engines {
		id, isIdent := e.(*ast.Ident)
		if !isBounded(e) && !(isIdent && bounded[id.Name]) {
			t.Fatalf("a lifecycle.NewController in agent.go is not built on clustersvc.BoundStops(eng, cluster.AgentStopBudget): a stop that never returns would hold the server's lock forever")
		}
	}
}
