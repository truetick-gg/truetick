//go:build linux

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The edge's resolve path reads a network's forwarding.secret out of the
// proxy's data dir on every port-routed resolve, as root, from a file the
// proxy's owner controls — their own jar runs as the game uid with that dir
// writable (findings sec-01 / rest:sec-01, batch B02). These pin that the read
// is confined to the proxy's own data dir the same way the network render's is
// (provision.ReadProxyForwardingSecret). Linux-only: they plant a real
// symlink and a FIFO.

const forwardingCanary = "SECRET_CANARY_DO_NOT_EXFILTRATE"

// proxyLayout makes <base>/root/<proxyID> and a sibling <base>/outside.
func proxyLayout(t *testing.T, proxyID string) (dataRoot, proxyDir, outside string) {
	t.Helper()
	base := t.TempDir()
	dataRoot = filepath.Join(base, "root")
	proxyDir = filepath.Join(dataRoot, proxyID)
	outside = filepath.Join(base, "outside")
	for _, d := range []string{proxyDir, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dataRoot, proxyDir, outside
}

// A forwarding.secret that links out of the proxy's data dir — to another
// tenant's file here — must be refused, not read: the resolve would otherwise
// verify against (and, via the render, the backend would carry) bytes the
// proxy's owner could never read themselves.
func TestJailReadProxyForwardingSecretRefusesEscape(t *testing.T) {
	dataRoot, proxyDir, outside := proxyLayout(t, "px")
	if err := os.WriteFile(filepath.Join(outside, "theirs"), []byte(forwardingCanary+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "outside", "theirs"), filepath.Join(proxyDir, "forwarding.secret")); err != nil {
		t.Fatal(err)
	}

	got, err := readProxyForwardingSecret(dataRoot, "px")
	if err == nil {
		t.Fatalf("read followed forwarding.secret out of the proxy's data dir and returned %q", got)
	}
}

// A FIFO at forwarding.secret must fail the read at once instead of parking the
// resolve until someone opens the other end.
func TestJailReadProxyForwardingSecretRefusesFIFOWithoutBlocking(t *testing.T) {
	dataRoot, proxyDir, _ := proxyLayout(t, "px")
	fifo := filepath.Join(proxyDir, "forwarding.secret")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := readProxyForwardingSecret(dataRoot, "px")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("read of a FIFO forwarding.secret returned nil; want an error")
		}
	case <-time.After(5 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			_ = f.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		}
		t.Fatal("read of a FIFO forwarding.secret blocked: the open needs O_NONBLOCK and a regular-file check")
	}
}
