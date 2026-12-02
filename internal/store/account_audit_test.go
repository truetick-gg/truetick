package store

import (
	"context"
	"testing"
)

func TestAccountAuditInsertListJoinsEmails(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	accountID, ownerID, ownerEmail := seedAccountUser(t, s, 40)
	_, memberID, memberEmail := seedAccountUser(t, s, 41)
	otherAccount, _, _ := seedAccountUser(t, s, 42)

	rows := []AccountAuditEntry{
		{ID: "aa-" + randID(), AccountID: accountID, ActorUserID: memberID, Action: "member.join", TargetUserID: memberID, Detail: "owner"},
		{ID: "aa-" + randID(), AccountID: accountID, ActorUserID: ownerID, ActorKind: "assistant", Action: "member.remove", TargetUserID: memberID, Detail: "owner"},
		{ID: "aa-" + randID(), AccountID: accountID, Action: "member.role", TargetUserID: "gone-user", Detail: "member -> owner"},
		{ID: "aa-" + randID(), AccountID: otherAccount, ActorUserID: ownerID, Action: "member.remove"},
	}
	for _, e := range rows {
		if err := s.InsertAccountAudit(ctx, e); err != nil {
			t.Fatalf("InsertAccountAudit %s: %v", e.Action, err)
		}
	}

	got, err := s.ListAccountAudit(ctx, accountID, 10)
	if err != nil {
		t.Fatalf("ListAccountAudit: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("rows = %d, want 3 (the other account's row must not appear)", len(got))
	}
	// Newest first: inserted join, remove, role — each INSERT gets its own now().
	if got[0].Action != "member.role" || got[2].Action != "member.join" {
		t.Fatalf("order = %s, %s, %s; want member.role first, member.join last", got[0].Action, got[1].Action, got[2].Action)
	}
	byAction := map[string]AccountAuditEntry{}
	for _, e := range got {
		if e.AccountID != accountID || e.CreatedAt.IsZero() {
			t.Fatalf("row %+v: wrong account or zero time", e)
		}
		byAction[e.Action] = e
	}
	if e := byAction["member.remove"]; e.ActorEmail != ownerEmail || e.TargetEmail != memberEmail || e.ActorKind != "assistant" {
		t.Fatalf("remove row = %+v, want %s removed %s by assistant", e, ownerEmail, memberEmail)
	}
	if e := byAction["member.join"]; e.ActorKind != "user" {
		t.Fatalf("join row ActorKind = %q, want the default user", e.ActorKind)
	}
	// A user who no longer exists reads as empty, not as an error.
	if e := byAction["member.role"]; e.ActorEmail != "" || e.TargetEmail != "" {
		t.Fatalf("role row = %+v, want empty emails", e)
	}

	if got, err := s.ListAccountAudit(ctx, accountID, 1); err != nil || len(got) != 1 {
		t.Fatalf("limit 1: %d rows, %v", len(got), err)
	}
}
