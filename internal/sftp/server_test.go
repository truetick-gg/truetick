package sftp

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func startTestServer(t *testing.T, dataRoot string, auth Authenticator) string {
	t.Helper()
	srv, err := New(Config{
		HostKeyPath: filepath.Join(t.TempDir(), "hk"),
		DataRoot:    dataRoot,
		Auth:        auth,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

func dial(t *testing.T, addr, user, pass string) (*sftp.Client, error) {
	t.Helper()
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.Password(pass)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	conn, err := ssh.Dial("tcp", addr, cfg)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { conn.Close() })
	return sftp.NewClient(conn)
}

func TestServerAddrAndAuthLimit(t *testing.T) {
	dataRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{
		HostKeyPath: filepath.Join(t.TempDir(), "hk"),
		DataRoot:    dataRoot,
		Auth:        func(id, pass string) bool { return id == "s1" && pass == "good" },
		AuthFailMax: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go srv.Serve(ln)
	t.Cleanup(func() { ln.Close() })

	// Addr() reflects the bound listener.
	if srv.Addr() != ln.Addr().String() {
		t.Fatalf("Addr()=%q want %q", srv.Addr(), ln.Addr().String())
	}

	addr := ln.Addr().String()
	// Two failed logins from this host, then the limiter should refuse further attempts.
	_, _ = dial(t, addr, "s1", "bad")
	_, _ = dial(t, addr, "s1", "bad")
	// The server records each failure in its per-connection goroutine, which can lag the
	// client's dial return; wait until both are registered so the 3rd attempt can't race
	// ahead of the 2nd failure and slip through.
	deadline := time.Now().Add(2 * time.Second)
	for srv.limiter.allow("127.0.0.1") {
		if time.Now().After(deadline) {
			t.Fatal("limiter never registered the failed logins")
		}
		time.Sleep(time.Millisecond)
	}
	// The 3rd attempt is blocked at the connection level (handshake refused).
	if _, err := dial(t, addr, "s1", "good"); err == nil {
		t.Fatal("expected the rate-limiter to block after repeated failures")
	}
}

func TestServerAuthAndJailedSession(t *testing.T) {
	dataRoot := t.TempDir()
	// Server "s1" exists with data; "s1" password is "good".
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	auth := func(serverID, password string) bool { return serverID == "s1" && password == "good" }
	addr := startTestServer(t, dataRoot, auth)

	// Wrong password → auth rejected.
	if _, err := dial(t, addr, "s1", "bad"); err == nil {
		t.Fatal("expected auth failure for wrong password")
	}
	// Unknown user → auth rejected (same failure, no oracle).
	if _, err := dial(t, addr, "nope", "good"); err == nil {
		t.Fatal("expected auth failure for unknown user")
	}

	// Correct creds → jailed session works.
	cl, err := dial(t, addr, "s1", "good")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	defer cl.Close()

	f, err := cl.Create("hello.txt")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := f.Write([]byte("world")); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.Close()

	// File landed inside s1's jail on disk.
	b, err := os.ReadFile(filepath.Join(dataRoot, "s1", "hello.txt"))
	if err != nil || string(b) != "world" {
		t.Fatalf("on-disk = %q err=%v", b, err)
	}
	// Listing works.
	entries, err := cl.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "hello.txt" {
		t.Fatalf("readdir got %d entries", len(entries))
	}
}
