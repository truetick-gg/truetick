package store

import (
	"context"
	"testing"
)

// The Terms §8 notice goes to every user with a verified email whose own
// account has a server, addressed to that account (announce-terms): an
// unverified owner gets nothing, and neither does a verified user with no
// server.
func TestListVerifiedServerOwnersForNotice(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	accA, userA, tokA, err := s.CreateUserAccount(ctx, "verified@example.com", "h", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	accU, _, _, err := s.CreateUserAccount(ctx, "unverified@example.com", "h", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _, tokN, err := s.CreateUserAccount(ctx, "noserver@example.com", "h", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{tokA, tokN} {
		if _, err := s.VerifyEmailByToken(ctx, tok, 0); err != nil {
			t.Fatal(err)
		}
	}
	for i, acc := range []string{accA, accU} {
		id := []string{"own1", "own2"}[i]
		if _, err := s.CreateServer(ctx, Server{ID: id, Hostname: id + ".host", Container: "mc_" + id, AccountID: acc, RamMB: 2048}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListVerifiedServerOwnersForNotice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (NoticeRecipient{UserID: userA, Email: "verified@example.com", AccountID: accA}) {
		t.Fatalf("recipients %+v, want only the verified owner with their own account", got)
	}
}
