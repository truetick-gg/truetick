package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Both billers follow up a stop whose call returned an error only when main
// gives them the server-state lookup (billing SetServerState); without it the
// "$0, server stopped", free-grant and spend-cap notices are lost again for a
// stop the agent finished after the call gave up (DELTA review 2026-09-23,
// biller-notice-lost-on-unconfirmed-stop). main is not unit-testable, so this
// pins the wiring on its source, like TestMainStopsBillersThroughBillingStops.
func TestMainWiresTheBillersStopFollowUp(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	billers := map[string]string{} // variable -> billing constructor
	followed := map[string]bool{}  // variables with a SetServerState call
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			if len(v.Lhs) != 1 || len(v.Rhs) != 1 {
				return true
			}
			call, ok := v.Rhs[0].(*ast.CallExpr)
			id, isIdent := v.Lhs[0].(*ast.Ident)
			if !ok || !isIdent {
				return true
			}
			for _, name := range []string{"New", "NewFlatBiller"} {
				if callOf("billing", name)(call) {
					billers[id.Name] = name
				}
			}
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "SetServerState" || len(v.Args) != 1 {
				return true
			}
			if recv, ok := sel.X.(*ast.Ident); ok {
				followed[recv.Name] = true
			}
		}
		return true
	})
	if len(billers) != 2 {
		t.Fatalf("billing.New / billing.NewFlatBiller assignments in main.go = %v, want the meter and the flat biller", billers)
	}
	for v, ctor := range billers {
		if !followed[v] {
			t.Errorf("%s := billing.%s(...) never gets SetServerState: its errored stops are not followed up", v, ctor)
		}
	}
}
