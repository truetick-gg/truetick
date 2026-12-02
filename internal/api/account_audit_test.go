package api

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/metadata"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// oneAuditRow fails unless exactly one row was written, and returns it.
func oneAuditRow(t *testing.T, fm *fakeMembers) store.AccountAuditEntry {
	t.Helper()
	if len(fm.audit) != 1 {
		t.Fatalf("account audit rows = %d (%+v), want 1", len(fm.audit), fm.audit)
	}
	return fm.audit[0]
}

func TestRemoveMember_RecordsActorAndTarget(t *testing.T) {
	fm := &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "co-1": "owner"},
	}}
	svc := membersRPCSvc(fm)
	if _, err := svc.RemoveMember(userCtx("acc-1", "owner-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "co-1"}); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	e := oneAuditRow(t, fm)
	if e.AccountID != "acc-1" || e.Action != accountAuditMemberRemove || e.ActorUserID != "owner-1" || e.TargetUserID != "co-1" || e.Detail != "owner" {
		t.Fatalf("row = %+v, want acc-1 member.remove owner-1 -> co-1 (owner)", e)
	}
	if e.ActorKind != "user" {
		t.Fatalf("ActorKind = %q, want user", e.ActorKind)
	}
}

func TestRemoveMember_RefusedWritesNoRow(t *testing.T) {
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-1": {"owner-1": "owner"}}}
	svc := membersRPCSvc(fm)
	if _, err := svc.RemoveMember(userCtx("acc-1", "owner-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "owner-1"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("last owner: %v, want FailedPrecondition", err)
	}
	if len(fm.audit) != 0 {
		t.Fatalf("refused removal wrote %+v", fm.audit)
	}
}

func TestRemoveMember_NonMemberWritesNoRow(t *testing.T) {
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-1": {"owner-1": "owner"}}}
	svc := membersRPCSvc(fm)
	if _, err := svc.RemoveMember(userCtx("acc-1", "owner-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "stranger"}); err != nil {
		t.Fatalf("RemoveMember stranger: %v", err)
	}
	if len(fm.audit) != 0 {
		t.Fatalf("removing a non-member wrote %+v", fm.audit)
	}
}

// The removal has landed; a failed audit write must not turn it into an error
// the owner would read as "nothing happened".
func TestRemoveMember_AuditFailureDoesNotFailRPC(t *testing.T) {
	fm := &fakeMembers{
		roles:    map[string]map[string]string{"acc-1": {"owner-1": "owner", "member-1": "member"}},
		auditErr: errors.New("db down"),
	}
	svc := membersRPCSvc(fm)
	if _, err := svc.RemoveMember(userCtx("acc-1", "owner-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "member-1"}); err != nil {
		t.Fatalf("RemoveMember with failing audit: %v", err)
	}
	if _, ok := fm.roles["acc-1"]["member-1"]; ok {
		t.Fatal("member-1 still present")
	}
}

func TestSetMemberRole_RecordsOldAndNewRole(t *testing.T) {
	for _, tc := range []struct{ from, to string }{{"member", "owner"}, {"owner", "limited"}} {
		fm := &fakeMembers{roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "u-2": tc.from},
		}}
		svc := membersRPCSvc(fm)
		if _, err := svc.SetMemberRole(userCtx("acc-1", "owner-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "u-2", Role: tc.to}); err != nil {
			t.Fatalf("%s -> %s: %v", tc.from, tc.to, err)
		}
		e := oneAuditRow(t, fm)
		if want := tc.from + " -> " + tc.to; e.Action != accountAuditMemberRole || e.TargetUserID != "u-2" || e.Detail != want {
			t.Fatalf("row = %+v, want member.role u-2 %q", e, want)
		}
	}
}

func TestSetMemberRole_NoChangeWritesNoRow(t *testing.T) {
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-1": {"owner-1": "owner", "u-2": "member"}}}
	svc := membersRPCSvc(fm)
	if _, err := svc.SetMemberRole(userCtx("acc-1", "owner-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "u-2", Role: "member"}); err != nil {
		t.Fatalf("same role: %v", err)
	}
	if len(fm.audit) != 0 {
		t.Fatalf("same-role call wrote %+v", fm.audit)
	}
}

func TestSetMemberRole_RefusedWritesNoRow(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{"acc-1": {"owner-1": "owner", "holder-1": "owner"}},
		users: map[string]store.User{"holder-1": {ID: "holder-1", AccountID: "acc-1"}},
	}
	svc := membersRPCSvc(fm)
	ctx := userCtx("acc-1", "owner-1")
	if _, err := svc.SetMemberRole(ctx, &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "holder-1", Role: "member"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("demote holder: %v, want FailedPrecondition", err)
	}
	fm.roles["acc-1"] = map[string]string{"owner-1": "owner"}
	if _, err := svc.SetMemberRole(ctx, &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "owner-1", Role: "member"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("demote last owner: %v, want FailedPrecondition", err)
	}
	if len(fm.audit) != 0 {
		t.Fatalf("refused role changes wrote %+v", fm.audit)
	}
}

// A non-member's UPDATE touches no row; the store says so ("" old role) and
// no row is written — the case a concurrent removal produces.
func TestSetMemberRole_NonMemberWritesNoRow(t *testing.T) {
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-1": {"owner-1": "owner"}}}
	svc := membersRPCSvc(fm)
	if _, err := svc.SetMemberRole(userCtx("acc-1", "owner-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "gone", Role: "owner"}); err != nil {
		t.Fatalf("SetMemberRole on non-member: %v", err)
	}
	if len(fm.audit) != 0 || fm.roles["acc-1"]["gone"] != "" {
		t.Fatalf("non-member promotion wrote %+v / role %q", fm.audit, fm.roles["acc-1"]["gone"])
	}
}

// The scope write can fail AFTER the membership write; the join must already
// be on record by then, or a retry reads "already a member".
func TestAcceptInvite_JoinRecordedEvenIfScopeWriteFails(t *testing.T) {
	fm, token := freshInviteSetup()
	fm.replaceScopeErr = errors.New("db down")
	svc := membersRPCSvc(fm)
	if _, err := svc.AcceptInvite(userCtx("acc-1", "uid-1"), &pb.AcceptInviteRequest{Token: token}); status.Code(err) != codes.Internal {
		t.Fatalf("AcceptInvite with failing scope write: %v, want Internal", err)
	}
	if e := oneAuditRow(t, fm); e.Action != accountAuditMemberJoin || e.Detail != "member" {
		t.Fatalf("row = %+v, want member.join (member)", e)
	}
}

// A caller with no signed-in user acting for the whole account (the Discord
// bot) is stored as kind "account", not as a "user" with an empty id.
func TestRemoveMember_AccountCallerRecordedAsAccount(t *testing.T) {
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-1": {"owner-1": "owner", "member-1": "member"}}}
	svc := membersRPCSvc(fm)
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-account-id", "acc-1", "x-actor-kind", actorKindAccount))
	if _, err := svc.RemoveMember(ctx, &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "member-1"}); err != nil {
		t.Fatalf("RemoveMember as account: %v", err)
	}
	if e := oneAuditRow(t, fm); e.ActorKind != actorKindAccount || e.ActorUserID != "" {
		t.Fatalf("row = %+v, want actor kind account with no user", e)
	}
}

func TestSetMemberServers_RecordsScope(t *testing.T) {
	svc := setScopeSvc(t)
	fm := svc.members.(*fakeMembers)
	if _, err := svc.SetMemberServers(userCtx("acc-1", "owner-1"), &pb.SetMemberServersRequest{AccountId: "acc-1", UserId: "lim-1", ServerIds: []string{"srv-a", "srv-b"}}); err != nil {
		t.Fatalf("SetMemberServers: %v", err)
	}
	if _, err := svc.SetMemberServers(userCtx("acc-1", "owner-1"), &pb.SetMemberServersRequest{AccountId: "acc-1", UserId: "lim-1"}); err != nil {
		t.Fatalf("SetMemberServers empty: %v", err)
	}
	if len(fm.audit) != 2 || fm.audit[0].Detail != "srv-a,srv-b" || fm.audit[1].Detail != "none" || fm.audit[1].Action != accountAuditMemberServers {
		t.Fatalf("rows = %+v, want srv-a,srv-b then none", fm.audit)
	}
}

func TestAcceptInvite_RecordsJoin(t *testing.T) {
	fm, token := freshInviteSetup()
	svc := membersRPCSvc(fm)
	if _, err := svc.AcceptInvite(userCtx("acc-1", "uid-1"), &pb.AcceptInviteRequest{Token: token}); err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	e := oneAuditRow(t, fm)
	if e.AccountID != "acc-1" || e.Action != accountAuditMemberJoin || e.ActorUserID != "uid-1" || e.TargetUserID != "uid-1" || e.Detail != "member" {
		t.Fatalf("row = %+v, want acc-1 member.join uid-1 (member)", e)
	}
}

// A re-invite accepted by someone who never lost access is the cedarsmp
// pattern — the row must say so, or it reads as a removal and a return.
func TestAcceptInvite_AlreadyMemberIsNoted(t *testing.T) {
	fm, token := freshInviteSetup()
	fm.roles["acc-1"] = map[string]string{"uid-1": "owner"}
	svc := membersRPCSvc(fm)
	if _, err := svc.AcceptInvite(userCtx("acc-1", "uid-1"), &pb.AcceptInviteRequest{Token: token}); err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if e := oneAuditRow(t, fm); e.Detail != "member (already a member as owner)" {
		t.Fatalf("Detail = %q", e.Detail)
	}
}

func TestListAccountAudit_OwnerSeesEmailsNewestFirst(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{"acc-1": {"owner-1": "owner", "a": "member", "b": "member"}},
		users: map[string]store.User{"owner-1": {Email: "owner@x.com"}, "a": {Email: "a@x.com"}, "b": {Email: "b@x.com"}},
	}
	svc := membersRPCSvc(fm)
	ctx := userCtx("acc-1", "owner-1")
	for _, u := range []string{"a", "b"} {
		if _, err := svc.RemoveMember(ctx, &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: u}); err != nil {
			t.Fatalf("RemoveMember %s: %v", u, err)
		}
	}
	fm.audit = append(fm.audit, store.AccountAuditEntry{AccountID: "acc-2", Action: accountAuditMemberRemove})
	resp, err := svc.ListAccountAudit(ctx, &pb.ListAccountAuditRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListAccountAudit: %v", err)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("entries = %d, want 2 (another account's row must not leak)", len(resp.Entries))
	}
	if e := resp.Entries[0]; e.TargetEmail != "b@x.com" || e.ActorEmail != "owner@x.com" || e.CreatedAt == "" {
		t.Fatalf("newest = %+v, want owner@x.com removed b@x.com", e)
	}
}

func TestListAccountAudit_OwnerOnly(t *testing.T) {
	fm := &fakeMembers{roles: map[string]map[string]string{"acc-1": {"owner-1": "owner", "m": "member", "l": "limited"}}}
	svc := membersRPCSvc(fm)
	for u, want := range map[string]codes.Code{"m": codes.PermissionDenied, "l": codes.PermissionDenied, "stranger": codes.NotFound} {
		_, err := svc.ListAccountAudit(userCtx("acc-1", u), &pb.ListAccountAuditRequest{AccountId: "acc-1"})
		if c := status.Code(err); c != want {
			t.Fatalf("%s: %v, want %v", u, err, want)
		}
	}
}
