package sftp

import (
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// sec-07: an SFTP password check is one argon2id verify, run on the goroutine
// of a connection that has not authenticated yet, in the process that also
// runs the wake proxy, metering and provisioning. These tests pin the bounds
// on how many of them can be in flight, and how failures are charged.

// startCfgServer starts a daemon over cfg (host key and data root filled in)
// and returns it with its listening address.
func startCfgServer(t *testing.T, cfg Config) (*Server, string) {
	t.Helper()
	cfg.HostKeyPath = filepath.Join(t.TempDir(), "hk")
	if cfg.DataRoot == "" {
		cfg.DataRoot = t.TempDir()
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return srv, ln.Addr().String()
}

// gaugeAuth stands in for the argon2id verify behind Config.Auth: it holds
// for hold, counts calls and records the most that ran at once. "good" is
// the password of server "s1".
type gaugeAuth struct {
	hold     time.Duration
	calls    atomic.Int32
	inflight atomic.Int32
	peak     atomic.Int32
}

func (g *gaugeAuth) auth(serverID, password string) bool {
	g.calls.Add(1)
	n := g.inflight.Add(1)
	for p := g.peak.Load(); n > p && !g.peak.CompareAndSwap(p, n); p = g.peak.Load() {
	}
	time.Sleep(g.hold)
	g.inflight.Add(-1)
	return serverID == "s1" && password == "good"
}

// login runs one SSH handshake offering password up to tries times on the
// same connection, and closes the connection if it authenticates.
func login(addr, user, password string, tries int) error {
	auth := ssh.RetryableAuthMethod(ssh.PasswordCallback(func() (string, error) { return password, nil }), tries)
	c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{auth},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	})
	if err != nil {
		return err
	}
	return c.Close()
}

// TestServerBoundsConcurrentPasswordChecks: 50 parallel handshakes never run
// more password checks at once than the node-wide cap, nor — all coming from
// one address — more than that address's cap on pre-auth connections. Before
// the fix nothing bounded either: N sockets held N×64 MiB of argon2 memory.
func TestServerBoundsConcurrentPasswordChecks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cfg      Config
		wantPeak int32
	}{
		{"node-wide check cap", Config{MaxConcurrentAuth: 4, MaxPreauthPerIP: 1000}, 4},
		{"per-IP pre-auth cap", Config{MaxConcurrentAuth: 1000, MaxPreauthPerIP: 3}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &gaugeAuth{hold: 300 * time.Millisecond}
			cfg := tc.cfg
			cfg.Auth = g.auth
			cfg.AuthFailMax = 1_000_000 // keep the failure limiter out of this measurement
			_, addr := startCfgServer(t, cfg)

			var wg sync.WaitGroup
			for i := 0; i < 50; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = login(addr, "s1", "bad", 1)
				}()
			}
			wg.Wait()

			if peak := g.peak.Load(); peak > tc.wantPeak {
				t.Fatalf("%d password checks ran at once, want at most %d", peak, tc.wantPeak)
			}
			if g.calls.Load() == 0 {
				t.Fatal("no password check ran at all — the bound above proves nothing")
			}
			// Every slot comes back: a real login after the burst works. A
			// pre-auth slot frees when the server sees its connection end,
			// which can trail the client's return by a moment.
			deadline := time.Now().Add(5 * time.Second)
			for err := login(addr, "s1", "good", 1); err != nil; err = login(addr, "s1", "good", 1) {
				if time.Now().After(deadline) {
					t.Fatalf("login after the burst: %v — a slot was not released", err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

// readBanner reads what the server sends first on a raw TCP connection:
// true for an SSH version banner (the connection was admitted), false when
// the server closed it without one (refused). A connection neither served nor
// closed within the deadline fails the test.
func readBanner(t *testing.T, c net.Conn) bool {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	if n > 0 {
		return strings.HasPrefix(string(buf[:n]), "SSH-2.0-")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("connection neither served a banner nor closed")
	}
	return false
}

func rawDial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// TestServerRefusesPreauthConnectionsOverPerIPCap: connections that have not
// authenticated are capped per source address, so idle or slow handshakes
// from one address cannot pile up; one over the cap is closed before the
// banner, and a slot frees when a pre-auth connection ends.
func TestServerRefusesPreauthConnectionsOverPerIPCap(t *testing.T) {
	_, addr := startCfgServer(t, Config{
		Auth:             func(string, string) bool { return false },
		MaxPreauthPerIP:  3,
		AuthFailMax:      1_000_000,
		HandshakeTimeout: 30 * time.Second,
	})
	var held []net.Conn
	for i := 0; i < 3; i++ {
		c := rawDial(t, addr)
		if !readBanner(t, c) {
			t.Fatalf("pre-auth connection %d, within the cap of 3, was refused", i+1)
		}
		held = append(held, c)
	}
	if readBanner(t, rawDial(t, addr)) {
		t.Fatal("a 4th concurrent pre-auth connection from one address was served")
	}

	held[0].Close()
	deadline := time.Now().Add(5 * time.Second)
	for !readBanner(t, rawDial(t, addr)) {
		if time.Now().After(deadline) {
			t.Fatal("no slot freed after a pre-auth connection ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestServerChargesEveryFailedPasswordAttempt: the failure limiter used to be
// charged once per failed handshake, after it ended — one connection could
// try MaxAuthTries passwords for a single charge. Each failed password now
// counts the moment it fails.
func TestServerChargesEveryFailedPasswordAttempt(t *testing.T) {
	g := &gaugeAuth{}
	srv, addr := startCfgServer(t, Config{Auth: g.auth, AuthFailMax: 3})

	if err := login(addr, "s1", "bad", 3); err == nil {
		t.Fatal("login with a wrong password succeeded")
	}
	if got := g.calls.Load(); got != 3 {
		t.Fatalf("precondition: the server checked %d passwords, want the client's 3", got)
	}
	if srv.limiter.allow("127.0.0.1") {
		t.Fatal("3 failed passwords did not use up a budget of 3")
	}
}

// TestServerChargesAHandshakeThatOffersNoPassword: a connection that ends its
// handshake without ever offering a password — a scanner, a timeout, a client
// that gave up — is still charged once, as every failed handshake was before
// passwords were charged one by one. Otherwise one address could run key
// exchanges back to back without ever meeting the limiter.
func TestServerChargesAHandshakeThatOffersNoPassword(t *testing.T) {
	srv, addr := startCfgServer(t, Config{Auth: func(string, string) bool { return false }, AuthFailMax: 1})

	c := rawDial(t, addr)
	if !readBanner(t, c) {
		t.Fatal("precondition: the first connection from a clean address was refused")
	}
	c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for srv.limiter.allow("127.0.0.1") {
		if time.Now().After(deadline) {
			t.Fatal("a handshake that ended without a password attempt was never charged")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestServerStopsCheckingOnceTheBudgetIsSpent: a connection admitted while its
// address still had budget may not keep spending argon2 verifies after the
// budget runs out mid-connection.
func TestServerStopsCheckingOnceTheBudgetIsSpent(t *testing.T) {
	g := &gaugeAuth{}
	_, addr := startCfgServer(t, Config{Auth: g.auth, AuthFailMax: 2})

	_ = login(addr, "s1", "bad", 3)
	if got := g.calls.Load(); got != 2 {
		t.Fatalf("the server ran %d password checks, want 2 — the 3rd came after a budget of 2 was spent", got)
	}
}

// TestServerRefusesCheckOverCapWithoutCharging: with every check slot busy an
// attempt is refused at once — never queued, never verified — and, having
// checked no password, is not charged to its address: filling the slots must
// not lock real users out.
func TestServerRefusesCheckOverCapWithoutCharging(t *testing.T) {
	var calls atomic.Int32
	busy, release := make(chan struct{}), make(chan struct{})
	auth := func(serverID, password string) bool {
		calls.Add(1)
		if password == "slow" {
			close(busy)
			<-release
		}
		return serverID == "s1" && (password == "slow" || password == "good")
	}
	srv, addr := startCfgServer(t, Config{Auth: auth, MaxConcurrentAuth: 1, AuthFailMax: 1})

	slow := make(chan error, 1)
	go func() { slow <- login(addr, "s1", "slow", 1) }()
	<-busy // the only check slot is taken

	if err := login(addr, "s1", "good", 1); err == nil {
		t.Fatal("a login was verified while the only check slot was busy")
	}
	close(release)
	if err := <-slow; err != nil {
		t.Fatalf("the slow login: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("%d password checks ran, want 1 — the refused attempt must not reach the verify", got)
	}
	if !srv.limiter.allow("127.0.0.1") {
		t.Error("an attempt refused for lack of a check slot was charged to its address")
	}
	if err := login(addr, "s1", "good", 1); err != nil {
		t.Fatalf("login once the slot is free: %v", err)
	}
}
