package sftp

import (
	"path/filepath"
	"testing"
)

func TestLoadOrCreateHostKeyStable(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "host_ed25519")

	s1, err := LoadOrCreateHostKey(p)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	s2, err := LoadOrCreateHostKey(p)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	// Same persisted key → identical public key marshalling.
	if string(s1.PublicKey().Marshal()) != string(s2.PublicKey().Marshal()) {
		t.Fatal("reloaded host key differs from the persisted one")
	}
}
