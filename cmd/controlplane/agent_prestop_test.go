package main

import (
	"context"
	"errors"
	"testing"

	"mchost/internal/lifecycle"
)

// fakeRconConn is a minimal in-memory rconConn recording every command sent to
// it, standing in for a live *rcon.Conn dial (mirrors fakeConn in
// internal/serverstats/collector_test.go, the package's existing pattern for
// faking an RCON connection in tests).
type fakeRconConn struct {
	calls   []string
	execErr error
	closed  bool
}

func (f *fakeRconConn) Exec(cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if f.execErr != nil {
		return "", f.execErr
	}
	return "", nil
}

func (f *fakeRconConn) Close() error {
	f.closed = true
	return nil
}

// TestAgentPreStopFlushVanillaSendsFlushWithArg covers the common core family
// (Paper/Purpur/Vanilla/Forge/...): the flush command is "save-all flush".
func TestAgentPreStopFlushVanillaSendsFlushWithArg(t *testing.T) {
	conn := &fakeRconConn{}
	get := func(id string) (lifecycle.ServerRecord, bool) {
		return lifecycle.ServerRecord{ID: id, Addr: "127.0.0.1:25565", Type: "PAPER"}, true
	}
	dial := func(addr string) (rconConn, error) {
		if addr != "127.0.0.1:25575" { // offset 10 applied to the game port, per provision.RconAddr
			t.Fatalf("dial addr = %q, want 127.0.0.1:25575", addr)
		}
		return conn, nil
	}

	hook := agentPreStopFlush(get, dial, 10)
	if err := hook(context.Background(), "srv-1"); err != nil {
		t.Fatalf("hook returned error: %v", err)
	}
	if len(conn.calls) != 1 || conn.calls[0] != "save-all flush" {
		t.Fatalf("calls = %v, want [save-all flush]", conn.calls)
	}
	if !conn.closed {
		t.Fatalf("rcon connection was not closed")
	}
}

// TestAgentPreStopFlushPumpkinSendsBareSaveAll covers Pumpkin's argument-less
// save-all (its save-all command takes no "flush" argument, see savecmds.go).
// This is also the core that matters most in practice: 2026-07-26 measurement
// established Pumpkin never exits on SIGTERM, so the container rides out the
// full stop-grace window and gets SIGKILLed unless this flush lands first.
func TestAgentPreStopFlushPumpkinSendsBareSaveAll(t *testing.T) {
	conn := &fakeRconConn{}
	get := func(id string) (lifecycle.ServerRecord, bool) {
		return lifecycle.ServerRecord{ID: id, Addr: "127.0.0.1:25565", Type: "PUMPKIN"}, true
	}
	dial := func(string) (rconConn, error) { return conn, nil }

	hook := agentPreStopFlush(get, dial, 10)
	if err := hook(context.Background(), "srv-2"); err != nil {
		t.Fatalf("hook returned error: %v", err)
	}
	if len(conn.calls) != 1 || conn.calls[0] != "save-all" {
		t.Fatalf("calls = %v, want [save-all]", conn.calls)
	}
}

// TestAgentPreStopFlushUnknownServerIsNoop documents the best-effort contract
// (lifecycle.ControllerConfig.PreStop): a server absent from the store (e.g.
// already evicted) must not error or attempt a dial.
func TestAgentPreStopFlushUnknownServerIsNoop(t *testing.T) {
	get := func(string) (lifecycle.ServerRecord, bool) { return lifecycle.ServerRecord{}, false }
	dial := func(string) (rconConn, error) {
		t.Fatalf("dial must not be called for an unknown server")
		return nil, nil
	}

	hook := agentPreStopFlush(get, dial, 10)
	if err := hook(context.Background(), "missing"); err != nil {
		t.Fatalf("hook returned error: %v", err)
	}
}

// TestAgentPreStopFlushNoAddrIsNoop covers a hibernated/never-started server
// (empty Addr): there is nothing to dial, so the hook must no-op rather than
// attempt provision.RconAddr on an empty string.
func TestAgentPreStopFlushNoAddrIsNoop(t *testing.T) {
	get := func(id string) (lifecycle.ServerRecord, bool) {
		return lifecycle.ServerRecord{ID: id, Type: "PAPER"}, true
	}
	dial := func(string) (rconConn, error) {
		t.Fatalf("dial must not be called when Addr is empty")
		return nil, nil
	}

	hook := agentPreStopFlush(get, dial, 10)
	if err := hook(context.Background(), "asleep"); err != nil {
		t.Fatalf("hook returned error: %v", err)
	}
}

// TestAgentPreStopFlushDialFailureIsNoop covers a dead/unreachable RCON port:
// the stop must proceed (nil error), never block on an unreachable server.
func TestAgentPreStopFlushDialFailureIsNoop(t *testing.T) {
	get := func(id string) (lifecycle.ServerRecord, bool) {
		return lifecycle.ServerRecord{ID: id, Addr: "127.0.0.1:25565", Type: "PAPER"}, true
	}
	dial := func(string) (rconConn, error) { return nil, errors.New("connection refused") }

	hook := agentPreStopFlush(get, dial, 10)
	if err := hook(context.Background(), "srv-3"); err != nil {
		t.Fatalf("hook returned error: %v", err)
	}
}

// TestAgentPreStopFlushExecFailureIsNoop covers a live connection whose flush
// command itself errors (e.g. bad rcon password): still best-effort, and the
// connection must still be closed.
func TestAgentPreStopFlushExecFailureIsNoop(t *testing.T) {
	conn := &fakeRconConn{execErr: errors.New("bad rcon password")}
	get := func(id string) (lifecycle.ServerRecord, bool) {
		return lifecycle.ServerRecord{ID: id, Addr: "127.0.0.1:25565", Type: "PAPER"}, true
	}
	dial := func(string) (rconConn, error) { return conn, nil }

	hook := agentPreStopFlush(get, dial, 10)
	if err := hook(context.Background(), "srv-4"); err != nil {
		t.Fatalf("hook returned error: %v", err)
	}
	if !conn.closed {
		t.Fatalf("rcon connection was not closed after exec failure")
	}
}
