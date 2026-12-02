package store

import (
	"context"
	"errors"
	"testing"
)

// mustUser returns the id of a user with the given email, creating it (with
// its own throwaway account) if it does not exist yet. Idempotent so tests
// stay safe to rerun against the persistent Postgres testStore(t) shares with
// every other store integration test, mirroring mustAccount's "default"
// pattern (internal/store/nodes_test.go:32).
func mustUser(t *testing.T, s *Store, email string) string {
	t.Helper()
	ctx := context.Background()
	_, userID, _, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		if errors.Is(err, ErrEmailTaken) {
			u, err := s.GetUserByEmail(ctx, email)
			if err != nil {
				t.Fatalf("mustUser: lookup existing %s: %v", email, err)
			}
			return u.ID
		}
		t.Fatalf("mustUser: CreateUserAccount(%s): %v", email, err)
	}
	return userID
}

// mustServer returns a server id inside accountID, creating it if it does not
// exist yet. Idempotent for the same reason as mustUser.
func mustServer(t *testing.T, s *Store, accountID, id string) string {
	t.Helper()
	ctx := context.Background()
	_, err := s.CreateServer(ctx, Server{
		ID:        id,
		Hostname:  id + ".acl.test",
		Container: "mc_" + id,
		AccountID: accountID,
	})
	if err != nil {
		if errors.Is(err, ErrDuplicateID) {
			return id
		}
		t.Fatalf("mustServer: CreateServer(%s): %v", id, err)
	}
	return id
}

// Integration: needs TEST_DATABASE_URL (compose Postgres). Mirrors nodes_test.go's pattern.
func TestServerMembersACLRoundtrip(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := mustAccount(t, s)

	u := mustUser(t, s, "acl-user@example.test")
	srvA := mustServer(t, s, acc, "acl-a")
	srvB := mustServer(t, s, acc, "acl-b")

	// No rows yet: nothing is scoped.
	if ok, err := s.ServerMemberExists(ctx, srvA, u); err != nil || ok {
		t.Fatalf("empty ACL: exists=%v err=%v; want false,nil", ok, err)
	}

	if err := s.ReplaceServerMembers(ctx, acc, u, []string{srvA}); err != nil {
		t.Fatalf("ReplaceServerMembers: %v", err)
	}
	if ok, err := s.ServerMemberExists(ctx, srvA, u); err != nil || !ok {
		t.Fatalf("after grant A: exists=%v err=%v; want true,nil", ok, err)
	}
	if ok, err := s.ServerMemberExists(ctx, srvB, u); err != nil || ok {
		t.Fatalf("B must stay out of scope: exists=%v err=%v", ok, err)
	}

	// Replace is a FULL replacement, not a merge: A goes away, B arrives.
	if err := s.ReplaceServerMembers(ctx, acc, u, []string{srvB}); err != nil {
		t.Fatalf("ReplaceServerMembers 2: %v", err)
	}
	ids, err := s.ListServerIDsForMember(ctx, acc, u)
	if err != nil {
		t.Fatalf("ListServerIDsForMember: %v", err)
	}
	if len(ids) != 1 || ids[0] != srvB {
		t.Fatalf("after replace: %v; want [%s]", ids, srvB)
	}

	scopes, err := s.ServerScopesByAccount(ctx, acc)
	if err != nil {
		t.Fatalf("ServerScopesByAccount: %v", err)
	}
	if got := scopes[u]; len(got) != 1 || got[0] != srvB {
		t.Fatalf("scopes[%s] = %v; want [%s]", u, got, srvB)
	}

	if err := s.ClearServerMembers(ctx, acc, u); err != nil {
		t.Fatalf("ClearServerMembers: %v", err)
	}
	if ids, err := s.ListServerIDsForMember(ctx, acc, u); err != nil || len(ids) != 0 {
		t.Fatalf("after clear: %v err=%v; want empty", ids, err)
	}
}

// The invite carries a SNAPSHOT of the scope chosen at invite time.
func TestInviteCarriesScopedServerIDs(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := mustAccount(t, s)
	u := mustUser(t, s, "acl-inviter@example.test")
	srv := mustServer(t, s, acc, "acl-inv")

	if err := s.CreateInvite(ctx, "tok-scope-1", acc, "friend@example.test", "limited", u, []string{srv}); err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	inv, err := s.GetInvite(ctx, "tok-scope-1")
	if err != nil || inv == nil {
		t.Fatalf("GetInvite: %v %v", inv, err)
	}
	if inv.Role != "limited" {
		t.Fatalf("role = %q; want limited", inv.Role)
	}
	if len(inv.ScopedServerIDs) != 1 || inv.ScopedServerIDs[0] != srv {
		t.Fatalf("ScopedServerIDs = %v; want [%s]", inv.ScopedServerIDs, srv)
	}
	list, err := s.ListInvites(ctx, acc)
	if err != nil {
		t.Fatalf("ListInvites: %v", err)
	}
	var found bool
	for _, i := range list {
		if i.Token == "tok-scope-1" {
			found = true
			if len(i.ScopedServerIDs) != 1 || i.ScopedServerIDs[0] != srv {
				t.Fatalf("list scope = %v; want [%s]", i.ScopedServerIDs, srv)
			}
		}
	}
	if !found {
		t.Fatal("invite missing from ListInvites")
	}
}
