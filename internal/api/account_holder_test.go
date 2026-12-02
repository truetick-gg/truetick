package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// holderSetup: acc-1 is holder-1's home account (users.account_id); co-1 is a
// second owner invited in, whose own home account is acc-co.
func holderSetup() *fakeMembers {
	return &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"holder-1": "owner", "co-1": "owner"},
		},
		users: map[string]store.User{
			"holder-1": {ID: "holder-1", Email: "holder@x.com", AccountID: "acc-1", EmailVerified: true},
			"co-1":     {ID: "co-1", Email: "co@x.com", AccountID: "acc-co", EmailVerified: true},
		},
	}
}

func TestRemoveMember_AccountHolderBlocked(t *testing.T) {
	fm := holderSetup()
	svc := membersRPCSvc(fm)

	_, err := svc.RemoveMember(userCtx("acc-1", "co-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "holder-1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("co-owner removes holder = %v, want FailedPrecondition", status.Code(err))
	}
	if fm.roles["acc-1"]["holder-1"] != "owner" {
		t.Fatal("account holder was removed despite FailedPrecondition")
	}
}

func TestRemoveMember_HolderRemovesCoOwnerOK(t *testing.T) {
	fm := holderSetup()
	svc := membersRPCSvc(fm)

	if _, err := svc.RemoveMember(userCtx("acc-1", "holder-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "co-1"}); err != nil {
		t.Fatalf("holder removes co-owner: %v", err)
	}
	if _, ok := fm.roles["acc-1"]["co-1"]; ok {
		t.Fatal("co-owner still present after removal")
	}
}

func TestRemoveMember_HolderLookupErrorFailsClosed(t *testing.T) {
	fm := holderSetup()
	fm.getUserErr = errors.New("db down")
	svc := membersRPCSvc(fm)

	_, err := svc.RemoveMember(userCtx("acc-1", "co-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "holder-1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("lookup failure = %v, want Internal", status.Code(err))
	}
	if fm.roles["acc-1"]["holder-1"] != "owner" {
		t.Fatal("holder removed although the holder check could not run")
	}
}

func TestSetMemberRole_AccountHolderDemoteBlocked(t *testing.T) {
	for _, role := range []string{"member", "limited"} {
		for _, actor := range []string{"co-1", "holder-1"} {
			fm := holderSetup()
			svc := membersRPCSvc(fm)

			_, err := svc.SetMemberRole(userCtx("acc-1", actor), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "holder-1", Role: role})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("%s demotes holder to %s = %v, want FailedPrecondition", actor, role, status.Code(err))
			}
			if fm.roles["acc-1"]["holder-1"] != "owner" {
				t.Fatalf("%s demoted holder to %q", actor, fm.roles["acc-1"]["holder-1"])
			}
		}
	}
}

func TestSetMemberRole_HolderDemotesCoOwnerOK(t *testing.T) {
	fm := holderSetup()
	svc := membersRPCSvc(fm)

	if _, err := svc.SetMemberRole(userCtx("acc-1", "holder-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "co-1", Role: "member"}); err != nil {
		t.Fatalf("holder demotes co-owner: %v", err)
	}
	if fm.roles["acc-1"]["co-1"] != "member" {
		t.Fatalf("co-1 role = %q, want member", fm.roles["acc-1"]["co-1"])
	}
}

// A co-owner invites the holder's own email as "member"; AddMember is an
// upsert, so accepting would silently demote the holder.
func TestAcceptInvite_OwnHomeAccountRefused(t *testing.T) {
	fm := holderSetup()
	fm.invites = map[string]*store.Invite{
		"tok-self": {Token: "tok-self", AccountID: "acc-1", Email: "holder@x.com", Role: "member", CreatedAt: time.Now()},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "holder-1"), &pb.AcceptInviteRequest{Token: "tok-self"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("holder accepts invite to own account = %v, want FailedPrecondition", status.Code(err))
	}
	if fm.roles["acc-1"]["holder-1"] != "owner" {
		t.Fatalf("holder role = %q after invite, want owner", fm.roles["acc-1"]["holder-1"])
	}
}

func TestListMembers_MarksAccountHolder(t *testing.T) {
	fm := holderSetup()
	svc := membersRPCSvc(fm)

	resp, err := svc.ListMembers(userCtx("acc-1", "co-1"), &pb.ListMembersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListMembers: %v", err)
	}
	got := map[string]bool{}
	for _, m := range resp.Members {
		got[m.UserId] = m.AccountHolder
	}
	if !got["holder-1"] || got["co-1"] {
		t.Fatalf("account_holder flags = %v, want holder-1 only", got)
	}
}

// An account-level actor (x-actor-kind: account) is owner-equivalent in
// requireMemberOf; the holder guard must still refuse it.
func TestRemoveMember_AccountActorCannotRemoveHolder(t *testing.T) {
	fm := holderSetup()
	svc := membersRPCSvc(fm)
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-account-id", "acc-1", "x-actor-kind", actorKindAccount))

	_, err := svc.RemoveMember(ctx, &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "holder-1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("account actor removes holder = %v, want FailedPrecondition", status.Code(err))
	}
	if fm.roles["acc-1"]["holder-1"] != "owner" {
		t.Fatal("account holder was removed by an account actor")
	}
}

// A holder demoted before ADR-0085 must still be promotable back to owner —
// that is the only repair path in the panel.
func TestSetMemberRole_DemotedHolderCanBePromoted(t *testing.T) {
	fm := holderSetup()
	fm.roles["acc-1"]["holder-1"] = "limited"
	svc := membersRPCSvc(fm)

	if _, err := svc.SetMemberRole(userCtx("acc-1", "co-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "holder-1", Role: "owner"}); err != nil {
		t.Fatalf("promote demoted holder: %v", err)
	}
	if fm.roles["acc-1"]["holder-1"] != "owner" {
		t.Fatalf("holder role = %q, want owner", fm.roles["acc-1"]["holder-1"])
	}
}
