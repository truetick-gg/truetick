package proxy

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// freeTCPPort reserves an ephemeral loopback port, releases it immediately,
// and returns the port number — the "гочи" pattern for these tests: a
// PortBinding needs a concrete port number (not 0/auto), but a hardcoded
// literal would collide across parallel test runs, so we borrow the OS's
// auto-assignment once and reuse the number.
func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// waitForDial retries dialing addr until it succeeds or the timeout elapses.
func waitForDial(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return
		}
		lastErr = err
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s to accept connections: %v", addr, lastErr)
}

// waitForDialFail retries dialing addr until it starts failing (listener
// closed) or the timeout elapses.
func waitForDialFail(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err != nil {
			return
		}
		_ = c.Close()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s to stop accepting connections", addr)
}

// syncBuffer is a mutex-guarded bytes.Buffer so log output can be captured
// safely while the reconcile goroutine may still be writing to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRunNetworkPortsOpensListenerForNewBinding(t *testing.T) {
	port := freeTCPPort(t)
	fetch := func() ([]PortBinding, error) {
		return []PortBinding{{Port: port, ServerID: "s1"}}, nil
	}
	handled := make(chan string, 1)
	handle := func(conn net.Conn, serverID string) {
		handled <- serverID
		_ = conn.Close()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunNetworkPorts(ctx, fetch, []string{"127.0.0.1"}, 20*time.Millisecond, func() {}, func() {}, handle)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitForDial(t, addr, 2*time.Second)

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case id := <-handled:
		if id != "s1" {
			t.Fatalf("handle called with serverID %q, want s1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handle was never invoked for the new listener")
	}
}

func TestRunNetworkPortsClosesListenerForRemovedBinding(t *testing.T) {
	port := freeTCPPort(t)
	var mu sync.Mutex
	bindings := []PortBinding{{Port: port, ServerID: "s1"}}
	fetch := func() ([]PortBinding, error) {
		mu.Lock()
		defer mu.Unlock()
		out := make([]PortBinding, len(bindings))
		copy(out, bindings)
		return out, nil
	}
	handle := func(conn net.Conn, serverID string) { _ = conn.Close() }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunNetworkPorts(ctx, fetch, []string{"127.0.0.1"}, 20*time.Millisecond, func() {}, func() {}, handle)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitForDial(t, addr, 2*time.Second)

	mu.Lock()
	bindings = nil
	mu.Unlock()

	waitForDialFail(t, addr, 2*time.Second)
}

func TestRunNetworkPortsFetchErrorKeepsExistingListeners(t *testing.T) {
	port := freeTCPPort(t)
	var mu sync.Mutex
	failing := false
	fetch := func() ([]PortBinding, error) {
		mu.Lock()
		defer mu.Unlock()
		if failing {
			return nil, fmt.Errorf("simulated control-plane blip")
		}
		return []PortBinding{{Port: port, ServerID: "s1"}}, nil
	}
	handle := func(conn net.Conn, serverID string) { _ = conn.Close() }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunNetworkPorts(ctx, fetch, []string{"127.0.0.1"}, 15*time.Millisecond, func() {}, func() {}, handle)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitForDial(t, addr, 2*time.Second)

	mu.Lock()
	failing = true
	mu.Unlock()

	// Give several fetch-erroring ticks a chance to run — the listener must
	// stay up throughout.
	time.Sleep(150 * time.Millisecond)
	waitForDial(t, addr, 2*time.Second)
}

func TestRunNetworkPortsUpdatesServerIDOnSamePort(t *testing.T) {
	port := freeTCPPort(t)
	var mu sync.Mutex
	serverID := "s1"
	fetch := func() ([]PortBinding, error) {
		mu.Lock()
		defer mu.Unlock()
		return []PortBinding{{Port: port, ServerID: serverID}}, nil
	}
	handled := make(chan string, 4)
	handle := func(conn net.Conn, id string) {
		handled <- id
		_ = conn.Close()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunNetworkPorts(ctx, fetch, []string{"127.0.0.1"}, 20*time.Millisecond, func() {}, func() {}, handle)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitForDial(t, addr, 2*time.Second)

	mu.Lock()
	serverID = "s2"
	mu.Unlock()

	// Poll dial+handle until the routed id flips to s2 (reconcile ticks every
	// 20ms; give it generous headroom).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		_ = c.Close()
		select {
		case id := <-handled:
			if id == "s2" {
				return
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatal("port was never re-routed to the updated server id s2")
}

// TestRunNetworkPortsBindFailureOnOneIPWarnsOnceAndContinues exercises the
// same failure class as the plan's Global-Constraints scenario (the docker0
// gateway missing on a machine without Docker), but deterministically:
// 192.0.2.1 is TEST-NET-1 (RFC 5737), never assigned to a local interface
// anywhere, so binding it fails on every machine. The reconciler must still
// bring up the listener on the good IP (127.0.0.1), and must log the bind
// failure at most once per IP even though two ports are opened in the same
// reconcile pass.
func TestRunNetworkPortsBindFailureOnOneIPWarnsOnceAndContinues(t *testing.T) {
	p1 := freeTCPPort(t)
	p2 := freeTCPPort(t)

	var logBuf syncBuffer
	origOut := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&logBuf)
	defer func() { log.SetOutput(origOut); log.SetFlags(origFlags) }()

	fetch := func() ([]PortBinding, error) {
		return []PortBinding{{Port: p1, ServerID: "s1"}, {Port: p2, ServerID: "s2"}}, nil
	}
	handle := func(conn net.Conn, serverID string) { _ = conn.Close() }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunNetworkPorts(ctx, fetch, []string{"127.0.0.1", "192.0.2.1"}, 20*time.Millisecond, func() {}, func() {}, handle)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	waitForDial(t, fmt.Sprintf("127.0.0.1:%d", p1), 2*time.Second)
	waitForDial(t, fmt.Sprintf("127.0.0.1:%d", p2), 2*time.Second)

	// Count WARN LINES, not substring occurrences: a single warning line
	// legitimately mentions the failing address more than once (once in the
	// dialed addr, once inside net.Listen's own error text). The
	// "suppressed" clause is unique to the warn call itself, so counting it
	// counts log lines, i.e. actual warn() invocations.
	count := strings.Count(logBuf.String(), "further bind failures on 192.0.2.1 suppressed")
	if count != 1 {
		t.Fatalf("expected exactly one warn line mentioning 192.0.2.1 (warn-once-per-IP), got %d:\n%s", count, logBuf.String())
	}
}

// TestRunNetworkPortsPublicBindsAllInterfaces proves a Public:true binding
// binds 0.0.0.0 regardless of the reconciler's configured bindIPs (external
// backend port, phase 2 of external-backend-port work): bindIPs deliberately
// does NOT include the loopback address dialed below (192.0.2.1 is TEST-NET-1,
// never assigned to a real interface), so the ONLY way this connection can
// succeed is if openPort widened the bind set for this one binding to
// 0.0.0.0 — r.bindIPs itself must stay untouched (network-member ports must
// stay node-local, never widened by a sibling Public binding).
func TestRunNetworkPortsPublicBindsAllInterfaces(t *testing.T) {
	port := freeTCPPort(t)
	fetch := func() ([]PortBinding, error) {
		return []PortBinding{{Port: port, ServerID: "eb", Public: true}}, nil
	}
	handled := make(chan string, 1)
	handle := func(conn net.Conn, serverID string) {
		handled <- serverID
		_ = conn.Close()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunNetworkPorts(ctx, fetch, []string{"192.0.2.1"}, 20*time.Millisecond, func() {}, func() {}, handle)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitForDial(t, addr, 2*time.Second)

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	select {
	case id := <-handled:
		if id != "eb" {
			t.Fatalf("want eb, got %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handle never called — public binding did not bind 0.0.0.0")
	}
}

// ---------------------------------------------------------------------------
// Shared connection budget (fix wave 1, F1 — review of task 5)
// ---------------------------------------------------------------------------

// TestRunNetworkPortsSharesConnBudgetWithServe proves the network-port accept
// path shares ONE Proxy-wide connection budget with Serve, not an unbounded
// goroutine-per-connection path of its own: with the budget's single slot
// already held (standing in for a busy hostname-path connection), a new
// connection accepted on a network port must wait — its handle must NOT run
// — until a slot is released, exactly mirroring how Serve pauses Accept when
// p.d.MaxConns is exhausted (docstring on Serve: "Accept pauses ... kernel
// backlog absorbs the slack"). Before the fix this test guards, the
// network-port accept loop had no acquire/release at all and would have
// invoked handle immediately regardless of budget state.
func TestRunNetworkPortsSharesConnBudgetWithServe(t *testing.T) {
	p := New(Deps{MaxConns: 1})
	p.Acquire() // simulate the hostname path holding the one shared slot

	port := freeTCPPort(t)
	fetch := func() ([]PortBinding, error) {
		return []PortBinding{{Port: port, ServerID: "s1"}}, nil
	}
	handled := make(chan string, 1)
	handle := func(conn net.Conn, serverID string) {
		handled <- serverID
		_ = conn.Close()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunNetworkPorts(ctx, fetch, []string{"127.0.0.1"}, 20*time.Millisecond, p.Acquire, p.Release, handle)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	waitForDial(t, addr, 2*time.Second)

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	select {
	case <-handled:
		t.Fatal("handle ran on the network-port path while the shared budget was fully held — network-port accept must wait for a slot, same as Serve")
	case <-time.After(200 * time.Millisecond):
		// Expected: still waiting on the exhausted shared budget.
	}

	p.Release() // hostname path frees its slot

	select {
	case id := <-handled:
		if id != "s1" {
			t.Fatalf("handle called with serverID %q, want s1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handle was never invoked after the shared budget freed up")
	}
}

// ---------------------------------------------------------------------------
// Accept resilience (B19, wake-14)
// ---------------------------------------------------------------------------

type acceptResult struct {
	c   net.Conn
	err error
}

// seqListener hands out a scripted sequence of Accept results, then blocks
// until Close and reports net.ErrClosed — a real listener that hit a
// transient error (EMFILE) and then recovered.
type seqListener struct {
	mu      sync.Mutex
	results []acceptResult
	closed  chan struct{}
	once    sync.Once
}

func newSeqListener(results ...acceptResult) *seqListener {
	return &seqListener{results: results, closed: make(chan struct{})}
}

func (l *seqListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if len(l.results) > 0 {
		r := l.results[0]
		l.results = l.results[1:]
		l.mu.Unlock()
		return r.c, r.err
	}
	l.mu.Unlock()
	<-l.closed
	return nil, net.ErrClosed
}

func (l *seqListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *seqListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 25601} }

// TestNetPortAcceptLoopRetries: one transient Accept error (EMFILE under FD
// pressure) used to end a network port's accept loop for good. The listener
// stayed in r.bindings, so reconcile never reopened it, and the Velocity
// member or external backend behind that port stayed unreachable until the
// edge — which is outside CD — was redeployed by hand. Serve already rode
// such errors out; the network-port loop must too.
func TestNetPortAcceptLoopRetries(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	ln := newSeqListener(acceptResult{err: tempAcceptErr{}}, acceptResult{c: c1})
	handled := make(chan string, 1)
	r := &portReconciler{
		acquire: func() {},
		release: func() {},
		handle:  func(conn net.Conn, id string) { handled <- id },
	}
	done := make(chan struct{})
	go func() { r.acceptLoop(ln, "s1"); close(done) }()

	select {
	case id := <-handled:
		if id != "s1" {
			t.Fatalf("handle called with serverID %q, want s1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the connection after a transient Accept error was never handled: the accept loop gave up")
	}
	_ = ln.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("acceptLoop did not return after its listener was closed")
	}
}
