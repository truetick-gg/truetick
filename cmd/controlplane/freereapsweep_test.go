package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
	"time"
)

func waitFreeReapPass(t *testing.T, passes <-chan struct{}, when string) {
	t.Helper()
	select {
	case <-passes:
	case <-time.After(5 * time.Second):
		t.Fatalf("no free-reap pass %s", when)
	}
}

// Every deploy recreates this process. The sweep used to wait for its first
// 24-hour tick, so each deploy pushed the next sweep a full day out; the
// first pass now runs when start fires, and one more on every tick.
func TestRunFreeReapSweepPassesWhenStartFiresThenOnEachTick(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := make(chan time.Time, 1)
	ticks := make(chan time.Time)
	passes := make(chan struct{}, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runFreeReapSweep(ctx, start, ticks, func(context.Context) { passes <- struct{}{} })
	}()

	start <- time.Now()
	waitFreeReapPass(t, passes, "after start fired, with no tick yet")
	ticks <- time.Now()
	waitFreeReapPass(t, passes, "after the first tick")
	ticks <- time.Now()
	waitFreeReapPass(t, passes, "after the second tick")

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runFreeReapSweep did not return after ctx was cancelled")
	}
	if n := len(passes); n != 0 {
		t.Fatalf("%d extra passes, want exactly one when start fires and one per tick", n)
	}
}

// A process stopped before its first pass (a crash loop, a rollback) never
// starts one.
func TestRunFreeReapSweepCancelledBeforeStartNeverPasses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	passed := false
	runFreeReapSweep(ctx, make(chan time.Time), make(chan time.Time), func(context.Context) { passed = true })
	if passed {
		t.Fatal("a sweep cancelled before start fired must not pass")
	}
}

// main is not unit-testable, so this pins the wiring on its source, like
// TestMainStopsBillersThroughBillingStops: the free-reap sweep runs through
// runFreeReapSweep with its first pass freeReapFirstPassDelay after start and
// then on a time.NewTicker(freeReapEvery), and main calls the sweeps
// (ReapIdleServers, which runs ReapUnusedFreeServers and ReapIdlePaidServers)
// no other way. A bare ticker loop was the bug: no pass
// until 24 hours after every deploy.
func TestMainRunsTheFreeReapSweepMinutesAfterStart(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	wired, direct := freeReapWiring(f)
	if wired != 1 {
		t.Fatalf("main.go must run the sweep as runFreeReapSweep(ctx, time.After(freeReapFirstPassDelay), t.C, svc.ReapIdleServers) once, in a goroutine that made t := time.NewTicker(freeReapEvery); found %d", wired)
	}
	if direct != 0 {
		t.Fatalf("main.go calls a reap sweep directly %d time(s): a sweep outside runFreeReapSweep has no pass after start", direct)
	}
}

// freeReapWiring counts the calls in f that run the free-reap sweep the one
// right way: runFreeReapSweep(ctx, time.After(freeReapFirstPassDelay), t.C,
// svc.ReapIdleServers), where the function literal around the call made
// t := time.NewTicker(freeReapEvery). direct counts calls of any reap sweep
// made any other way.
func freeReapWiring(f *ast.File) (wired, direct int) {
	isIdent := func(e ast.Expr, name string) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == name
	}
	// time.After(freeReapFirstPassDelay)
	isFirstPass := func(e ast.Expr) bool {
		c, ok := e.(*ast.CallExpr)
		return ok && callOf("time", "After")(c) && len(c.Args) == 1 && isIdent(c.Args[0], "freeReapFirstPassDelay")
	}
	// svc.ReapIdleServers, as a method value
	isReap := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "ReapIdleServers" && isIdent(sel.X, "svc")
	}
	// tickerIn: body has name := time.NewTicker(freeReapEvery)
	tickerIn := func(body *ast.BlockStmt, name string) bool {
		found := false
		ast.Inspect(body, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && len(as.Rhs) == 1 && isIdent(as.Lhs[0], name) {
				c, ok := as.Rhs[0].(*ast.CallExpr)
				found = found || ok && callOf("time", "NewTicker")(c) && len(c.Args) == 1 && isIdent(c.Args[0], "freeReapEvery")
			}
			return !found
		})
		return found
	}
	var stack []ast.Node // the nodes enclosing the one being visited
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		for _, sweep := range []string{"ReapIdleServers", "ReapUnusedFreeServers", "ReapIdlePaidServers"} {
			if callOf("*", sweep)(c) {
				direct++
			}
		}
		if !callOf("", "runFreeReapSweep")(c) || len(c.Args) != 4 || !isFirstPass(c.Args[1]) || !isReap(c.Args[3]) {
			return true
		}
		ticks, ok := c.Args[2].(*ast.SelectorExpr) // t.C
		if !ok || ticks.Sel.Name != "C" {
			return true
		}
		ticker, ok := ticks.X.(*ast.Ident)
		if !ok {
			return true
		}
		for i := len(stack) - 1; i >= 0; i-- {
			if lit, ok := stack[i].(*ast.FuncLit); ok {
				if tickerIn(lit.Body, ticker.Name) {
					wired++
				}
				break
			}
		}
		return true
	})
	return wired, direct
}
