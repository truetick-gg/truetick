package discordbot

import (
	"context"
	"testing"

	"google.golang.org/grpc/metadata"
)

// The API verifies the caller via x-account-id. accCtx must forward both the
// service-auth key AND the asserted account on account/server-scoped calls; ctx
// (bot-only RPCs) must NOT leak an account.
func TestAccCtxAttachesAccountAndKey(t *testing.T) {
	g := &grpcCP{apiKey: "svc-key"}
	md, ok := metadata.FromOutgoingContext(g.accCtx(context.Background(), "acct-123"))
	if !ok {
		t.Fatal("no outgoing metadata")
	}
	if got := md.Get("x-account-id"); len(got) != 1 || got[0] != "acct-123" {
		t.Fatalf("x-account-id = %v, want [acct-123]", got)
	}
	if got := md.Get("x-api-key"); len(got) != 1 || got[0] != "svc-key" {
		t.Fatalf("x-api-key = %v, want [svc-key]", got)
	}
	if got := md.Get("x-actor-kind"); len(got) != 1 || got[0] != "account" {
		t.Fatalf("x-actor-kind = %v, want [account]", got)
	}
}

func TestCtxOmitsAccount(t *testing.T) {
	g := &grpcCP{apiKey: "svc-key"}
	md, _ := metadata.FromOutgoingContext(g.ctx(context.Background()))
	if got := md.Get("x-account-id"); len(got) != 0 {
		t.Fatalf("bot-only ctx must not carry x-account-id, got %v", got)
	}
	if got := md.Get("x-api-key"); len(got) != 1 || got[0] != "svc-key" {
		t.Fatalf("x-api-key = %v, want [svc-key]", got)
	}
}
