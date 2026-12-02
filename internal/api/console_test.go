package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// consoleRouter wraps fakeRouter and overrides RunCommand/RunConsoleCommand so
// tests can control the output and record which commands were run. The two
// methods record into SEPARATE fields (rcon* / console*) so a test can prove
// which one the RPC actually called — RunCommand.PreferConsole picks between
// them, and a regression that routes an unflagged call to the console path
// must be visible as a non-empty console* field, not just a wrong delivery.
type consoleRouter struct {
	fakeRouter
	out      string
	delivery string
	err      error

	rconID, rconCmd       string
	consoleID, consoleCmd string
}

func (f *consoleRouter) RunCommand(_ context.Context, serverID, cmd string) (string, error) {
	f.rconID, f.rconCmd = serverID, cmd
	return f.out, f.err
}

func (f *consoleRouter) RunConsoleCommand(_ context.Context, serverID, cmd string) (string, string, error) {
	f.consoleID, f.consoleCmd = serverID, cmd
	return f.out, f.delivery, f.err
}

func consoleSvc(fc *fakeCache, con *consoleRouter) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, con)
}

func TestRunCommand(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Addr: "127.0.0.1:25600", State: "running", AccountID: "a"},
		"s2": {ID: "s2", Addr: "127.0.0.1:25601", State: "hibernated", AccountID: "a"},
	}}
	con := &consoleRouter{out: "Set the time to 1000"}
	svc := consoleSvc(fc, con)

	// running + valid, unflagged -> router.RunCommand (plain RCON) called with
	// id+command, output returned, delivery reported as "rcon". This is the
	// regression guard for the public :command endpoint (SDK/CLI/MCP, the paid
	// ttk_ "console" scope): a change that routes an unflagged call to the
	// console path instead must fail this test via the consoleID/consoleCmd
	// assertion below, since the console path returns an empty output.
	r, err := svc.RunCommand(ctx, &pb.RunCommandRequest{Id: "s1", Command: "time set day"})
	if err != nil || r.Output != "Set the time to 1000" {
		t.Fatalf("run: %+v %v", r, err)
	}
	if r.Delivery != "rcon" {
		t.Fatalf("Delivery = %q, want rcon", r.Delivery)
	}
	if con.rconID != "s1" || con.rconCmd != "time set day" {
		t.Fatalf("router.RunCommand got id=%q cmd=%q, want s1/time set day", con.rconID, con.rconCmd)
	}
	if con.consoleID != "" || con.consoleCmd != "" {
		t.Fatalf("router.RunConsoleCommand should NOT have been called for an unflagged request, got id=%q cmd=%q", con.consoleID, con.consoleCmd)
	}
	// not running -> FailedPrecondition
	if _, err := svc.RunCommand(ctx, &pb.RunCommandRequest{Id: "s2", Command: "say hi"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("hibernated code = %v", status.Code(err))
	}
	// stop/restart blocked -> InvalidArgument, on BOTH delivery paths. The gate
	// (isLifecycleCommand) sits ABOVE the `if r.PreferConsole` branch in
	// console.go; pinning only PreferConsole:false here would not fail if a
	// future refactor moved the gate below that branch — the exact Critical
	// this fix wave existed to prevent. Fresh router per (pc, cmd) pair so the
	// "never dispatched" assertion isn't contaminated by earlier calls above.
	for _, pc := range []bool{false, true} {
		for _, cmd := range []string{
			"STOP",                // bare
			"/stop",               // slash-prefixed — Paper accepts "/stop" over RCON too
			"minecraft:stop",      // namespaced form (L-5)
			"/bukkit:restart now", // namespaced restart with args
			"execute run stop",    // assistant review 2026-10-08, I2
			"//stop",
		} {
			bc := &consoleRouter{out: "should not be reached"}
			bsvc := consoleSvc(fc, bc)
			if _, err := bsvc.RunCommand(ctx, &pb.RunCommandRequest{Id: "s1", Command: cmd, PreferConsole: pc}); status.Code(err) != codes.InvalidArgument {
				t.Errorf("cmd=%q PreferConsole=%v: code = %v, want InvalidArgument", cmd, pc, status.Code(err))
			}
			if bc.rconID != "" || bc.rconCmd != "" || bc.consoleID != "" || bc.consoleCmd != "" {
				t.Errorf("cmd=%q PreferConsole=%v: router should NOT have been dispatched, got rcon=%q/%q console=%q/%q",
					cmd, pc, bc.rconID, bc.rconCmd, bc.consoleID, bc.consoleCmd)
			}
		}
	}
	// empty -> InvalidArgument
	if _, err := svc.RunCommand(ctx, &pb.RunCommandRequest{Id: "s1", Command: "   "}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty code = %v", status.Code(err))
	}
	// missing server -> NotFound
	if _, err := svc.RunCommand(ctx, &pb.RunCommandRequest{Id: "nope", Command: "say hi"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing code = %v", status.Code(err))
	}
}

func TestRunCommandRejectsEmbeddedNewline(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Addr: "127.0.0.1:25600", State: "running", AccountID: "a"},
	}}

	// The shim does `echo "$@" > fifo`: a newline would push a SECOND console
	// command through, straight past the stop/restart gate above. The newline
	// check sits ABOVE the `if r.PreferConsole` branch in console.go; run it
	// for both values so a future refactor that moves the check below that
	// branch fails THIS test, not just the false case.
	for _, pc := range []bool{false, true} {
		con := &consoleRouter{out: "should not be reached"}
		svc := consoleSvc(fc, con)
		for _, cmd := range []string{"say hi\nstop", "say hi\rstop", "say hi\r\nstop"} {
			if _, err := svc.RunCommand(ctx, &pb.RunCommandRequest{Id: "s1", Command: cmd, PreferConsole: pc}); status.Code(err) != codes.InvalidArgument {
				t.Errorf("PreferConsole=%v command %q: want InvalidArgument, got %v", pc, cmd, err)
			}
		}
		// Pin that rejection happens before the router is ever consulted — not
		// just that an error comes back. Neither delivery path was consulted,
		// for either PreferConsole value.
		if con.rconCmd != "" || con.rconID != "" {
			t.Errorf("PreferConsole=%v: router.RunCommand should not have been called, got id=%q cmd=%q", pc, con.rconID, con.rconCmd)
		}
		if con.consoleCmd != "" || con.consoleID != "" {
			t.Errorf("PreferConsole=%v: router.RunConsoleCommand should not have been called, got id=%q cmd=%q", pc, con.consoleID, con.consoleCmd)
		}
	}
}

func TestRunCommandReportsDelivery(t *testing.T) {
	// Cover both delivery strings explicitly: a bug that silently defaults
	// or drops "rcon" (e.g. only ever propagating "console") would pass a
	// test that checked "console" alone. Both cases go through the
	// PreferConsole=true -> RunConsoleCommand path; the underlying node can
	// itself report "rcon" (e.g. it fell back internally), and the RPC must
	// pass that through unchanged rather than hardcoding "console".
	for _, delivery := range []string{"console", "rcon"} {
		t.Run(delivery, func(t *testing.T) {
			ctx := ownerCtx("a")
			fc := &fakeCache{m: map[string]store.Server{
				"s1": {ID: "s1", Addr: "127.0.0.1:25600", State: "running", AccountID: "a"},
			}}
			con := &consoleRouter{out: "OK", delivery: delivery}
			svc := consoleSvc(fc, con)

			resp, err := svc.RunCommand(ctx, &pb.RunCommandRequest{Id: "s1", Command: "lp info", PreferConsole: true})
			if err != nil {
				t.Fatalf("RunCommand: %v", err)
			}
			if resp.Delivery != delivery {
				t.Errorf("Delivery = %q, want %q", resp.Delivery, delivery)
			}
			if con.consoleCmd != "lp info" {
				t.Errorf("router.RunConsoleCommand got %q, want %q", con.consoleCmd, "lp info")
			}
			if con.rconID != "" || con.rconCmd != "" {
				t.Errorf("router.RunCommand should not have been called when prefer_console is set, got id=%q cmd=%q", con.rconID, con.rconCmd)
			}
		})
	}
}

// TestRunCommandPreferConsoleOptIn is the mirror of the regression guard in
// TestRunCommand: a request that DOES set prefer_console must reach
// RunConsoleCommand (and never the plain RunCommand/RCON path), proving the
// field genuinely selects delivery rather than just decorating the response.
func TestRunCommandPreferConsoleOptIn(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Addr: "127.0.0.1:25600", State: "running", AccountID: "a"},
	}}
	con := &consoleRouter{out: "", delivery: "console"}
	svc := consoleSvc(fc, con)

	resp, err := svc.RunCommand(ctx, &pb.RunCommandRequest{Id: "s1", Command: "lp reload", PreferConsole: true})
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if resp.Delivery != "console" {
		t.Errorf("Delivery = %q, want console", resp.Delivery)
	}
	if con.consoleID != "s1" || con.consoleCmd != "lp reload" {
		t.Errorf("router.RunConsoleCommand got id=%q cmd=%q, want s1/lp reload", con.consoleID, con.consoleCmd)
	}
	if con.rconID != "" || con.rconCmd != "" {
		t.Errorf("router.RunCommand should NOT have been called when prefer_console is set, got id=%q cmd=%q", con.rconID, con.rconCmd)
	}
}
