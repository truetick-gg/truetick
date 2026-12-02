package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadProxyForwardingSecretTrimsTrailingNewline proves the helper strips
// surrounding whitespace: the itzg VELOCITY image may write forwarding.secret
// with a trailing newline, but the secret itself (a 32-char alnum token, per
// the 1c spike journal) must reach the HMAC verifier byte-for-byte, not with
// an extra \n riding along.
func TestReadProxyForwardingSecretTrimsTrailingNewline(t *testing.T) {
	dataRoot := t.TempDir()
	proxyID := "proxy-1"
	if err := os.MkdirAll(filepath.Join(dataRoot, proxyID), 0o755); err != nil {
		t.Fatal(err)
	}
	want := "aBcDeFgHiJkLmNoPqRsTuVwXyZ012345" // 32-char alnum, matches spike journal shape
	if err := os.WriteFile(filepath.Join(dataRoot, proxyID, "forwarding.secret"), []byte(want+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readProxyForwardingSecret(dataRoot, proxyID)
	if err != nil {
		t.Fatalf("readProxyForwardingSecret: %v", err)
	}
	if string(got) != want {
		t.Fatalf("readProxyForwardingSecret = %q, want %q", got, want)
	}
}

// TestReadProxyForwardingSecretNoTrailingNewline proves a file with no
// trailing newline (already exact) round-trips unchanged.
func TestReadProxyForwardingSecretNoTrailingNewline(t *testing.T) {
	dataRoot := t.TempDir()
	proxyID := "proxy-1"
	if err := os.MkdirAll(filepath.Join(dataRoot, proxyID), 0o755); err != nil {
		t.Fatal(err)
	}
	want := "aBcDeFgHiJkLmNoPqRsTuVwXyZ012345"
	if err := os.WriteFile(filepath.Join(dataRoot, proxyID, "forwarding.secret"), []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readProxyForwardingSecret(dataRoot, proxyID)
	if err != nil {
		t.Fatalf("readProxyForwardingSecret: %v", err)
	}
	if string(got) != want {
		t.Fatalf("readProxyForwardingSecret = %q, want %q", got, want)
	}
}

// TestReadProxyForwardingSecretMissingFileIsError proves a missing file (proxy
// isn't VELOCITY, or the network/proxy container hasn't booted yet) returns an
// error rather than a zero-value success — callers are expected to treat any
// error as "no secret available" and resolve the backend as normal.
func TestReadProxyForwardingSecretMissingFileIsError(t *testing.T) {
	dataRoot := t.TempDir()
	if _, err := readProxyForwardingSecret(dataRoot, "no-such-proxy"); err == nil {
		t.Fatal("expected an error for a missing forwarding.secret file, got nil")
	}
}
