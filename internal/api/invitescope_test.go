package api

import (
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func inviteScopeSvc(t *testing.T) *Service {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{
		"srv-a":     {ID: "srv-a", AccountID: "acc-1"},
		"srv-other": {ID: "srv-other", AccountID: "acc-2"},
	}}
	fm := &fakeMembers{
		roles: map[string]map[string]string{"acc-1": {"owner-1": "owner"}},
		users: map[string]store.User{
			"new-1": {ID: "new-1", Email: "helper@example.test", EmailVerified: true},
		},
	}
	return NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm,
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

// The end-to-end promise in one test: invite scoped to srv-a → accepting it
// yields a limited member who reaches srv-a and nothing else.
func TestScopedInviteMaterializesACLOnAccept(t *testing.T) {
	svc := inviteScopeSvc(t)
	inv, err := svc.CreateInvite(ownerCtx("acc-1"), &pb.CreateInviteRequest{
		AccountId: "acc-1", Email: "helper@example.test", Role: "limited", ServerIds: []string{"srv-a"},
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	resp, err := svc.AcceptInvite(userCtx("acc-1", "new-1"), &pb.AcceptInviteRequest{Token: inv.Token})
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if resp.Role != "limited" {
		t.Fatalf("accepted role = %q; want limited", resp.Role)
	}
	ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "new-1")
	if len(ids) != 1 || ids[0] != "srv-a" {
		t.Fatalf("scope after accept = %v; want [srv-a]", ids)
	}
	if _, err := svc.ownServer(userCtx("acc-1", "new-1"), "srv-a"); err != nil {
		t.Fatalf("scoped server must open after accept: %v", err)
	}
}

func TestCreateInviteRefusesForeignServerInScope(t *testing.T) {
	svc := inviteScopeSvc(t)
	_, err := svc.CreateInvite(ownerCtx("acc-1"), &pb.CreateInviteRequest{
		AccountId: "acc-1", Email: "helper@example.test", Role: "limited", ServerIds: []string{"srv-other"},
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("foreign server in invite scope: %v, want NotFound", status.Code(err))
	}
}

// server_ids on a whole-account invite is a contradiction: silently storing it
// would leave the owner believing the helper is scoped when they are not.
func TestCreateInviteRefusesScopeOnNonLimitedRole(t *testing.T) {
	svc := inviteScopeSvc(t)
	_, err := svc.CreateInvite(ownerCtx("acc-1"), &pb.CreateInviteRequest{
		AccountId: "acc-1", Email: "helper@example.test", Role: "member", ServerIds: []string{"srv-a"},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("scope on member invite: %v, want InvalidArgument", status.Code(err))
	}
}

// --- Final fix wave, I1: AcceptInvite is idempotent about scope ---

// upgradeInviteSvc extends inviteScopeSvc's fixture with an EXISTING limited
// member (new-1, scoped to srv-a) plus a second server, so an invite accepted
// by that same user exercises AddMember's upsert path — the second way a
// member's role changes, alongside SetMemberRole.
func upgradeInviteSvc(t *testing.T) *Service {
	t.Helper()
	svc := inviteScopeSvc(t)
	fc := svc.cache.(*fakeCache)
	fc.m["srv-b"] = store.Server{ID: "srv-b", AccountID: "acc-1"}
	fm := svc.members.(*fakeMembers)
	fm.roles["acc-1"]["new-1"] = "limited"
	fm.grantServer("acc-1", "new-1", "srv-a")
	return svc
}

// A limited member who accepts a whole-account invite must lose their scope
// rows. Before this fix the materialization was wrapped in `if inv.Role ==
// "limited"`, so the rows survived the upgrade: a later "Limit to servers"
// handed the member back an access set the owner had already revoked, while
// the panel drew an empty one.
func TestAcceptInviteClearsScopeOnUpgradeToMember(t *testing.T) {
	svc := upgradeInviteSvc(t)
	inv, err := svc.CreateInvite(ownerCtx("acc-1"), &pb.CreateInviteRequest{
		AccountId: "acc-1", Email: "helper@example.test", Role: "member",
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	resp, err := svc.AcceptInvite(userCtx("acc-1", "new-1"), &pb.AcceptInviteRequest{Token: inv.Token})
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if resp.Role != "member" {
		t.Fatalf("accepted role = %q; want member", resp.Role)
	}
	ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "new-1")
	if len(ids) != 0 {
		t.Fatalf("scope after upgrade to member = %v; want empty — the old ACL must not survive the role change", ids)
	}
}

// The same transition seen through the door the owner actually uses: after the
// upgrade, demoting back to "limited" must start from an empty scope, which is
// what the panel optimistically renders (MemberRow.tsx setPicked([])).
func TestScopeAfterUpgradeAndDemotionStartsEmpty(t *testing.T) {
	svc := upgradeInviteSvc(t)
	inv, err := svc.CreateInvite(ownerCtx("acc-1"), &pb.CreateInviteRequest{
		AccountId: "acc-1", Email: "helper@example.test", Role: "member",
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if _, err := svc.AcceptInvite(userCtx("acc-1", "new-1"), &pb.AcceptInviteRequest{Token: inv.Token}); err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if _, err := svc.SetMemberRole(ownerCtx("acc-1"), &pb.SetMemberRoleRequest{
		AccountId: "acc-1", UserId: "new-1", Role: "limited",
	}); err != nil {
		t.Fatalf("SetMemberRole: %v", err)
	}
	ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "new-1")
	if len(ids) != 0 {
		t.Fatalf("scope on re-demotion = %v; want empty, not the revoked set", ids)
	}
	if _, err := svc.ownServer(userCtx("acc-1", "new-1"), "srv-a"); status.Code(err) != codes.NotFound {
		t.Fatalf("re-demoted member reaches srv-a: %v; want NotFound", status.Code(err))
	}
}

// Fail closed: the scope write runs after AddMember, so when it fails a
// "limited" member must end up with access to NOTHING, never with the account.
func TestAcceptInviteFailsClosedWhenScopeWriteFails(t *testing.T) {
	svc := inviteScopeSvc(t)
	inv, err := svc.CreateInvite(ownerCtx("acc-1"), &pb.CreateInviteRequest{
		AccountId: "acc-1", Email: "helper@example.test", Role: "limited", ServerIds: []string{"srv-a"},
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	fm := svc.members.(*fakeMembers)
	fm.replaceScopeErr = errors.New("boom")
	if _, err := svc.AcceptInvite(userCtx("acc-1", "new-1"), &pb.AcceptInviteRequest{Token: inv.Token}); status.Code(err) != codes.Internal {
		t.Fatalf("scope write failure: %v; want Internal", status.Code(err))
	}
	fm.replaceScopeErr = nil
	if _, err := svc.ownServer(userCtx("acc-1", "new-1"), "srv-a"); status.Code(err) != codes.NotFound {
		t.Fatalf("member reaches srv-a after a failed scope write: %v; want NotFound", status.Code(err))
	}
	// The invite is still claimable: retrying is the recovery.
	stored, _ := svc.members.GetInvite(ownerCtx("acc-1"), inv.Token)
	if stored == nil || stored.AcceptedAt != nil {
		t.Fatalf("invite was consumed by a failed accept: %+v", stored)
	}
}
