package apikey

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		secret, prefix, hash, err := Generate()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(secret, "ttk_") {
			t.Fatalf("secret missing prefix: %q", secret)
		}
		if prefix != secret[:12] {
			t.Fatalf("prefix = %q, want %q", prefix, secret[:12])
		}
		if !bytes.Equal(hash, Hash(secret)) {
			t.Fatal("Generate hash != Hash(secret)")
		}
		if want := sha256.Sum256([]byte(secret)); !bytes.Equal(hash, want[:]) {
			t.Fatal("hash is not sha256(secret)")
		}
		seen[secret] = true
	}
	if len(seen) < 199 {
		t.Fatalf("only %d distinct of 200 — not random", len(seen))
	}
}

func TestGenerateWithAppPrefix(t *testing.T) {
	secret, display, hash, err := GenerateWith(AppPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "tta_") {
		t.Fatalf("secret missing tta_ prefix: %q", secret)
	}
	if len(secret) != 47 {
		t.Fatalf("len(secret) = %d, want 47", len(secret))
	}
	if display != secret[:12] {
		t.Fatalf("display = %q, want %q", display, secret[:12])
	}
	if !bytes.Equal(hash, Hash(secret)) {
		t.Fatal("GenerateWith hash != Hash(secret)")
	}
}
