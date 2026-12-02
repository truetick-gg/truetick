package store

import (
	"context"
	"fmt"
	"testing"
)

// seedAccountUser creates an account+user and returns (accountID, userID, email).
func seedAccountUser(t *testing.T, s *Store, idx int) (string, string, string) {
	t.Helper()
	ctx := context.Background()
	email := fmt.Sprintf("member-%d-%s@example.test", idx, randID())
	accountID, _, _, err := s.CreateUserAccount(ctx, email, "hash", 0, "", "", 0)
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	u, err := s.GetUserByAccount(ctx, accountID)
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return accountID, u.ID, email
}

func TestMembershipCrudAndOwnerCount(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	accountID, ownerID, _ := seedAccountUser(t, s, 2)
	_, memberID, memberEmail := seedAccountUser(t, s, 3)

	if err := s.AddMember(ctx, accountID, ownerID, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, accountID, memberID, "member"); err != nil {
		t.Fatal(err)
	}

	if role, err := s.Membership(ctx, accountID, "nobody"); err != nil || role != "" {
		t.Fatalf("non-member Membership = %q, %v; want empty", role, err)
	}

	members, err := s.ListMembers(ctx, accountID)
	if err != nil || len(members) != 2 {
		t.Fatalf("ListMembers len = %d, %v; want 2", len(members), err)
	}
	var sawMember bool
	for _, m := range members {
		if m.UserID == memberID {
			sawMember = m.Email == memberEmail && m.Role == "member"
		}
	}
	if !sawMember {
		t.Fatalf("member row email/role not joined correctly: %+v", members)
	}

	if n, _ := s.CountOwners(ctx, accountID); n != 1 {
		t.Fatalf("CountOwners = %d, want 1", n)
	}
	if n, _ := s.CountMembers(ctx, accountID); n != 2 {
		t.Fatalf("CountMembers = %d, want 2", n)
	}

	old, err := s.SetMemberRole(ctx, accountID, memberID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if old != "member" {
		t.Fatalf("SetMemberRole returned %q, want the replaced role \"member\"", old)
	}
	if old, err := s.SetMemberRole(ctx, accountID, "nobody", "owner"); err != nil || old != "" {
		t.Fatalf("SetMemberRole non-member = %q, %v; want \"\", nil (no row touched)", old, err)
	}
	if n, _ := s.CountOwners(ctx, accountID); n != 2 {
		t.Fatalf("CountOwners after promote = %d, want 2", n)
	}

	accts, err := s.AccountsForUser(ctx, memberID)
	if err != nil || len(accts) == 0 {
		t.Fatalf("AccountsForUser = %v, %v", accts, err)
	}

	if removed, err := s.RemoveMember(ctx, accountID, "nobody"); err != nil || removed != "" {
		t.Fatalf("RemoveMember non-member = %q, %v; want \"\", nil", removed, err)
	}
	removed, err := s.RemoveMember(ctx, accountID, memberID)
	if err != nil {
		t.Fatal(err)
	}
	if removed != "owner" {
		t.Fatalf("RemoveMember returned %q, want the removed role \"owner\"", removed)
	}
	if role, _ := s.Membership(ctx, accountID, memberID); role != "" {
		t.Fatalf("removed member still present: %q", role)
	}
}

func TestAddMemberUpsertsRole(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	accountID, userID, _ := seedAccountUser(t, s, 5)
	if err := s.AddMember(ctx, accountID, userID, "member"); err != nil {
		t.Fatal(err)
	}
	// AddMember again with a different role must UPDATE, not error/duplicate.
	if err := s.AddMember(ctx, accountID, userID, "owner"); err != nil {
		t.Fatal(err)
	}
	if role, _ := s.Membership(ctx, accountID, userID); role != "owner" {
		t.Fatalf("upsert role = %q, want owner", role)
	}
}

func TestInviteRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	accountID, ownerID, _ := seedAccountUser(t, s, 4)
	token := "tok-" + randID()

	if err := s.CreateInvite(ctx, token, accountID, "invitee@example.test", "member", ownerID, nil); err != nil {
		t.Fatal(err)
	}
	inv, err := s.GetInvite(ctx, token)
	if err != nil || inv == nil || inv.Email != "invitee@example.test" || inv.AcceptedAt != nil {
		t.Fatalf("GetInvite = %+v, %v; want pending invitee", inv, err)
	}
	pending, _ := s.ListInvites(ctx, accountID)
	if len(pending) != 1 {
		t.Fatalf("ListInvites len = %d, want 1", len(pending))
	}

	if err := s.MarkInviteAccepted(ctx, token); err != nil {
		t.Fatal(err)
	}
	inv, _ = s.GetInvite(ctx, token)
	if inv == nil || inv.AcceptedAt == nil {
		t.Fatalf("invite not marked accepted: %+v", inv)
	}
	if pending, _ := s.ListInvites(ctx, accountID); len(pending) != 0 {
		t.Fatalf("accepted invite still pending: %d", len(pending))
	}
	if got, err := s.GetInvite(ctx, "does-not-exist"); err != nil || got != nil {
		t.Fatalf("missing invite = %+v, %v; want nil,nil", got, err)
	}
}
