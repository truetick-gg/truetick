package store

import (
	"context"
	"testing"
	"time"
)

func TestJoinTokenIssueConsumeSingleUse(t *testing.T) {
	s := freshStore(t) // reuse the package's existing test-store helper + TEST_DATABASE_URL skip
	ctx := context.Background()

	const hash = "deadbeefhash"
	if err := s.IssueJoinToken(ctx, hash, "eu-burst-7", time.Now().Add(15*time.Minute)); err != nil {
		t.Fatalf("IssueJoinToken: %v", err)
	}
	// First consume succeeds and returns the node id.
	id, ok, err := s.ConsumeJoinToken(ctx, hash)
	if err != nil || !ok {
		t.Fatalf("first consume: ok=%v err=%v", ok, err)
	}
	if id != "eu-burst-7" {
		t.Fatalf("node id = %q, want eu-burst-7", id)
	}
	// Second consume of the same token fails (single-use).
	if _, ok, err := s.ConsumeJoinToken(ctx, hash); err != nil || ok {
		t.Fatalf("second consume should be ok=false err=nil, got ok=%v err=%v", ok, err)
	}
	// Unknown token: ok=false.
	if _, ok, err := s.ConsumeJoinToken(ctx, "nope"); err != nil || ok {
		t.Fatalf("unknown consume should be ok=false err=nil, got ok=%v err=%v", ok, err)
	}
	// Expired token: issue one already expired, consume returns ok=false.
	if err := s.IssueJoinToken(ctx, "expiredhash", "eu-1", time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("IssueJoinToken expired: %v", err)
	}
	if _, ok, err := s.ConsumeJoinToken(ctx, "expiredhash"); err != nil || ok {
		t.Fatalf("expired consume should be ok=false err=nil, got ok=%v err=%v", ok, err)
	}
}
