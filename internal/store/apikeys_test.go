package store

import (
	"context"
	"errors"
	"testing"

	"mchost/internal/apikey"
)

func TestApiKeyLifecycle(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)

	id, secret, prefix, err := s.CreateApiKey(ctx, acc, "ci-bot", []string{"servers:read", "servers:write"})
	if err != nil || id == "" || prefix != secret[:12] {
		t.Fatalf("create: id=%q prefix=%q err=%v", id, prefix, err)
	}

	// Resolve by the plaintext secret.
	auth, ok, err := s.ResolveApiKey(ctx, secret)
	if err != nil || !ok || auth.AccountID != acc {
		t.Fatalf("resolve: auth=%+v ok=%v err=%v", auth, ok, err)
	}
	if len(auth.Scopes) != 2 || auth.Scopes[0] != "servers:read" {
		t.Fatalf("scopes = %v", auth.Scopes)
	}

	// Unknown secret → not ok.
	if _, ok, _ := s.ResolveApiKey(ctx, "ttk_nope"); ok {
		t.Fatal("unknown secret resolved ok")
	}

	// List (no secret leaked).
	list, err := s.ListApiKeys(ctx, acc)
	if err != nil || len(list) != 1 || list[0].Prefix != prefix || list[0].Revoked {
		t.Fatalf("list = %+v err=%v", list, err)
	}

	// Revoke → resolve fails.
	if err := s.RevokeApiKey(ctx, acc, id); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, ok, _ := s.ResolveApiKey(ctx, secret); ok {
		t.Fatal("revoked key still resolves")
	}
	// Cross-account revoke → ErrApiKeyNotFound.
	id2, _, _, _ := s.CreateApiKey(ctx, acc, "k2", []string{"console"})
	other := seedAccount(t, s)
	if err := s.RevokeApiKey(ctx, other, id2); !errors.Is(err, ErrApiKeyNotFound) {
		t.Fatalf("cross-account revoke: want ErrApiKeyNotFound, got %v", err)
	}
	_ = apikey.Prefix
}
